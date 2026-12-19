//go:build unit

package main

import (
	"strconv"
	"strings"
	"testing"
)

func workflowOnRunner(runner string) string {
	return "name: ci\non: push\njobs:\n  build:\n    runs-on: " + runner + "\n    steps:\n      - run: task build\n"
}

func TestActionlintAcceptsACleanRepository(t *testing.T) {
	root := writeRepo(t, map[string]string{ciFile: workflowOnRunner(testRunner)})
	code, te := execute(t, nil, "actionlint", "--runner", testRunner, "--dir", root)
	if code != exitAccepted {
		t.Fatalf("exit = %d (stdout %q, stderr %q)", code, te.stdout, te.stderr)
	}
	if te.stdout.Len() != 0 || te.stderr.String() != "actionlint: 0 finding(s)\n" {
		t.Fatalf("stdout %q, stderr %q", te.stdout, te.stderr)
	}
}

func TestActionlintAcceptsARepositoryWithoutWorkflows(t *testing.T) {
	root := writeRepo(t, map[string]string{"README.md": "x"})
	if code, te := execute(t, nil, "actionlint", "--runner", testRunner, "--dir", root); code != exitAccepted {
		t.Fatalf("exit = %d (stderr %q)", code, te.stderr)
	}
}

func TestActionlintAnnotatesEachFindingAsAnError(t *testing.T) {
	src := workflowOnRunner("another-runner")
	root := writeRepo(t, map[string]string{ciFile: src})
	code, te := execute(t, nil, "actionlint", "--runner", testRunner, "--dir", root)
	if code != exitViolations {
		t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, exitViolations, te.stdout, te.stderr)
	}
	prefix := "::error file=" + ciFile + ",line=" + strconv.Itoa(lineOf(t, src, "runs-on:")) + ",col="
	out := te.stdout.String()
	if !strings.HasPrefix(out, prefix) || !strings.Contains(out, "another-runner") {
		t.Fatalf("stdout = %q, want an annotation starting %q", out, prefix)
	}
	if !strings.Contains(out, ",title=actionlint runner-label::") {
		t.Fatalf("stdout = %q, want the title to carry the actionlint kind", out)
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("one finding must give one annotation: %q", out)
	}
	if te.stderr.String() != "actionlint: 1 finding(s)\n" {
		t.Fatalf("stderr = %q", te.stderr)
	}
}

func TestActionlintIgnoresTheRepositoryConfiguration(t *testing.T) {
	config := "paths:\n  .github/workflows/**/*.yml:\n    ignore:\n      - 'label .* is unknown'\n"
	root := writeRepo(t, map[string]string{ciFile: workflowOnRunner("another-runner"), ".github/actionlint.yaml": config})
	if code, te := execute(t, nil, "actionlint", "--runner", testRunner, "--dir", root); code != exitViolations {
		t.Fatalf("exit = %d, want %d: the repository's ignore must not apply (stdout %q)", code, exitViolations, te.stdout)
	}
}

func TestActionlintReadsTheWorkingDirectoryByDefault(t *testing.T) {
	root := writeRepo(t, map[string]string{ciFile: workflowOnRunner("another-runner")})
	t.Chdir(root)
	if code, _ := execute(t, nil, "actionlint", "--runner", testRunner); code != exitViolations {
		t.Fatalf("exit = %d, want %d", code, exitViolations)
	}
}

func TestActionlintRequiresARunner(t *testing.T) {
	root := writeRepo(t, map[string]string{ciFile: workflowOnRunner(testRunner)})
	for _, args := range [][]string{{"--dir", root}, {"--runner", "", "--dir", root}, {"--runner", "   ", "--dir", root}} {
		code, te := execute(t, nil, append([]string{"actionlint"}, args...)...)
		if code != exitError || !strings.Contains(te.stderr.String(), "runner label is empty") {
			t.Fatalf("args %v: exit = %d, stderr %q", args, code, te.stderr)
		}
	}
}

func TestActionlintFailsWhenTheWorkflowsCannotBeRead(t *testing.T) {
	root := writeRepo(t, map[string]string{".github/workflows": "a file where the directory belongs"})
	code, te := execute(t, nil, "actionlint", "--runner", testRunner, "--dir", root)
	if code != exitError {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, exitError, te.stderr)
	}
}

func TestActionlintFailsWhenItCannotAnnounceAFinding(t *testing.T) {
	root := writeRepo(t, map[string]string{ciFile: workflowOnRunner("another-runner")})
	te := newTestEnv(nil)
	te.env.stdout = refusingWriter{}
	if code := runActionlint(t.Context(), []string{"--runner", testRunner, "--dir", root}, te.env); code != exitError {
		t.Fatalf("exit = %d, want %d", code, exitError)
	}
}
