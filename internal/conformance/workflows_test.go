//go:build unit

package conformance_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/github"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const (
	baselineFile = ".github/workflows/baseline.yml"
	ciFile       = ".github/workflows/ci.yml"
	runnerLabel  = "my-runner"

	setupTask = "abrosimov/.github/.github/actions/setup-task@0123456789abcdef0123456789abcdef01234567"

	baselineContent = "name: baseline\non: [push, pull_request]\njobs:\n  build:\n    runs-on: my-runner\n" +
		"    steps:\n      - uses: " + setupTask + "\n      - run: task build\n"
	ciContent = "name: ci\non: [push, pull_request]\njobs:\n  test:\n    runs-on: my-runner\n" +
		"    steps:\n      - uses: " + setupTask + "\n      - run: task test\n"
)

var sharedChecker = sync.OnceValues(func() (*conformance.WorkflowChecker, error) {
	return conformance.NewWorkflowChecker(context.Background())
})

func newChecker(t *testing.T) *conformance.WorkflowChecker {
	t.Helper()
	checker, err := sharedChecker()
	if err != nil {
		t.Fatalf("NewWorkflowChecker: %v", err)
	}
	return checker
}

func workflowOf(content string) *fleet.Workflow {
	sum := sha256.Sum256([]byte(content))
	return &fleet.Workflow{Content: []byte(content), SHA256: hex.EncodeToString(sum[:])}
}

func entryAt(stage fleetpolicy.Stage, baseline string) *cipolicy.Entry {
	return &cipolicy.Entry{
		Name:     "project",
		Baseline: workflowOf(baseline),
		Setting:  cipolicy.Setting{Stage: stage, Profile: "taskfile", Runner: runnerLabel},
	}
}

func workflowRepository() *conformance.Repository {
	return &conformance.Repository{Owner: testOwner, Name: "project", DefaultBranch: "master"}
}

func conformingSnapshot() *conformance.WorkflowSnapshot {
	return &conformance.WorkflowSnapshot{
		HeadSHA: "head",
		Files:   []string{".github", "Taskfile.yml", ".github/workflows"},
		Workflows: []github.File{
			{Path: baselineFile, Content: []byte(baselineContent)},
			{Path: ciFile, Content: []byte(ciContent)},
		},
	}
}

func withoutFile(snapshot *conformance.WorkflowSnapshot, file string) *conformance.WorkflowSnapshot {
	snapshot.Files = slices.DeleteFunc(snapshot.Files, func(f string) bool { return f == file })
	return snapshot
}

func withoutWorkflow(snapshot *conformance.WorkflowSnapshot, path string) *conformance.WorkflowSnapshot {
	snapshot.Workflows = slices.DeleteFunc(snapshot.Workflows, func(f github.File) bool { return f.Path == path })
	return snapshot
}

func withWorkflow(snapshot *conformance.WorkflowSnapshot, path, content string) *conformance.WorkflowSnapshot {
	for i := range snapshot.Workflows {
		if snapshot.Workflows[i].Path == path {
			snapshot.Workflows[i].Content = []byte(content)
			return snapshot
		}
	}
	snapshot.Workflows = append(snapshot.Workflows, github.File{Path: path, Content: []byte(content)})
	return snapshot
}

func check(t *testing.T, stage fleetpolicy.Stage, snapshot *conformance.WorkflowSnapshot) []conformance.Violation {
	t.Helper()
	violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(stage, baselineContent))
	if err != nil {
		t.Fatalf("Check at %s: %v", stage, err)
	}
	return violations
}

func describeViolations(violations []conformance.Violation) string {
	lines := make([]string, 0, len(violations))
	for i := range violations {
		lines = append(lines, violations[i].String())
	}
	return strings.Join(lines, "\n")
}

func requireOne(t *testing.T, violations []conformance.Violation, reported bool, detail ...string) {
	t.Helper()
	if len(violations) != 1 {
		t.Fatalf("got %d violations, want 1:\n%s", len(violations), describeViolations(violations))
	}
	v := &violations[0]
	if v.Repository != testOwner+"/project" || v.Rule != conformance.RuleWorkflowPolicy {
		t.Errorf("violation = %+v, want a workflow policy violation of %s/project", v, testOwner)
	}
	if v.Reported != reported {
		t.Errorf("Reported = %t, want %t: %s", v.Reported, reported, v)
	}
	for _, want := range detail {
		if !strings.Contains(v.Detail, want) {
			t.Errorf("Detail = %q, want it to contain %q", v.Detail, want)
		}
	}
}

