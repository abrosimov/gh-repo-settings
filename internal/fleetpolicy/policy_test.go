//go:build unit

package fleetpolicy_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const (
	defaultRepo   = "abrosimov/proj"
	defaultBranch = "master"
	taskProfile   = "taskfile"
	sha40         = "0123456789abcdef0123456789abcdef01234567"
	setupTaskUses = "abrosimov/.github/.github/actions/setup-task@" + sha40
)

var sharedEngine = sync.OnceValues(func() (*fleetpolicy.Engine, error) {
	return fleetpolicy.NewEngine(context.Background())
})

func newEngine(t *testing.T) *fleetpolicy.Engine {
	t.Helper()
	engine, err := sharedEngine()
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	return engine
}

type repoSpec struct {
	files   map[string]string
	actions []workflowfacts.Action
	name    string
	branch  string
}

func (s repoSpec) load(t *testing.T) *workflowfacts.Repository {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, content := range s.files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	repo, unparsable, err := workflowfacts.Normalise(fsys)
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if len(unparsable) != 0 {
		t.Fatalf("the fixture has files that are not YAML: %v", unparsable)
	}
	repo.Actions = append(repo.Actions, s.actions...)
	repo.Name = cmpOr(s.name, defaultRepo)
	repo.DefaultBranch = cmpOr(s.branch, defaultBranch)
	return repo
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func evaluate(t *testing.T, spec repoSpec) []fleetpolicy.Violation {
	t.Helper()
	violations, err := newEngine(t).Evaluate(t.Context(), spec.load(t), taskProfile)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return violations
}

type hit struct {
	file string
	msg  string
	line int
}

func violationsOf(violations []fleetpolicy.Violation, rule string) []fleetpolicy.Violation {
	var matched []fleetpolicy.Violation
	for _, v := range violations {
		if v.Rule == rule {
			matched = append(matched, v)
		}
	}
	return matched
}

func requireHits(t *testing.T, violations []fleetpolicy.Violation, rule string, want []hit) {
	t.Helper()
	got := violationsOf(violations, rule)
	if len(got) != len(want) {
		t.Fatalf("rule %s: got %d violation(s), want %d:\n%s", rule, len(got), len(want), describe(got))
	}
	for i, w := range want {
		g := got[i]
		if g.File != w.file || g.Line != w.line || !strings.Contains(g.Message, w.msg) {
			t.Fatalf("rule %s, violation %d: got %s:%d %q, want %s:%d containing %q", rule, i, g.File, g.Line, g.Message, w.file, w.line, w.msg)
		}
	}
}

func describe(violations []fleetpolicy.Violation) string {
	lines := make([]string, 0, len(violations))
	for _, v := range violations {
		lines = append(lines, "  "+v.Rule+" "+v.File+":"+strconv.Itoa(v.Line)+" "+v.Message)
	}
	return strings.Join(lines, "\n")
}

func linesOf(src, needle string) []int {
	var lines []int
	for i, text := range strings.Split(src, "\n") {
		if strings.Contains(text, needle) {
			lines = append(lines, i+1)
		}
	}
	return lines
}

func lineOf(t *testing.T, src, needle string) int {
	t.Helper()
	lines := linesOf(src, needle)
	if len(lines) == 0 {
		t.Fatalf("%q does not occur in the source", needle)
	}
	return lines[0]
}

func TestNewEngineCompilesAndEvaluatesAMinimalRepository(t *testing.T) {
	engine, err := fleetpolicy.NewEngine(t.Context())
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	repo := &workflowfacts.Repository{
		Name:          defaultRepo,
		DefaultBranch: defaultBranch,
		Files:         []string{"Taskfile.yml"},
		Workflows:     []workflowfacts.Workflow{},
		Lint:          []workflowfacts.Finding{},
	}
	violations, err := engine.Evaluate(t.Context(), repo, taskProfile)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("a repository with a Taskfile and no workflows has violations:\n%s", describe(violations))
	}
}

func TestProfilesListsTaskfileOnly(t *testing.T) {
	if got := fleetpolicy.Profiles(); !slices.Equal(got, []string{taskProfile}) {
		t.Fatalf("Profiles() = %v, want [%s]", got, taskProfile)
	}
}

func TestCheckProfile(t *testing.T) {
	if err := fleetpolicy.CheckProfile(taskProfile); err != nil {
		t.Fatalf("CheckProfile(%s): %v", taskProfile, err)
	}
	for _, profile := range []string{"", "Taskfile", "universal", "toolchain", "taskfile/", " taskfile"} {
		err := fleetpolicy.CheckProfile(profile)
		if !errors.Is(err, fleetpolicy.ErrUnknownProfile) {
			t.Fatalf("CheckProfile(%q) = %v, want ErrUnknownProfile", profile, err)
		}
		if !strings.Contains(err.Error(), taskProfile) {
			t.Fatalf("CheckProfile(%q) does not list the known profiles: %v", profile, err)
		}
	}
}

