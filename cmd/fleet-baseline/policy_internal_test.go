//go:build unit

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
)

const (
	setupTaskUses = "abrosimov/.github/.github/actions/setup-task@" + sha40
	masterEvent   = `{"repository":{"default_branch":"master"},"unrelated":{"x":[1,2]}}`
)

const (
	taskfile       = "version: '3'\n"
	pullAndTarget  = "[push, pull_request, pull_request_target]"
	pushAndPull    = "[push, pull_request]"
	summaryHeading = "### Workflow policy: stage gated, profile taskfile\n\n"
)

func ciWorkflow(on, job, extra, run string) string {
	return "name: ci\non: " + on + "\njobs:\n  " + job + ":\n    runs-on: " + testRunner + "\n" + extra +
		"    steps:\n      - uses: " + setupTaskUses + "\n      - run: " + run + "\n"
}

var cleanWorkflow = ciWorkflow(pushAndPull, "build", "", "task build")

type policyRun struct {
	root    string
	summary string
	vars    map[string]string
}

func newPolicyRun(t *testing.T, files map[string]string) *policyRun {
	t.Helper()
	root := writeRepo(t, files)
	summary := filepath.Join(t.TempDir(), "summary.md")
	return &policyRun{
		root:    root,
		summary: summary,
		vars: map[string]string{
			"GITHUB_REPOSITORY":   "abrosimov/proj",
			"GITHUB_EVENT_PATH":   writeEvent(t, masterEvent),
			"GITHUB_STEP_SUMMARY": summary,
		},
	}
}

func (p *policyRun) policy(t *testing.T, stage string) (int, *testEnv) {
	t.Helper()
	return execute(t, p.vars, "policy", "--stage", stage, "--profile", "taskfile", "--runner", testRunner, "--dir", p.root)
}

func (p *policyRun) summaryText(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(p.summary)
	if err != nil {
		t.Fatalf("reading the step summary: %v", err)
	}
	return string(content)
}

func TestPolicyStageOffChecksNothingAndReadsNothing(t *testing.T) {
	code, te := execute(t, nil, "policy", "--stage", "off", "--dir", filepath.Join(t.TempDir(), "missing"))
	if code != exitAccepted {
		t.Fatalf("exit = %d, want %d (stderr %q)", code, exitAccepted, te.stderr)
	}
	if te.stdout.Len() != 0 || !strings.Contains(te.stderr.String(), "stage off") {
		t.Fatalf("stdout %q, stderr %q", te.stdout, te.stderr)
	}
}

func TestPolicyStageOffWritesNoSummary(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: "name: ci\non: workflow_run\njobs: {}\n"})
	if code, _ := p.policy(t, "off"); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	if _, err := os.Stat(p.summary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage off wrote a summary: %v", err)
	}
}

func TestPolicyAcceptsAConformingRepository(t *testing.T) {
	for _, stage := range []string{"synced", "gated", "strict"} {
		t.Run(stage, func(t *testing.T) {
			p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
			code, te := p.policy(t, stage)
			if code != exitAccepted {
				t.Fatalf("exit = %d (stdout %q, stderr %q)", code, te.stdout, te.stderr)
			}
			if te.stdout.Len() != 0 {
				t.Fatalf("annotations for a clean repository: %q", te.stdout)
			}
			if want := "policy: stage " + stage + ", profile taskfile: 0 violation(s), 0 failing\n"; te.stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", te.stderr, want)
			}
			if got := p.summaryText(t); got != "### Workflow policy: stage "+stage+", profile taskfile\n\nNo violations.\n" {
				t.Fatalf("summary = %q", got)
			}
		})
	}
}