func TestCheckFindsNoViolationInAConformingRepositoryAtEveryStage(t *testing.T) {
	for _, stage := range fleetpolicy.Stages() {
		t.Run(string(stage), func(t *testing.T) {
			if violations := check(t, stage, conformingSnapshot()); len(violations) != 0 {
				t.Errorf("violations:\n%s", describeViolations(violations))
			}
		})
	}
}

func TestCheckAcceptsABaselineEqualToTheRenderingOfTheEntryByteForByte(t *testing.T) {
	rendered := strings.Replace(baselineContent, "on: [push, pull_request]", "on: [push, pull_request, workflow_dispatch]", 1)
	snapshot := withWorkflow(conformingSnapshot(), baselineFile, rendered)

	violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(fleetpolicy.StageStrict, rendered))

	if err != nil || len(violations) != 0 {
		t.Errorf("Check = %v, %v; want no violation", violations, err)
	}
	violations, err = newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(fleetpolicy.StageStrict, baselineContent))
	if err != nil || len(violations) != 1 || !strings.Contains(violations[0].Detail, "differs from the rendering") {
		t.Errorf("Check against another rendering = %v, %v; want the baseline to differ", violations, err)
	}
}

func TestCheckFindsNoViolationInARepositoryWithTheBaselineAlone(t *testing.T) {
	snapshot := withoutWorkflow(conformingSnapshot(), ciFile)

	if violations := check(t, fleetpolicy.StageStrict, snapshot); len(violations) != 0 {
		t.Errorf("violations:\n%s", describeViolations(violations))
	}
}

func TestCheckReportsABaselineThatDiffersByOneByte(t *testing.T) {
	variants := map[string]string{
		"a trailing newline added":    baselineContent + "\n",
		"the trailing newline lost":   strings.TrimSuffix(baselineContent, "\n"),
		"a changed character":         strings.Replace(baselineContent, "task build", "task buildx", 1),
		"carriage returns":            strings.ReplaceAll(baselineContent, "\n", "\r\n"),
		"a trailing comment":          baselineContent + "# edited\n",
		"a space after a colon value": strings.Replace(baselineContent, "name: baseline", "name: baseline ", 1),
	}
	want := workflowOf(baselineContent)
	for name, content := range variants {
		t.Run(name, func(t *testing.T) {
			violations := check(t, fleetpolicy.StageGated, withWorkflow(conformingSnapshot(), baselineFile, content))

			prefix := "fails at stage gated: universal rule baseline: " + baselineFile + ": differs from the rendering"
			requireOne(t, violations, false, prefix, want.SHA256)
			if strings.Contains(violations[0].Detail, "missing") {
				t.Errorf("Detail = %q, want a difference and not a missing file", violations[0].Detail)
			}
		})
	}
}

func TestCheckReportsAMissingBaselineByTheStage(t *testing.T) {
	tests := []struct {
		stage    fleetpolicy.Stage
		reported bool
		verdict  string
	}{
		{fleetpolicy.StageSynced, true, "reported at stage synced"},
		{fleetpolicy.StageGated, false, "fails at stage gated"},
		{fleetpolicy.StageStrict, false, "fails at stage strict"},
	}
	want := workflowOf(baselineContent)
	for _, tt := range tests {
		t.Run(string(tt.stage), func(t *testing.T) {
			violations := check(t, tt.stage, withoutWorkflow(conformingSnapshot(), baselineFile))

			requireOne(t, violations, tt.reported, tt.verdict+": universal rule baseline: "+baselineFile+": missing", want.SHA256)
		})
	}
}

func TestCheckTakesOnlyTheExactBaselinePathAsTheBaseline(t *testing.T) {
	snapshot := withoutWorkflow(conformingSnapshot(), baselineFile)
	snapshot = withWorkflow(snapshot, ".github/workflows/baseline.yaml", baselineContent)

	violations := check(t, fleetpolicy.StageSynced, snapshot)

	requireOne(t, violations, true, "universal rule baseline", "missing")
}

