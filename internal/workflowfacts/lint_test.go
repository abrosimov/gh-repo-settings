//go:build unit

package workflowfacts_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rhysd/actionlint"

	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const lintedFile = ".github/workflows/ci.yml"

func workflowOn(runner string) string {
	return "name: ci\non: push\njobs:\n  build:\n    runs-on: " + runner + "\n    steps:\n      - run: task build\n"
}

func writeRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("creating %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("writing %s: %v", path, err)
		}
	}
	return root
}

func lint(t *testing.T, files map[string]string, runner string) []workflowfacts.Finding {
	t.Helper()
	findings, err := workflowfacts.Lint(writeRepo(t, files), runner)
	if err != nil {
		t.Fatalf("Lint: %v", err)
	}
	return findings
}

func findingsOfKind(findings []workflowfacts.Finding, kind string) []workflowfacts.Finding {
	var matched []workflowfacts.Finding
	for _, f := range findings {
		if f.Kind == kind {
			matched = append(matched, f)
		}
	}
	return matched
}

func plainActionlintFindings(t *testing.T, root string) int {
	t.Helper()
	linter, err := actionlint.NewLinter(io.Discard, &actionlint.LinterOptions{WorkingDir: root})
	if err != nil {
		t.Fatalf("creating the control linter: %v", err)
	}
	project, err := actionlint.NewProject(root)
	if err != nil {
		t.Fatalf("reading the control project: %v", err)
	}
	errs, err := linter.LintFiles([]string{filepath.Join(root, filepath.FromSlash(lintedFile))}, project)
	if err != nil {
		t.Fatalf("running the control linter: %v", err)
	}
	return len(errs)
}

func TestLintRequiresARunnerLabel(t *testing.T) {
	root := writeRepo(t, map[string]string{lintedFile: workflowOn("x")})
	for _, runner := range []string{"", " ", "\t\n"} {
		findings, err := workflowfacts.Lint(root, runner)
		if !errors.Is(err, workflowfacts.ErrRunnerUnset) {
			t.Fatalf("Lint(runner %q) error = %v, want ErrRunnerUnset", runner, err)
		}
		if findings != nil {
			t.Fatalf("findings returned with the error: %v", findings)
		}
	}
}

func TestLintKnowsTheFleetRunnerLabel(t *testing.T) {
	for _, runner := range []string{"my-runner", "fleet.runner_2-x"} {
		findings := lint(t, map[string]string{lintedFile: workflowOn(runner)}, runner)
		if len(findings) != 0 {
			t.Fatalf("the declared runner label %q is reported: %+v", runner, findings)
		}
	}
}

func TestLintReportsAnUnknownRunnerLabelOnce(t *testing.T) {
	src := workflowOn("other-runner")
	findings := lint(t, map[string]string{lintedFile: src}, "my-runner")
	if len(findings) != 1 {
		t.Fatalf("want one finding, got %+v", findings)
	}
	f := findings[0]
	if f.Kind != "runner-label" || !strings.Contains(f.Message, "other-runner") {
		t.Fatalf("finding = %+v, want a runner-label finding naming other-runner", f)
	}
	if f.File != lintedFile {
		t.Fatalf("File = %q, want the path relative to the repository root, %q", f.File, lintedFile)
	}
	if want := lineOf(t, src, "runs-on:"); f.Line != want || f.Column == 0 {
		t.Fatalf("position = %d:%d, want line %d and a column", f.Line, f.Column, want)
	}
}

func TestLintOnlyDeclaresTheGivenRunnerLabel(t *testing.T) {
	findings := lint(t, map[string]string{lintedFile: workflowOn("my-runner-2")}, "my-runner")
	if len(findingsOfKind(findings, "runner-label")) != 1 {
		t.Fatalf("a label that merely starts like the runner is unknown: %+v", findings)
	}
}

func TestLintKeepsGitHubHostedLabels(t *testing.T) {
	findings := lint(t, map[string]string{lintedFile: workflowOn("ubuntu-latest")}, "my-runner")
	if len(findings) != 0 {
		t.Fatalf("a GitHub-hosted label is reported: %+v", findings)
	}
}