func TestPolicyAtGatedFailsUniversalViolationsAndOnlyWarnsAboutToolchainOnes(t *testing.T) {
	forbidden := ciWorkflow(pullAndTarget, "build", "", "task build")
	tests := []struct {
		name       string
		files      map[string]string
		wantCode   int
		wantStdout []string
		wantAbsent []string
		wantStderr string
	}{
		{
			name:       "toolchain violation only",
			files:      map[string]string{ciFile: cleanWorkflow},
			wantCode:   exitAccepted,
			wantStdout: []string{"::warning title=taskfile::no Taskfile at the repository root"},
			wantAbsent: []string{"::error"},
			wantStderr: "1 violation(s), 0 failing",
		},
		{
			name:  "universal violation",
			files: map[string]string{ciFile: forbidden, "Taskfile.yml": taskfile},
			wantStdout: []string{
				"::error file=" + ciFile + ",line=2,title=forbidden-trigger::the pull_request_target trigger runs with the repository's token",
			},
			wantAbsent: []string{"::warning"},
			wantCode:   exitViolations,
			wantStderr: "1 violation(s), 1 failing",
		},
		{
			name:  "both kinds",
			files: map[string]string{ciFile: forbidden},
			wantStdout: []string{
				"::error file=" + ciFile + ",line=2,title=forbidden-trigger::",
				"::warning title=taskfile::",
			},
			wantCode:   exitViolations,
			wantStderr: "2 violation(s), 1 failing",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newPolicyRun(t, tt.files)
			code, te := p.policy(t, "gated")
			if code != tt.wantCode {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, tt.wantCode, te.stdout, te.stderr)
			}
			for _, want := range tt.wantStdout {
				if !strings.Contains(te.stdout.String(), want) {
					t.Fatalf("stdout lacks %q:\n%s", want, te.stdout)
				}
			}
			for _, absent := range tt.wantAbsent {
				if strings.Contains(te.stdout.String(), absent) {
					t.Fatalf("stdout has %q:\n%s", absent, te.stdout)
				}
			}
			if !strings.Contains(te.stderr.String(), tt.wantStderr) {
				t.Fatalf("stderr = %q, want %q", te.stderr, tt.wantStderr)
			}
		})
	}
}

func TestPolicyStageDecidesWhichViolationsFail(t *testing.T) {
	universal := ciWorkflow(pullAndTarget, "build", "", "task build")
	tests := []struct {
		stage         string
		files         map[string]string
		wantCode      int
		wantErrors    int
		wantWarnings  int
		wantFailingIn string
	}{
		{"synced", map[string]string{ciFile: universal}, exitAccepted, 0, 2, "0 failing"},
		{"gated", map[string]string{ciFile: universal}, exitViolations, 1, 1, "1 failing"},
		{"strict", map[string]string{ciFile: universal}, exitViolations, 2, 0, "2 failing"},
		{"synced", map[string]string{ciFile: cleanWorkflow}, exitAccepted, 0, 1, "0 failing"},
		{"gated", map[string]string{ciFile: cleanWorkflow}, exitAccepted, 0, 1, "0 failing"},
		{"strict", map[string]string{ciFile: cleanWorkflow}, exitViolations, 1, 0, "1 failing"},
	}
	for _, tt := range tests {
		t.Run(tt.stage, func(t *testing.T) {
			p := newPolicyRun(t, tt.files)
			code, te := p.policy(t, tt.stage)
			if code != tt.wantCode {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, tt.wantCode, te.stdout, te.stderr)
			}
			if got := strings.Count(te.stdout.String(), "::error"); got != tt.wantErrors {
				t.Fatalf("%d error annotation(s), want %d:\n%s", got, tt.wantErrors, te.stdout)
			}
			if got := strings.Count(te.stdout.String(), "::warning"); got != tt.wantWarnings {
				t.Fatalf("%d warning annotation(s), want %d:\n%s", got, tt.wantWarnings, te.stdout)
			}
			if !strings.Contains(te.stderr.String(), tt.wantFailingIn) {
				t.Fatalf("stderr = %q, want %q", te.stderr, tt.wantFailingIn)
			}
		})
	}
}

func TestPolicyAppendsTheSummaryTable(t *testing.T) {
	src := ciWorkflow(pullAndTarget, "build", "", "task build | tee out")
	p := newPolicyRun(t, map[string]string{ciFile: src})
	if err := os.WriteFile(p.summary, []byte("earlier step\n"), 0o600); err != nil {
		t.Fatalf("seeding the summary: %v", err)
	}
	if code, te := p.policy(t, "gated"); code != exitViolations {
		t.Fatalf("exit = %d (stderr %q)", code, te.stderr)
	}
	got := p.summaryText(t)
	const tableHead = "| Result | Group | Rule | Location | Message |\n|---|---|---|---|---|\n"
	if !strings.HasPrefix(got, "earlier step\n"+summaryHeading+tableHead) {
		t.Fatalf("the summary is not appended after the existing text:\n%s", got)
	}
	for _, row := range []string{
		"| fails | universal | forbidden-trigger | " + ciFile + ":2 | ",
		"| reported | toolchain | taskfile | repository | no Taskfile at the repository root",
		"| reported | toolchain | task-run | " + ciFile + ":" + "8 | run \"task build \\| tee out\" in job \"build\" is not one Task call",
	} {
		if !strings.Contains(got, row) {
			t.Fatalf("the summary lacks a row starting %q:\n%s", row, got)
		}
	}
	if code, _ := p.policy(t, "gated"); code != exitViolations {
		t.Fatalf("second run exit = %d", code)
	}
	if got := p.summaryText(t); strings.Count(got, "### Workflow policy") != 2 || !strings.HasPrefix(got, "earlier step\n") {
		t.Fatalf("a second run must append, not truncate:\n%s", got)
	}
}