func TestEvaluateRejectsAnUnknownProfile(t *testing.T) {
	engine := newEngine(t)
	repo := repoSpec{files: map[string]string{"Taskfile.yml": "version: '3'\n"}}.load(t)
	for _, profile := range []string{"bogus", "", "universal"} {
		violations, err := engine.Evaluate(t.Context(), repo, profile)
		if !errors.Is(err, fleetpolicy.ErrUnknownProfile) {
			t.Fatalf("Evaluate(%q) error = %v, want ErrUnknownProfile", profile, err)
		}
		if violations != nil {
			t.Fatalf("Evaluate(%q) returned violations with the error: %v", profile, violations)
		}
	}
}

func TestEvaluateMissingTaskfileIsOneToolchainViolation(t *testing.T) {
	violations := evaluate(t, repoSpec{files: map[string]string{"README.md": "x"}})
	if len(violations) != 1 {
		t.Fatalf("want exactly the taskfile violation:\n%s", describe(violations))
	}
	v := violations[0]
	if v.Rule != "taskfile" || v.Group != fleetpolicy.GroupToolchain || v.File != "" || v.Line != 0 {
		t.Fatalf("unexpected violation %+v", v)
	}
}

func TestEvaluateAcceptsFactsWithNullLists(t *testing.T) {
	engine := newEngine(t)
	violations, err := engine.Evaluate(t.Context(), &workflowfacts.Repository{Name: defaultRepo, DefaultBranch: defaultBranch}, taskProfile)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	requireHits(t, violations, "taskfile", []hit{{file: "", line: 0, msg: "no Taskfile"}})
	if len(violations) != 1 {
		t.Fatalf("null lists must evaluate as empty:\n%s", describe(violations))
	}
}

func TestEvaluateTagsEachViolationWithItsGroup(t *testing.T) {
	src := "name: ci\non: pull_request_target\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: make\n"
	violations := evaluate(t, repoSpec{files: map[string]string{".github/workflows/ci.yml": src}})
	groups := map[string]fleetpolicy.Group{}
	for _, v := range violations {
		groups[v.Rule] = v.Group
	}
	want := map[string]fleetpolicy.Group{
		"forbidden-trigger": fleetpolicy.GroupUniversal,
		"taskfile":          fleetpolicy.GroupToolchain,
		"task-run":          fleetpolicy.GroupToolchain,
		"setup-task":        fleetpolicy.GroupToolchain,
	}
	if len(groups) != len(want) {
		t.Fatalf("got rules %v, want %v:\n%s", groups, want, describe(violations))
	}
	for rule, group := range want {
		if groups[rule] != group {
			t.Fatalf("rule %s has group %q, want %q", rule, groups[rule], group)
		}
	}
}

func TestEvaluateSortsByFileThenLineThenRule(t *testing.T) {
	const jobHead = "jobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n"
	first := "name: a\non: pull_request_target\n" + jobHead + "      - run: make\n        shell: bash\n"
	second := "name: b\non: workflow_run\n" + jobHead + "      - uses: " + setupTaskUses + "\n      - run: task build\n"
	violations := evaluate(t, repoSpec{files: map[string]string{
		".github/workflows/b.yml": second,
		".github/workflows/a.yml": first,
	}})
	if len(violations) < 4 {
		t.Fatalf("fixture produced too few violations to show an order:\n%s", describe(violations))
	}
	sorted := slices.IsSortedFunc(violations, func(a, b fleetpolicy.Violation) int {
		return strings.Compare(sortKey(a), sortKey(b))
	})
	if !sorted {
		t.Fatalf("violations are not sorted by file, line, rule:\n%s", describe(violations))
	}
	if violations[0].File != "" {
		t.Fatalf("the repository-level violation (no file) sorts first, got %q first", violations[0].File)
	}
}

func sortKey(v fleetpolicy.Violation) string {
	return fmt.Sprintf("%s\x00%06d\x00%s\x00%s", v.File, v.Line, v.Rule, v.Message)
}