func TestCheckReportsAToolchainViolationAtGatedAndFailsItAtStrict(t *testing.T) {
	tests := []struct {
		stage    fleetpolicy.Stage
		reported bool
		verdict  string
	}{
		{fleetpolicy.StageSynced, true, "reported at stage synced"},
		{fleetpolicy.StageGated, true, "reported at stage gated"},
		{fleetpolicy.StageStrict, false, "fails at stage strict"},
	}
	for _, tt := range tests {
		t.Run(string(tt.stage), func(t *testing.T) {
			violations := check(t, tt.stage, withoutFile(conformingSnapshot(), "Taskfile.yml"))

			requireOne(t, violations, tt.reported, tt.verdict+": toolchain rule taskfile: repository: no Taskfile at the repository root")
		})
	}
}

func TestCheckReportsAUniversalRuleViolationAtSyncedAndFailsItAtGated(t *testing.T) {
	ci := strings.Replace(ciContent, "    runs-on: my-runner\n", "    runs-on: my-runner\n    continue-on-error: true\n", 1)
	before, _, found := strings.Cut(ci, "continue-on-error")
	if !found {
		t.Fatal("the workflow lacks continue-on-error")
	}
	line := 1 + strings.Count(before, "\n")
	location := ciFile + ":" + strconv.Itoa(line)
	tests := []struct {
		stage    fleetpolicy.Stage
		reported bool
		verdict  string
	}{
		{fleetpolicy.StageSynced, true, "reported at stage synced"},
		{fleetpolicy.StageGated, false, "fails at stage gated"},
		{fleetpolicy.StageStrict, false, "fails at stage strict"},
	}
	for _, tt := range tests {
		t.Run(string(tt.stage), func(t *testing.T) {
			violations := check(t, tt.stage, withWorkflow(conformingSnapshot(), ciFile, ci))

			requireOne(t, violations, tt.reported, tt.verdict+": universal rule continue-on-error: "+location+": ")
		})
	}
}

func TestCheckReportsEveryViolationTogetherWithItsOwnVerdict(t *testing.T) {
	snapshot := withoutFile(withoutWorkflow(conformingSnapshot(), baselineFile), "Taskfile.yml")

	violations := check(t, fleetpolicy.StageGated, snapshot)

	if len(violations) != 2 {
		t.Fatalf("got %d violations, want the missing baseline and the missing Taskfile:\n%s", len(violations), describeViolations(violations))
	}
	byRule := map[string]bool{}
	for i := range violations {
		switch {
		case strings.Contains(violations[i].Detail, "universal rule baseline"):
			byRule["baseline"] = violations[i].Reported
		case strings.Contains(violations[i].Detail, "toolchain rule taskfile"):
			byRule["taskfile"] = violations[i].Reported
		}
	}
	if reported, ok := byRule["baseline"]; !ok || reported {
		t.Errorf("baseline violation reported = %t (present %t), want it failing at gated", reported, ok)
	}
	if reported, ok := byRule["taskfile"]; !ok || !reported {
		t.Errorf("taskfile violation reported = %t (present %t), want it reported at gated", reported, ok)
	}
}

func TestCheckTurnsAWorkflowThatIsNotYAMLIntoAViolationNotAnError(t *testing.T) {
	broken := map[string]string{
		"an unclosed flow sequence": "name: [unclosed\non: push\n",
		"not YAML at all":           "\x00\x01\x02 : : :\n\t- [",
	}
	for name, content := range broken {
		t.Run(name, func(t *testing.T) {
			snapshot := withWorkflow(conformingSnapshot(), ".github/workflows/broken.yml", content)

			violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(fleetpolicy.StageGated, baselineContent))

			if err != nil {
				t.Fatalf("Check: %v, want the syntax error as a violation", err)
			}
			var syntax *conformance.Violation
			for i := range violations {
				if strings.Contains(violations[i].Detail, "universal rule workflow-syntax: .github/workflows/broken.yml: ") {
					syntax = &violations[i]
				}
			}
			if syntax == nil {
				t.Fatalf("no workflow-syntax violation for broken.yml in:\n%s", describeViolations(violations))
			}
			if syntax.Reported || !strings.HasPrefix(syntax.Detail, "fails at stage gated: ") {
				t.Errorf("violation = %+v, want it failing at gated like any universal rule", syntax)
			}
		})
	}
}