func TestPolicySummaryFileIsPrivate(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
	if code, _ := p.policy(t, "gated"); code != exitAccepted {
		t.Fatalf("exit = %d", code)
	}
	info, err := os.Stat(p.summary)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("the summary file is accessible to group or others: %v", info.Mode().Perm())
	}
}

func TestPolicyWithoutAStepSummaryWritesNoFile(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
	delete(p.vars, "GITHUB_STEP_SUMMARY")
	if code, te := p.policy(t, "gated"); code != exitAccepted {
		t.Fatalf("exit = %d (stderr %q)", code, te.stderr)
	}
	if _, err := os.Stat(p.summary); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a summary appeared without GITHUB_STEP_SUMMARY: %v", err)
	}
}

func TestPolicyFailsWhenTheSummaryCannotBeWritten(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
	p.vars["GITHUB_STEP_SUMMARY"] = filepath.Join(t.TempDir(), "no-such-dir", "summary.md")
	code, te := p.policy(t, "gated")
	if code != exitError || !strings.Contains(te.stderr.String(), "step summary") {
		t.Fatalf("exit = %d, stderr %q", code, te.stderr)
	}
}

func TestPolicyUsesTheDefaultBranchOfTheEventPayload(t *testing.T) {
	required := ciWorkflow("\n  push:\n    branches: [main]\n  pull_request:", "required", "", "task build")
	for branch, wantCode := range map[string]int{"main": exitAccepted, "master": exitViolations} {
		p := newPolicyRun(t, map[string]string{ciFile: required, "Taskfile.yml": taskfile})
		p.vars["GITHUB_EVENT_PATH"] = writeEvent(t, `{"repository":{"default_branch":"`+branch+`"}}`)
		code, te := p.policy(t, "gated")
		if code != wantCode {
			t.Fatalf("default branch %s: exit = %d, want %d (stdout %q)", branch, code, wantCode, te.stdout)
		}
		if wantCode == exitViolations && !strings.Contains(te.stdout.String(), "does not run on push to master") {
			t.Fatalf("default branch %s: stdout %q", branch, te.stdout)
		}
	}
}

func TestPolicyUsesTheRepositoryNameForTheWritePermissionAllowlist(t *testing.T) {
	apply := ciWorkflow("push", "apply", "    permissions:\n      contents: write\n", "task apply")
	for repository, wantCode := range map[string]int{
		"abrosimov/gh-repo-settings":       exitAccepted,
		"abrosimov-tech/gh-repo-settings":  exitViolations,
		"abrosimov/gh-repo-settings-other": exitViolations,
	} {
		p := newPolicyRun(t, map[string]string{ciFile: apply, "Taskfile.yml": taskfile})
		p.vars["GITHUB_REPOSITORY"] = repository
		if code, te := p.policy(t, "gated"); code != wantCode {
			t.Fatalf("%s: exit = %d, want %d (stdout %q)", repository, code, wantCode, te.stdout)
		}
	}
}

func TestPolicyLintsWithTheRunnerLabelOfTheFlag(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
	code, te := execute(t, p.vars, "policy", "--stage", "gated", "--profile", "taskfile", "--runner", "another-runner", "--dir", p.root)
	if code != exitViolations {
		t.Fatalf("exit = %d, want %d: an unknown runner label is an actionlint violation (stdout %q)", code, exitViolations, te.stdout)
	}
	if !strings.Contains(te.stdout.String(), "title=actionlint::") || !strings.Contains(te.stdout.String(), "[runner-label]") {
		t.Fatalf("stdout = %q", te.stdout)
	}
}