func TestEvaluateIsIndependentBetweenRepositories(t *testing.T) {
	engine := newEngine(t)
	dirty := repoSpec{files: map[string]string{".github/workflows/ci.yml": "name: ci\non: workflow_run\njobs: {}\n"}}.load(t)
	clean := repoSpec{files: map[string]string{"Taskfile.yml": "version: '3'\n"}}.load(t)
	if _, err := engine.Evaluate(t.Context(), dirty, taskProfile); err != nil {
		t.Fatalf("Evaluate(dirty): %v", err)
	}
	violations, err := engine.Evaluate(t.Context(), clean, taskProfile)
	if err != nil {
		t.Fatalf("Evaluate(clean): %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("a violation leaked from the previous repository:\n%s", describe(violations))
	}
}

func TestSyntaxViolations(t *testing.T) {
	errWorkflow := errors.New("parsing .github/workflows/bad.yml: line 2: unclosed flow sequence")
	errAction := errors.New("parsing .github/actions/x/action.yml: yaml: line 5: did not find expected node content")
	violations := fleetpolicy.SyntaxViolations([]workflowfacts.Unparsable{
		{File: ".github/workflows/bad.yml", Err: errWorkflow},
		{File: ".github/actions/x/action.yml", Err: errAction},
	})
	want := []fleetpolicy.Violation{
		{Rule: "workflow-syntax", File: ".github/workflows/bad.yml", Message: errWorkflow.Error(), Group: fleetpolicy.GroupUniversal},
		{Rule: "workflow-syntax", File: ".github/actions/x/action.yml", Message: errAction.Error(), Group: fleetpolicy.GroupUniversal},
	}
	if !slices.Equal(violations, want) {
		t.Fatalf("SyntaxViolations = %+v, want %+v", violations, want)
	}
	for _, v := range violations {
		if v.Line != 0 {
			t.Fatalf("a file that is not YAML has no line, got %d for %s", v.Line, v.File)
		}
	}
}

func TestSyntaxViolationsOfNothingIsEmpty(t *testing.T) {
	for name, in := range map[string][]workflowfacts.Unparsable{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			if got := fleetpolicy.SyntaxViolations(in); len(got) != 0 {
				t.Fatalf("SyntaxViolations(%s) = %+v, want none", name, got)
			}
		})
	}
}

func TestSyntaxViolationRuleNameIsExported(t *testing.T) {
	if fleetpolicy.RuleWorkflowSyntax != "workflow-syntax" {
		t.Fatalf("RuleWorkflowSyntax = %q", fleetpolicy.RuleWorkflowSyntax)
	}
}

func TestStagesAreOrderedAndFresh(t *testing.T) {
	want := []fleetpolicy.Stage{fleetpolicy.StageOff, fleetpolicy.StageSynced, fleetpolicy.StageGated, fleetpolicy.StageStrict}
	got := fleetpolicy.Stages()
	if !slices.Equal(got, want) {
		t.Fatalf("Stages() = %v, want %v", got, want)
	}
	got[0] = "tampered"
	if fleetpolicy.Stages()[0] != fleetpolicy.StageOff {
		t.Fatal("Stages() returns a shared slice")
	}
}

func TestParseStage(t *testing.T) {
	for _, stage := range []string{"off", "synced", "gated", "strict"} {
		got, err := fleetpolicy.ParseStage(stage)
		if err != nil || string(got) != stage {
			t.Fatalf("ParseStage(%q) = %q, %v", stage, got, err)
		}
	}
	for _, stage := range []string{"", "Strict", "STRICT", " gated", "gated ", "bogus", "off\n"} {
		got, err := fleetpolicy.ParseStage(stage)
		if !errors.Is(err, fleetpolicy.ErrUnknownStage) {
			t.Fatalf("ParseStage(%q) error = %v, want ErrUnknownStage", stage, err)
		}
		if got != "" {
			t.Fatalf("ParseStage(%q) returned %q with the error", stage, got)
		}
		if !strings.Contains(err.Error(), "off, synced, gated, strict") {
			t.Fatalf("ParseStage(%q) does not list the stages: %v", stage, err)
		}
	}
}

func TestStageFails(t *testing.T) {
	tests := []struct {
		stage     fleetpolicy.Stage
		universal bool
		toolchain bool
	}{
		{fleetpolicy.StageOff, false, false},
		{fleetpolicy.StageSynced, false, false},
		{fleetpolicy.StageGated, true, false},
		{fleetpolicy.StageStrict, true, true},
		{fleetpolicy.Stage("bogus"), false, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.stage), func(t *testing.T) {
			if got := tt.stage.Fails(fleetpolicy.GroupUniversal); got != tt.universal {
				t.Fatalf("Fails(universal) = %v, want %v", got, tt.universal)
			}
			if got := tt.stage.Fails(fleetpolicy.GroupToolchain); got != tt.toolchain {
				t.Fatalf("Fails(toolchain) = %v, want %v", got, tt.toolchain)
			}
		})
	}
}