func TestCheckTurnsYAMLThatIsNotAWorkflowIntoViolationsNotAnError(t *testing.T) {
	for name, content := range map[string]string{"a bare scalar": "just text\n", "an empty file": "", "a list": "- a\n- b\n"} {
		t.Run(name, func(t *testing.T) {
			snapshot := withWorkflow(conformingSnapshot(), ".github/workflows/odd.yml", content)

			violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(fleetpolicy.StageGated, baselineContent))

			if err != nil {
				t.Fatalf("Check: %v, want violations", err)
			}
			if len(violations) == 0 || !strings.Contains(describeViolations(violations), ".github/workflows/odd.yml") {
				t.Errorf("violations:\n%s\nwant one naming odd.yml", describeViolations(violations))
			}
		})
	}
}

func TestCheckStillAppliesTheOtherRulesToTheRestOfARepositoryWithABrokenWorkflow(t *testing.T) {
	snapshot := withWorkflow(withoutFile(conformingSnapshot(), "Taskfile.yml"), ".github/workflows/broken.yml", "name: [unclosed\n")

	violations := check(t, fleetpolicy.StageStrict, snapshot)

	text := describeViolations(violations)
	for _, want := range []string{"workflow-syntax", "toolchain rule taskfile"} {
		if !strings.Contains(text, want) {
			t.Errorf("violations lack %q:\n%s", want, text)
		}
	}
}

func TestCheckLintsAgainstTheRunnerLabelOfTheEntry(t *testing.T) {
	snapshot := conformingSnapshot

	t.Run("the label is known", func(t *testing.T) {
		if violations := check(t, fleetpolicy.StageStrict, snapshot()); len(violations) != 0 {
			t.Errorf("violations:\n%s", describeViolations(violations))
		}
	})

	t.Run("another label is not", func(t *testing.T) {
		entry := entryAt(fleetpolicy.StageStrict, baselineContent)
		entry.Setting.Runner = "some-other-runner"

		violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot(), entry)

		if err != nil {
			t.Fatalf("Check: %v", err)
		}
		if text := describeViolations(violations); !strings.Contains(text, "universal rule actionlint") || !strings.Contains(text, "my-runner") {
			t.Errorf("violations:\n%s\nwant an actionlint finding about the label my-runner", text)
		}
	})
}

func TestCheckFailsOnAnEmptyRunnerNamingTheRepository(t *testing.T) {
	entry := entryAt(fleetpolicy.StageStrict, baselineContent)
	entry.Setting.Runner = ""

	violations, err := newChecker(t).Check(t.Context(), workflowRepository(), conformingSnapshot(), entry)

	if !errors.Is(err, workflowfacts.ErrRunnerUnset) || violations != nil {
		t.Fatalf("Check = %v, %v; want ErrRunnerUnset and no violations", violations, err)
	}
	if !strings.Contains(err.Error(), "linting the workflows of "+testOwner+"/project") {
		t.Errorf("err = %q, want it to name the repository", err)
	}
}

func TestCheckFailsOnAnUnknownProfileNamingTheRepository(t *testing.T) {
	entry := entryAt(fleetpolicy.StageStrict, baselineContent)
	entry.Setting.Profile = "gradle"

	violations, err := newChecker(t).Check(t.Context(), workflowRepository(), conformingSnapshot(), entry)

	if !errors.Is(err, fleetpolicy.ErrUnknownProfile) || violations != nil {
		t.Fatalf("Check = %v, %v; want ErrUnknownProfile and no violations", violations, err)
	}
	if !strings.Contains(err.Error(), "evaluating the workflows of "+testOwner+"/project") {
		t.Errorf("err = %q, want it to name the repository", err)
	}
}