func TestPolicyReadsTheWorkingDirectoryByDefault(t *testing.T) {
	p := newPolicyRun(t, map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile})
	t.Chdir(p.root)
	code, te := execute(t, p.vars, "policy", "--stage", "strict", "--profile", "taskfile", "--runner", testRunner)
	if code != exitAccepted {
		t.Fatalf("exit = %d (stdout %q, stderr %q)", code, te.stdout, te.stderr)
	}
}

func setVar(key, value string) func(map[string]string) {
	return func(vars map[string]string) { vars[key] = value }
}

func unsetVar(key string) func(map[string]string) {
	return func(vars map[string]string) { delete(vars, key) }
}

func TestPolicyConfigurationErrorsExitTwo(t *testing.T) {
	good := map[string]string{ciFile: cleanWorkflow, "Taskfile.yml": taskfile}
	tests := []struct {
		name   string
		files  map[string]string
		args   []string
		mutate func(vars map[string]string)
		want   string
	}{
		{name: "no stage", args: []string{"--profile", "taskfile", "--runner", testRunner}, want: "unknown stage"},
		{name: "unknown stage", args: []string{"--stage", "bogus", "--profile", "taskfile", "--runner", testRunner}, want: "unknown stage"},
		{name: "unknown profile", args: []string{"--stage", "gated", "--profile", "bogus", "--runner", testRunner}, want: "unknown profile"},
		{name: "no profile", args: []string{"--stage", "gated", "--runner", testRunner}, want: "unknown profile"},
		{name: "no runner", args: []string{"--stage", "gated", "--profile", "taskfile"}, want: "runner label is empty"},
		{name: "blank runner", args: []string{"--stage", "gated", "--profile", "taskfile", "--runner", "  "}, want: "runner label is empty"},
		{name: "repository unset", mutate: unsetVar("GITHUB_REPOSITORY"), want: "GITHUB_REPOSITORY"},
		{name: "repository without a slash", mutate: setVar("GITHUB_REPOSITORY", "proj"), want: "GITHUB_REPOSITORY"},
		{name: "repository without an owner", mutate: setVar("GITHUB_REPOSITORY", "/proj"), want: "GITHUB_REPOSITORY"},
		{name: "repository without a name", mutate: setVar("GITHUB_REPOSITORY", "abrosimov/"), want: "GITHUB_REPOSITORY"},
		{name: "event path unset", mutate: unsetVar("GITHUB_EVENT_PATH"), want: "GITHUB_EVENT_PATH"},
		{name: "event file missing", mutate: setVar("GITHUB_EVENT_PATH", filepath.Join(t.TempDir(), "gone")), want: "reading the event"},
		{name: "event is not JSON", mutate: setVar("GITHUB_EVENT_PATH", writeEvent(t, "not json")), want: "parsing the event payload"},
		{name: "event without a default branch", mutate: setVar("GITHUB_EVENT_PATH", writeEvent(t, `{"repository":{}}`)), want: "default branch"},
		{name: "event of a different shape", mutate: setVar("GITHUB_EVENT_PATH", writeEvent(t, `[]`)), want: "parsing the event payload"},
		{
			name:  "workflows directory that cannot be listed",
			files: map[string]string{".github/workflows": "a file, not a directory"},
			want:  ".github/workflows",
		},
		{name: "stray argument", args: []string{"--stage", "gated", "--profile", "taskfile", "--runner", testRunner, "stray"}, want: "Usage:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := tt.files
			if files == nil {
				files = good
			}
			p := newPolicyRun(t, files)
			if tt.mutate != nil {
				tt.mutate(p.vars)
			}
			args := tt.args
			if args == nil {
				args = []string{"--stage", "gated", "--profile", "taskfile", "--runner", testRunner}
			}
			code, te := execute(t, p.vars, append([]string{"policy", "--dir", p.root}, args...)...)
			if code != exitError {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, exitError, te.stdout, te.stderr)
			}
			if !strings.Contains(te.stderr.String(), tt.want) {
				t.Fatalf("stderr = %q, want it to contain %q", te.stderr, tt.want)
			}
			if te.stdout.Len() != 0 {
				t.Fatalf("a configuration error produced annotations: %q", te.stdout)
			}
		})
	}
}