func TestLintIgnoresTheRepositoryActionlintConfiguration(t *testing.T) {
	ignoreRunnerLabel := "paths:\n  .github/workflows/**/*.yml:\n    ignore:\n      - 'label .* is unknown'\n"
	declareLabel := "self-hosted-runner:\n  labels:\n    - other-runner\n"
	tests := map[string]string{
		"paths ignore":          ignoreRunnerLabel,
		"declared runner label": declareLabel,
		"yml spelling":          ignoreRunnerLabel + declareLabel,
	}
	for name, config := range tests {
		t.Run(name, func(t *testing.T) {
			file := ".github/actionlint.yaml"
			if name == "yml spelling" {
				file = ".github/actionlint.yml"
			}
			root := writeRepo(t, map[string]string{lintedFile: workflowOn("other-runner"), file: config})
			if got := plainActionlintFindings(t, root); got != 0 {
				t.Fatalf("control: actionlint with the repository configuration reports %d finding(s), so the fixture would not detect a leak", got)
			}
			findings, err := workflowfacts.Lint(root, "my-runner")
			if err != nil {
				t.Fatalf("Lint: %v", err)
			}
			if len(findingsOfKind(findings, "runner-label")) != 1 {
				t.Fatalf("the repository's configuration changed the findings: %+v", findings)
			}
		})
	}
}

func TestLintIgnoresTheRepositoryConfigurationForSyntaxFindingsToo(t *testing.T) {
	broken := "name: ci\non: push\njobs:\n  build:\n    runs-on: my-runner\n    steps:\n      - run: task build\n        bogus-key: 1\n"
	config := "paths:\n  .github/workflows/**/*.yml:\n    ignore:\n      - '.*'\n"
	findings := lint(t, map[string]string{lintedFile: broken, ".github/actionlint.yaml": config}, "my-runner")
	if len(findings) == 0 {
		t.Fatal("an ignore-everything repository configuration suppressed the findings")
	}
}

func TestLintDoesNotRunShellcheck(t *testing.T) {
	src := "name: ci\non: push\njobs:\n  build:\n    runs-on: my-runner\n    steps:\n      - run: echo $UNQUOTED $(ls *.txt)\n"
	if findings := lint(t, map[string]string{lintedFile: src}, "my-runner"); len(findings) != 0 {
		t.Fatalf("shellcheck findings are reported: %+v", findings)
	}
}

func TestLintReportsASyntaxErrorAsAFinding(t *testing.T) {
	findings := lint(t, map[string]string{lintedFile: "name: ci\non: [push\n"}, "my-runner")
	if len(findings) == 0 {
		t.Fatal("invalid YAML produced no finding")
	}
	for _, f := range findings {
		if f.File != lintedFile || f.Kind != "syntax-check" {
			t.Fatalf("finding = %+v, want a syntax-check finding of %s", f, lintedFile)
		}
	}
}

func TestLintCoversEveryWorkflowFileAndOnlyThose(t *testing.T) {
	files := map[string]string{
		".github/workflows/a.yml":      workflowOn("one"),
		".github/workflows/b.yaml":     workflowOn("two"),
		".github/workflows/notes.txt":  workflowOn("three"),
		".github/workflows/sub/c.yml":  workflowOn("four"),
		".github/workflows/dir.yml/ok": "x",
	}
	findings := lint(t, files, "my-runner")
	got := map[string]bool{}
	for _, f := range findings {
		got[f.File] = true
	}
	if len(got) != 2 || !got[".github/workflows/a.yml"] || !got[".github/workflows/b.yaml"] {
		t.Fatalf("findings of files %v, want a.yml and b.yaml only", got)
	}
}

func TestLintWithoutWorkflowsIsEmpty(t *testing.T) {
	findings := lint(t, map[string]string{"README.md": "x"}, "my-runner")
	if findings == nil || len(findings) != 0 {
		t.Fatalf("findings = %#v, want an empty list", findings)
	}
	findings = lint(t, map[string]string{".github/workflows/notes.txt": "x"}, "my-runner")
	if findings == nil || len(findings) != 0 {
		t.Fatalf("findings = %#v, want an empty list", findings)
	}
}

func TestLintResolvesARelativeRoot(t *testing.T) {
	root := writeRepo(t, map[string]string{lintedFile: workflowOn("other-runner")})
	t.Chdir(root)
	findings, err := workflowfacts.Lint(".", "my-runner")
	if err != nil {
		t.Fatalf("Lint: %v", err)
	}
	if len(findings) != 1 || findings[0].File != lintedFile {
		t.Fatalf("findings = %+v", findings)
	}
}

func TestLintLeavesNoTemporaryConfiguration(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	root := writeRepo(t, map[string]string{lintedFile: workflowOn("other-runner")})
	if _, err := workflowfacts.Lint(root, "my-runner"); err != nil {
		t.Fatalf("Lint: %v", err)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		t.Fatalf("reading the scratch directory: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("Lint left %d file(s) in the temporary directory, first %q", len(entries), entries[0].Name())
	}
}

func TestLintFailsWhenTheWorkflowsCannotBeListed(t *testing.T) {
	root := writeRepo(t, map[string]string{".github/workflows": "a file where the directory belongs"})
	findings, err := workflowfacts.Lint(root, "my-runner")
	if err == nil {
		t.Fatalf("no error, findings %+v", findings)
	}
}