func TestCheckWritesNothingOutsideTheScratchDirectoryAndLeavesNoneBehind(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)

	t.Run("a conforming repository", func(t *testing.T) {
		check(t, fleetpolicy.StageStrict, conformingSnapshot())

		requireEmptyDirectory(t, scratch)
	})

	for _, escape := range []string{"../escape.yml", ".github/workflows/../../../escape.yml", "/escape.yml", "../../escape/baseline.yml"} {
		t.Run("a path of "+escape, func(t *testing.T) {
			snapshot := withWorkflow(conformingSnapshot(), escape, ciContent)

			violations, err := newChecker(t).Check(t.Context(), workflowRepository(), snapshot, entryAt(fleetpolicy.StageStrict, baselineContent))

			if err == nil || violations != nil {
				t.Errorf("Check = %v, %v; want an error and no violations for a path that leaves the directory", violations, err)
			}
			requireEmptyDirectory(t, scratch)
		})
	}
}

func requireEmptyDirectory(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("%s holds %v, want it empty", dir, names)
	}
}

func TestCheckDoesNotReorderTheSnapshot(t *testing.T) {
	snapshot := conformingSnapshot()
	snapshot.Files = []string{"Taskfile.yml", ".github/workflows", ".github"}
	before := slices.Clone(snapshot.Files)

	check(t, fleetpolicy.StageStrict, snapshot)

	if !slices.Equal(snapshot.Files, before) {
		t.Errorf("Files = %v after Check, want %v", snapshot.Files, before)
	}
}

func TestCheckNamesTheRepositoryOfTheViolationsAsOwnerSlashName(t *testing.T) {
	repo := &conformance.Repository{Owner: "Some-Owner", Name: "Some-Repo", DefaultBranch: "master"}

	snapshot := withoutWorkflow(conformingSnapshot(), baselineFile)

	violations, err := newChecker(t).Check(t.Context(), repo, snapshot, entryAt(fleetpolicy.StageSynced, baselineContent))

	if err != nil || len(violations) != 1 || violations[0].Repository != "Some-Owner/Some-Repo" {
		t.Errorf("Check = %v, %v; want one violation of Some-Owner/Some-Repo", violations, err)
	}
}

const (
	actionPath   = ".github/actions/a/action.yml"
	dockerAction = "name: a\ndescription: d\nruns:\n  using: docker\n  image: docker://alpine:3\n"
)

var sharedDriftChecker = sync.OnceValues(func() (*conformance.WorkflowChecker, error) {
	return conformance.NewWorkflowChecker(context.Background(), conformance.ReportBaselineDrift())
})

func newDriftChecker(t *testing.T) *conformance.WorkflowChecker {
	t.Helper()
	checker, err := sharedDriftChecker()
	if err != nil {
		t.Fatalf("NewWorkflowChecker with ReportBaselineDrift: %v", err)
	}
	return checker
}

func checkWith(
	t *testing.T, checker *conformance.WorkflowChecker, stage fleetpolicy.Stage, snapshot *conformance.WorkflowSnapshot,
) []conformance.Violation {
	t.Helper()
	violations, err := checker.Check(t.Context(), workflowRepository(), snapshot, entryAt(stage, baselineContent))
	if err != nil {
		t.Fatalf("Check at %s: %v", stage, err)
	}
	return violations
}

func withOtherYAML(snapshot *conformance.WorkflowSnapshot, path, content string) *conformance.WorkflowSnapshot {
	snapshot.OtherYAML = append(snapshot.OtherYAML, github.File{Path: path, Content: []byte(content)})
	return snapshot
}

func TestCheckWithReportBaselineDriftReportsABaselineThatDiffersOrIsMissingAtEveryStage(t *testing.T) {
	snapshots := []struct {
		name   string
		build  func() *conformance.WorkflowSnapshot
		detail string
	}{
		{
			"a baseline that differs",
			func() *conformance.WorkflowSnapshot {
				return withWorkflow(conformingSnapshot(), baselineFile, baselineContent+"# edited\n")
			},
			": differs from the rendering",
		},
		{
			"a missing baseline",
			func() *conformance.WorkflowSnapshot { return withoutWorkflow(conformingSnapshot(), baselineFile) },
			": missing",
		},
	}
	stages := []struct {
		stage         fleetpolicy.Stage
		driftVerdict  string
		plainReported bool
		plainVerdict  string
	}{
		{fleetpolicy.StageSynced, "reported at stage synced", true, "reported at stage synced"},
		{fleetpolicy.StageGated, "reported as drift at stage gated", false, "fails at stage gated"},
		{fleetpolicy.StageStrict, "reported as drift at stage strict", false, "fails at stage strict"},
	}
	for _, snapshot := range snapshots {
		for _, tt := range stages {
			t.Run(snapshot.name+" at "+string(tt.stage), func(t *testing.T) {
				rule := ": universal rule baseline: " + baselineFile + snapshot.detail

				drift := checkWith(t, newDriftChecker(t), tt.stage, snapshot.build())
				requireOne(t, drift, true, tt.driftVerdict+rule)
				if !strings.HasPrefix(drift[0].Detail, tt.driftVerdict+": universal rule baseline") {
					t.Errorf("Detail = %q, want it to start with %q", drift[0].Detail, tt.driftVerdict+": universal rule baseline")
				}

				plain := checkWith(t, newChecker(t), tt.stage, snapshot.build())
				requireOne(t, plain, tt.plainReported, tt.plainVerdict+rule)
			})
		}
	}
}