func TestPolicyJudgesFilesThatAreNotYAMLByStage(t *testing.T) {
	const actionFile = ".github/actions/x/action.yml"
	brokenWorkflow := map[string]string{ciFile: "name: ci\non: [push\n", "Taskfile.yml": taskfile}
	brokenAction := map[string]string{
		ciFile:         cleanWorkflow,
		"Taskfile.yml": taskfile,
		actionFile:     "name: x\nruns:\n  using: composite\n  steps: [\n",
	}
	tests := []struct {
		name  string
		files map[string]string
		file  string
		stage string
		code  int
		level string
		other string
	}{
		{"workflow at synced", brokenWorkflow, ciFile, "synced", exitAccepted, "::warning", "::error"},
		{"workflow at gated", brokenWorkflow, ciFile, "gated", exitViolations, "::error", "::warning"},
		{"workflow at strict", brokenWorkflow, ciFile, "strict", exitViolations, "::error", "::warning"},
		{"action at synced", brokenAction, actionFile, "synced", exitAccepted, "::warning", "::error"},
		{"action at gated", brokenAction, actionFile, "gated", exitViolations, "::error", "::warning"},
		{"action at strict", brokenAction, actionFile, "strict", exitViolations, "::error", "::warning"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newPolicyRun(t, tt.files)
			code, te := p.policy(t, tt.stage)
			if code != tt.code {
				t.Fatalf("exit = %d, want %d (stdout %q, stderr %q)", code, tt.code, te.stdout, te.stderr)
			}
			annotation := tt.level + " file=" + tt.file + ",title=workflow-syntax::"
			stdout := te.stdout.String()
			if strings.Count(stdout, annotation) != 1 {
				t.Fatalf("stdout lacks exactly one %q:\n%s", annotation, stdout)
			}
			if !strings.Contains(stdout, annotation+"parsing "+tt.file) {
				t.Fatalf("the annotation does not carry the parse error naming the file:\n%s", stdout)
			}
			if strings.Contains(stdout, tt.other+" file="+tt.file+",title=workflow-syntax") {
				t.Fatalf("the violation is annotated at both levels:\n%s", stdout)
			}
			result := "reported"
			if tt.level == "::error" {
				result = "fails"
			}
			row := "| " + result + " | universal | workflow-syntax | " + tt.file + " | parsing " + tt.file
			if summary := p.summaryText(t); !strings.Contains(summary, row) {
				t.Fatalf("the step summary lacks a row starting %q:\n%s", row, summary)
			}
		})
	}
}

func TestPolicyStillJudgesTheOtherFilesBesideOneThatIsNotYAML(t *testing.T) {
	forbidden := ciWorkflow(pullAndTarget, "build", "", "task build")
	p := newPolicyRun(t, map[string]string{
		ciFile:                      forbidden,
		".github/workflows/bad.yml": "name: ci\non: [push\n",
		"Taskfile.yml":              taskfile,
	})
	code, te := p.policy(t, "gated")
	if code != exitViolations {
		t.Fatalf("exit = %d (stdout %q, stderr %q)", code, te.stdout, te.stderr)
	}
	for _, want := range []string{
		"::error file=" + ciFile + ",line=2,title=forbidden-trigger::",
		"::error file=.github/workflows/bad.yml,title=workflow-syntax::",
	} {
		if !strings.Contains(te.stdout.String(), want) {
			t.Fatalf("stdout lacks %q:\n%s", want, te.stdout)
		}
	}
}

func TestPolicyStageIsCheckedBeforeEverythingElse(t *testing.T) {
	code, te := execute(t, nil, "policy", "--stage", "bogus", "--profile", "also-bogus", "--runner", "")
	if code != exitError || !strings.Contains(te.stderr.String(), "unknown stage") {
		t.Fatalf("exit = %d, stderr %q", code, te.stderr)
	}
}