func TestCheckWithReportBaselineDriftStillFailsEveryOtherViolationOfTheStage(t *testing.T) {
	ci := strings.Replace(ciContent, "    runs-on: my-runner\n", "    runs-on: my-runner\n    continue-on-error: true\n", 1)
	drifted := func() *conformance.WorkflowSnapshot {
		snapshot := withWorkflow(conformingSnapshot(), baselineFile, baselineContent+"# edited\n")
		return withWorkflow(snapshot, ciFile, ci)
	}
	byVerdict := func(violations []conformance.Violation, rule string) *conformance.Violation {
		for i := range violations {
			if strings.Contains(violations[i].Detail, " rule "+rule+": ") {
				return &violations[i]
			}
		}
		t.Fatalf("no %s violation in:\n%s", rule, describeViolations(violations))
		return nil
	}

	t.Run("a universal rule at gated", func(t *testing.T) {
		violations := checkWith(t, newDriftChecker(t), fleetpolicy.StageGated, drifted())

		if len(violations) != 2 {
			t.Fatalf("got %d violations, want the drift and continue-on-error:\n%s", len(violations), describeViolations(violations))
		}
		if v := byVerdict(violations, "baseline"); !v.Reported || !strings.HasPrefix(v.Detail, "reported as drift at stage gated: ") {
			t.Errorf("baseline violation = %+v, want the drift reported", v)
		}
		if v := byVerdict(violations, "continue-on-error"); v.Reported || !strings.HasPrefix(v.Detail, "fails at stage gated: ") {
			t.Errorf("continue-on-error violation = %+v, want it failing at gated", v)
		}
	})

	t.Run("a toolchain rule at strict", func(t *testing.T) {
		ci := strings.Replace(ciContent, "run: task test", "run: make test", 1)
		snapshot := withWorkflow(withoutWorkflow(conformingSnapshot(), baselineFile), ciFile, ci)

		violations := checkWith(t, newDriftChecker(t), fleetpolicy.StageStrict, snapshot)

		if len(violations) != 2 {
			t.Fatalf("got %d violations, want the missing baseline and the command:\n%s", len(violations), describeViolations(violations))
		}
		if v := byVerdict(violations, "baseline"); !v.Reported {
			t.Errorf("baseline violation = %+v, want the drift reported", v)
		}
		if v := byVerdict(violations, "task-run"); v.Reported || !strings.HasPrefix(v.Detail, "fails at stage strict: toolchain rule ") {
			t.Errorf("task-run violation = %+v, want it failing at strict", v)
		}
	})

	t.Run("a workflow that is not YAML at gated", func(t *testing.T) {
		snapshot := withWorkflow(drifted(), ".github/workflows/broken.yml", "name: [unclosed\n")

		violations := checkWith(t, newDriftChecker(t), fleetpolicy.StageGated, snapshot)

		if v := byVerdict(violations, "workflow-syntax"); v.Reported {
			t.Errorf("workflow-syntax violation = %+v, want it failing at gated", v)
		}
	})
}

func TestCheckTurnsAnActionThatIsNotYAMLIntoAViolationNotAnError(t *testing.T) {
	checkers := map[string]func(*testing.T) *conformance.WorkflowChecker{"default": newChecker, "report drift": newDriftChecker}
	for name, newChecker := range checkers {
		t.Run(name, func(t *testing.T) {
			snapshot := withOtherYAML(conformingSnapshot(), actionPath, "name: a\nruns:\n  using: composite\n  steps: [\n")

			violations := checkWith(t, newChecker(t), fleetpolicy.StageGated, snapshot)

			requireOne(t, violations, false, "fails at stage gated: universal rule workflow-syntax: "+actionPath+": ")
		})
	}
}

func TestCheckOnlyScansOtherYAMLFilesThatAreNotActionsForComments(t *testing.T) {
	snapshot := withOtherYAML(conformingSnapshot(), ".github/dependabot.yml", "version: [unclosed\n# a comment\n")

	if violations := check(t, fleetpolicy.StageStrict, snapshot); len(violations) != 0 {
		t.Errorf("violations:\n%s\nwant none for a file that is not an action, whatever it holds", describeViolations(violations))
	}
}

func TestCheckRefusesAZizmorIgnoreCommentInAnyYAMLFileUnderDotGitHub(t *testing.T) {
	snapshot := withOtherYAML(conformingSnapshot(), ".github/dependabot.yml", "version: 2\nupdates: []  # zizmor: ignore[x]\n")
	snapshot = withOtherYAML(snapshot, actionPath, "# zizmor: ignore[y]\n"+dockerAction)

	violations := check(t, fleetpolicy.StageGated, snapshot)

	if len(violations) != 2 {
		t.Fatalf("got %d violations, want one per file:\n%s", len(violations), describeViolations(violations))
	}
	for _, want := range []string{
		"fails at stage gated: universal rule zizmor-suppression: .github/dependabot.yml:2: ",
		"fails at stage gated: universal rule zizmor-suppression: " + actionPath + ":1: ",
	} {
		if !strings.Contains(describeViolations(violations), want) {
			t.Errorf("violations lack %q:\n%s", want, describeViolations(violations))
		}
	}
}

func TestCheckLintsAgainstTheLocalActionsOfTheSnapshot(t *testing.T) {
	ci := strings.Replace(ciContent, "      - run: task test\n",
		"      - uses: ./.github/actions/a\n        with:\n          nope: x\n      - run: task test\n", 1)
	definingInput := strings.Replace(dockerAction, "runs:", "inputs:\n  nope:\n    description: d\nruns:", 1)
	snapshot := func(action string) *conformance.WorkflowSnapshot {
		return withOtherYAML(withWorkflow(conformingSnapshot(), ciFile, ci), actionPath, action)
	}

	t.Run("an input the action defines", func(t *testing.T) {
		if violations := check(t, fleetpolicy.StageStrict, snapshot(definingInput)); len(violations) != 0 {
			t.Errorf("violations:\n%s", describeViolations(violations))
		}
	})

	t.Run("an input the action does not define", func(t *testing.T) {
		violations := check(t, fleetpolicy.StageStrict, snapshot(dockerAction))

		requireOne(t, violations, false, "fails at stage strict: universal rule actionlint: "+ciFile+":", "nope")
	})
}

func TestCheckReadsTheCompositeActionsOfTheSnapshot(t *testing.T) {
	const header = "name: a\ndescription: d\nruns:\n  using: composite\n  steps:\n"
	t.Run("one Task call", func(t *testing.T) {
		snapshot := withOtherYAML(conformingSnapshot(), actionPath, header+"    - run: task build\n      shell: bash\n")

		if violations := check(t, fleetpolicy.StageStrict, snapshot); len(violations) != 0 {
			t.Errorf("violations:\n%s", describeViolations(violations))
		}
	})

	t.Run("a command that is not a Task call", func(t *testing.T) {
		snapshot := withOtherYAML(conformingSnapshot(), actionPath, header+"    - run: echo hi\n      shell: bash\n")

		violations := check(t, fleetpolicy.StageStrict, snapshot)

		requireOne(t, violations, false, "fails at stage strict: toolchain rule task-run: "+actionPath+":6: ")
	})

	t.Run("BASH_ENV in a step", func(t *testing.T) {
		step := "    - run: task build\n      shell: bash\n      env:\n        BASH_ENV: x\n"
		snapshot := withOtherYAML(conformingSnapshot(), actionPath, header+step)

		violations := check(t, fleetpolicy.StageStrict, snapshot)

		requireOne(t, violations, false, "fails at stage strict: toolchain rule shell-env: "+actionPath+":9: ")
	})
}