func TestReportViolationsEscapesTheSummaryTable(t *testing.T) {
	p := newPolicyRun(t, nil)
	te := newTestEnv(p.vars)
	opts := &policyOptions{stage: fleetpolicy.StageStrict, profile: "taskfile"}
	violations := []fleetpolicy.Violation{
		{Rule: "a", File: "x.yml", Line: 3, Group: fleetpolicy.GroupUniversal, Message: "has | pipe\nand\r\nbreaks"},
		{Rule: "b", File: "y.yml", Line: 0, Group: fleetpolicy.GroupToolchain, Message: "file only"},
		{Rule: "c", File: "", Line: 0, Group: fleetpolicy.GroupToolchain, Message: "repository wide"},
	}
	failing, err := reportViolations(te.env, opts, violations)
	if err != nil {
		t.Fatalf("reportViolations: %v", err)
	}
	if failing != 3 {
		t.Fatalf("failing = %d, want 3 at strict", failing)
	}
	want := "### Workflow policy: stage strict, profile taskfile\n\n" +
		"| Result | Group | Rule | Location | Message |\n|---|---|---|---|---|\n" +
		"| fails | universal | a | x.yml:3 | has \\| pipe and  breaks |\n" +
		"| fails | toolchain | b | y.yml | file only |\n" +
		"| fails | toolchain | c | repository | repository wide |\n"
	if got := p.summaryText(t); got != want {
		t.Fatalf("summary =\n%q\nwant\n%q", got, want)
	}
	wantAnnotations := "::error file=x.yml,line=3,title=a::has | pipe%0Aand%0D%0Abreaks\n" +
		"::error file=y.yml,title=b::file only\n" +
		"::error title=c::repository wide\n"
	if te.stdout.String() != wantAnnotations {
		t.Fatalf("annotations = %q, want %q", te.stdout, wantAnnotations)
	}
}

func TestReportViolationsReportsWriteFailures(t *testing.T) {
	violations := []fleetpolicy.Violation{{Rule: "a", File: "x.yml", Line: 1, Group: fleetpolicy.GroupUniversal, Message: "m"}}
	opts := &policyOptions{stage: fleetpolicy.StageGated, profile: "taskfile"}
	te := newTestEnv(nil)
	te.env.stdout = refusingWriter{}
	if _, err := reportViolations(te.env, opts, violations); !errors.Is(err, errWriteRefused) {
		t.Fatalf("error = %v, want the write failure", err)
	}
}

func TestReadEvent(t *testing.T) {
	t.Run("pull request payload", func(t *testing.T) {
		path := writeEvent(t, `{"before":"`+otherSHA+`","pull_request":{"head":{"sha":"`+sha40+`"}},"repository":{"default_branch":"trunk"}}`)
		payload, err := readEvent(newTestEnv(map[string]string{"GITHUB_EVENT_PATH": path}).env)
		if err != nil {
			t.Fatalf("readEvent: %v", err)
		}
		if payload.Before != otherSHA || payload.Repository.DefaultBranch != "trunk" {
			t.Fatalf("payload = %+v", payload)
		}
		if payload.PullRequest == nil || payload.PullRequest.Head.SHA != sha40 {
			t.Fatalf("pull request = %+v", payload.PullRequest)
		}
	})
	t.Run("null pull request", func(t *testing.T) {
		path := writeEvent(t, `{"pull_request":null}`)
		payload, err := readEvent(newTestEnv(map[string]string{"GITHUB_EVENT_PATH": path}).env)
		if err != nil || payload.PullRequest != nil {
			t.Fatalf("payload = %+v, %v", payload, err)
		}
	})
	t.Run("path unset", func(t *testing.T) {
		if _, err := readEvent(newTestEnv(nil).env); !errors.Is(err, errEventPathUnset) {
			t.Fatalf("error = %v, want errEventPathUnset", err)
		}
	})
	t.Run("file missing", func(t *testing.T) {
		env := newTestEnv(map[string]string{"GITHUB_EVENT_PATH": filepath.Join(t.TempDir(), "gone.json")}).env
		if _, err := readEvent(env); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("error = %v, want not-exist", err)
		}
	})
	t.Run("invalid JSON", func(t *testing.T) {
		env := newTestEnv(map[string]string{"GITHUB_EVENT_PATH": writeEvent(t, "{")}).env
		if _, err := readEvent(env); err == nil {
			t.Fatal("no error for invalid JSON")
		}
	})
}

func TestPolicyLocation(t *testing.T) {
	tests := []struct {
		v    fleetpolicy.Violation
		want string
	}{
		{fleetpolicy.Violation{File: "a.yml", Line: 4}, "a.yml:4"},
		{fleetpolicy.Violation{File: "a.yml"}, "a.yml"},
		{fleetpolicy.Violation{File: "a.yml", Line: -1}, "a.yml"},
		{fleetpolicy.Violation{}, "repository"},
		{fleetpolicy.Violation{Line: 9}, "repository"},
	}
	for _, tt := range tests {
		if got := location(&tt.v); got != tt.want {
			t.Fatalf("location(%+v) = %q, want %q", tt.v, got, tt.want)
		}
	}
}
