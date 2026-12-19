//go:build unit

package fleetpolicy_test

import (
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const ciFile = ".github/workflows/ci.yml"

func ciOnly(src string) repoSpec {
	return repoSpec{files: map[string]string{ciFile: src}}
}

const (
	workflowHead = "name: ci\non: push\njobs:\n"
	buildJob     = "  build:\n    runs-on: ubuntu-latest\n    steps:\n"
)

func h(msg string, line int) hit {
	return hit{file: ciFile, msg: msg, line: line}
}

type ruleCase struct {
	name string
	src  string
	want []hit
}

func runRuleCases(t *testing.T, rule string, cases []ruleCase) {
	t.Helper()
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			requireHits(t, evaluate(t, ciOnly(tt.src)), rule, tt.want)
		})
	}
}

func containsHit(got []fleetpolicy.Violation, want hit) bool {
	for _, g := range got {
		if g.File == want.file && g.Line == want.line && strings.Contains(g.Message, want.msg) {
			return true
		}
	}
	return false
}

func buildWorkflow(steps ...string) string {
	var b strings.Builder
	b.WriteString("name: ci\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n")
	for _, step := range steps {
		b.WriteString("      - " + step + "\n")
	}
	return b.String()
}

func TestAFullyConformingRepositoryHasNoViolations(t *testing.T) {
	src := buildWorkflow("uses: "+setupTaskUses, "run: task build", "run: task -d sub lint GOOS=linux")
	src = strings.Replace(src, "on: push", "on: [push, pull_request]", 1)
	violations := evaluate(t, repoSpec{files: map[string]string{ciFile: src, "Taskfile.yml": "version: '3'\n"}})
	if len(violations) != 0 {
		t.Fatalf("a conforming repository has violations:\n%s", describe(violations))
	}
}

func TestShellRule(t *testing.T) {
	line := func(src, needle string) int { return lineOf(t, src, needle) }
	const (
		workflowDefaults = "name: ci\non: push\ndefaults:\n  run:\n    shell: bash\njobs:\n"
		jobDefaults      = "    defaults:\n      run:\n        shell: pwsh\n"
		step             = "      - run: task build\n"
	)
	workflowShell := workflowDefaults + buildJob + step
	jobShell := workflowHead + "  build:\n    runs-on: ubuntu-latest\n" + jobDefaults + "    steps:\n" + step
	stepShell := workflowHead + buildJob + step + "        shell: sh\n"
	workingDirOnly := "name: ci\non: push\ndefaults:\n  run:\n    working-directory: sub\njobs:\n" + buildJob + step
	all := workflowDefaults + "  build:\n    runs-on: ubuntu-latest\n" + jobDefaults + "    steps:\n" + step + "        shell: sh\n"
	runRuleCases(t, "shell", []ruleCase{
		{"workflow default", workflowShell, []hit{h("defaults.run.shell", line(workflowShell, "shell: bash"))}},
		{"job default", jobShell, []hit{h(`job "build"`, line(jobShell, "shell: pwsh"))}},
		{"step", stepShell, []hit{h(`a step of job "build"`, line(stepShell, "shell: sh"))}},
		{"working directory is not a shell", workingDirOnly, nil},
		{"no shell", buildWorkflow("run: task build"), nil},
		{"all three", all, []hit{
			h("defaults.run.shell", line(all, "shell: bash")),
			h(`job "build"`, line(all, "shell: pwsh")),
			h(`a step of job "build"`, line(all, "shell: sh")),
		}},
	})
}

func TestContinueOnErrorRule(t *testing.T) {
	line := func(src string) int { return lineOf(t, src, "continue-on-error") }
	jobWith := func(value string) string {
		return workflowHead + "  build:\n    runs-on: ubuntu-latest\n    continue-on-error: " + value + "\n    steps:\n      - run: task build\n"
	}
	stepWith := func(value string) string {
		return buildWorkflow("run: task build\n        continue-on-error: " + value)
	}
	const expr = "${{ matrix.experimental }}"
	jobFalse, jobTrue, jobExpr := jobWith("false"), jobWith("true"), jobWith(expr)
	stepFalse, stepTrue, stepExpr := stepWith("false"), stepWith("true"), stepWith(expr)
	runRuleCases(t, "continue-on-error", []ruleCase{
		{"job false", jobFalse, []hit{h(`job "build" sets`, line(jobFalse))}},
		{"job true", jobTrue, []hit{h(`job "build" sets`, line(jobTrue))}},
		{"job expression", jobExpr, []hit{h(`job "build" sets`, line(jobExpr))}},
		{"step expression", stepExpr, []hit{h(`a step of job "build"`, line(stepExpr))}},
		{"step true", stepTrue, []hit{h(`a step of job "build"`, line(stepTrue))}},
		{"step false", stepFalse, []hit{h(`a step of job "build"`, line(stepFalse))}},
		{"absent", buildWorkflow("run: task build"), nil},
	})
}

func permissionsJob(job, permissions string) string {
	return "name: ci\non: push\njobs:\n  " + job + ":\n    runs-on: ubuntu-latest\n" + permissions + "    steps:\n      - run: task build\n"
}

func TestWritePermissionsRule(t *testing.T) {
	const settings = "abrosimov/gh-repo-settings"
	line := func(src, needle string) int { return lineOf(t, src, needle) }
	workflowLevel := func(permissions string) string {
		return "name: ci\non: push\n" + permissions + "jobs:\n  apply:\n    runs-on: ubuntu-latest\n    steps:\n      - run: task build\n"
	}
	workflowWriteAll := workflowLevel("permissions: write-all\n")
	workflowContents := workflowLevel("permissions:\n  contents: write\n")
	jobWriteAll := permissionsJob("apply", "    permissions: write-all\n")
	applyContents := permissionsJob("apply", "    permissions:\n      contents: write\n")
	applyPackages := permissionsJob("apply", "    permissions:\n      packages: write\n")
	applyIDToken := permissionsJob("apply", "    permissions:\n      id-token: write\n")
	applyRead := permissionsJob("apply", "    permissions:\n      contents: read\n      packages: read\n")
	applyBoth := permissionsJob("apply", "    permissions:\n      contents: write\n      packages: write\n")
	publishPackages := permissionsJob("publish", "    permissions:\n      packages: write\n")
	publishContents := permissionsJob("publish", "    permissions:\n      contents: write\n")
	deployContents := permissionsJob("deploy", "    permissions:\n      contents: write\n")
	tests := []struct {
		name string
		repo string
		file string
		src  string
		want []hit
	}{
		{"absent permissions", settings, ciFile, permissionsJob("apply", ""), nil},
		{"read-all", settings, ciFile, workflowLevel("permissions: read-all\n"), nil},
		{"empty permissions", settings, ciFile, permissionsJob("apply", "    permissions: {}\n"), nil},
		{"read scopes", settings, ciFile, applyRead, nil},
		{"workflow write-all", settings, ciFile, workflowWriteAll, []hit{h("write-all", line(workflowWriteAll, "write-all"))}},
		{"job write-all", settings, ciFile, jobWriteAll, []hit{h(`job "apply"`, line(jobWriteAll, "write-all"))}},
		{
			"workflow contents write, even on an allowed job",
			settings, ciFile, workflowContents,
			[]hit{h("every job of the workflow", line(workflowContents, "contents: write"))},
		},
		{"allowed: apply contents", settings, ciFile, applyContents, nil},
		{"allowed: publish packages", settings, ciFile, publishPackages, nil},
		{"apply packages is not allowed", settings, ciFile, applyPackages, []hit{h("packages: write", line(applyPackages, "packages"))}},
		{"apply id-token is not allowed", settings, ciFile, applyIDToken, []hit{h("id-token: write", line(applyIDToken, "id-token"))}},
		{"publish contents is not allowed", settings, ciFile, publishContents, []hit{h("contents: write", line(publishContents, "contents"))}},
		{"another job is not allowed", settings, ciFile, deployContents, []hit{h(`job "deploy"`, line(deployContents, "contents"))}},
		{"allowed scope next to a denied one", settings, ciFile, applyBoth, []hit{h("packages: write", line(applyBoth, "packages"))}},
		{
			"same job in the other owner",
			"abrosimov-tech/gh-repo-settings", ciFile, applyContents,
			[]hit{h("contents: write", line(applyContents, "contents"))},
		},
		{
			"same job in a repository with a longer name",
			settings + "-fork", ciFile, applyContents,
			[]hit{h("contents: write", line(applyContents, "contents"))},
		},
		{
			"same job in another workflow file",
			settings, ".github/workflows/other.yml", applyContents,
			[]hit{{file: ".github/workflows/other.yml", msg: "contents: write", line: line(applyContents, "contents")}},
		},
		{"write-all on a job named in the allowlist", settings, ciFile, jobWriteAll, []hit{h("write-all", line(jobWriteAll, "write-all"))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := repoSpec{name: tt.repo, files: map[string]string{tt.file: tt.src}}
			requireHits(t, evaluate(t, spec), "write-permissions", tt.want)
		})
	}
}

func TestForbiddenTriggerRule(t *testing.T) {
	line := func(src, needle string) int { return lineOf(t, src, needle) }
	withOn := func(on string) string { return "name: ci\n" + on + "jobs:\n" + buildJob + "      - run: task build\n" }
	prTarget := withOn("on: pull_request_target\n")
	prTargetMap := withOn("on:\n  push:\n  pull_request_target:\n    branches: [master]\n")
	workflowRun := withOn("on:\n  workflow_run:\n    workflows: [build]\n    types: [completed]\n")
	both := withOn("on: [push, pull_request_target, workflow_run]\n")
	allowed := withOn("on:\n  push:\n  pull_request:\n  workflow_dispatch:\n  workflow_call:\n  schedule:\n    - cron: '0 0 * * *'\n")
	tests := []ruleCase{
		{"pull_request_target scalar", prTarget, []hit{h("pull_request_target", line(prTarget, "pull_request_target"))}},
		{"pull_request_target mapping", prTargetMap, []hit{h("pull_request_target", line(prTargetMap, "pull_request_target:"))}},
		{"workflow_run", workflowRun, []hit{h("workflow_run", line(workflowRun, "workflow_run:"))}},
		{"both in a sequence", both, []hit{h("pull_request_target", line(both, "on:")), h("workflow_run", line(both, "on:"))}},
		{"safe triggers", allowed, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := violationsOf(evaluate(t, ciOnly(tt.src)), "forbidden-trigger")
			if len(got) != len(tt.want) {
				t.Fatalf("got %d, want %d:\n%s", len(got), len(tt.want), describe(got))
			}
			for _, w := range tt.want {
				if !containsHit(got, w) {
					t.Fatalf("no violation at %s:%d naming %s:\n%s", w.file, w.line, w.msg, describe(got))
				}
			}
		})
	}
}

func requiredCI(on string) string {
	return "name: ci\n" + on + "jobs:\n  required:\n    runs-on: ubuntu-latest\n    steps:\n      - run: task build\n"
}

func TestRequiredTriggersRule(t *testing.T) {
	jobLine := func(src string) int { return lineOf(t, src, "  required:") }
	const noPR, noPush = "does not run on pull_request", "does not run on push to master"
	pushOnly := requiredCI("on: push\n")
	prOnly := requiredCI("on:\n  pull_request:\n")
	dispatch := requiredCI("on: workflow_dispatch\n")
	byName := workflowHead + "  gate:\n    name: required\n    runs-on: ubuntu-latest\n    steps:\n      - run: task build\n"
	notRequired := workflowHead + "  build:\n    name: build\n    runs-on: ubuntu-latest\n    steps:\n      - run: task build\n"
	prTargetOnly := requiredCI("on: [push, pull_request_target]\n")
	runRuleCases(t, "required-triggers", []ruleCase{
		{"job id required with only push", pushOnly, []hit{h(noPR, jobLine(pushOnly))}},
		{"job name required with only push", byName, []hit{h(noPR, lineOf(t, byName, "  gate:"))}},
		{"only pull_request", prOnly, []hit{h(noPush, jobLine(prOnly))}},
		{"neither event", dispatch, []hit{h(noPR, jobLine(dispatch)), h(noPush, jobLine(dispatch))}},
		{"pull_request_target is not pull_request", prTargetOnly, []hit{h(noPR, jobLine(prTargetOnly))}},
		{"no required job", notRequired, nil},
		{"push and pull_request in a sequence", requiredCI("on: [push, pull_request]\n"), nil},
	})
}

func pushFilter(filter string) string {
	return requiredCI("on:\n  push:\n    " + filter + "\n  pull_request:\n")
}

func TestRequiredTriggersRuleBranchFilters(t *testing.T) {
	const noPush = "does not run on push to "
	tests := []struct {
		name    string
		branch  string
		filter  string
		wantMsg string
	}{
		{"branches main with default master", "", "branches: [main]", noPush + "master"},
		{"branches main with default main", "main", "branches: [main]", ""},
		{"star then not master", "", "branches: ['*', '!master']", noPush + "master"},
		{"not master then star re-includes it", "", "branches: ['!master', '*']", ""},
		{"master named after its exclusion", "", "branches: ['*', '!master', master]", ""},
		{"tags alone", "", "tags: ['v*']", noPush + "master"},
		{"tags-ignore alone", "", "tags-ignore: ['v*']", noPush + "master"},
		{"branches and tags", "", "branches: [master]\n    tags: ['v*']", ""},
		{"branches-ignore the default", "", "branches-ignore: [master]", noPush + "master"},
		{"branches-ignore another branch", "", "branches-ignore: [dev]", ""},
		{"glob double star", "", "branches: ['**']", ""},
		{"glob prefix star", "", "branches: ['mas*']", ""},
		{"glob question mark", "", "branches: ['maste?']", ""},
		{"glob for other branches", "", "branches: ['release/**']", noPush + "master"},
		{"star does not cross a slash", "release/1.0", "branches: ['*']", noPush + "release/1.0"},
		{"double star crosses a slash", "release/1.0", "branches: ['**']", ""},
		{"exact name with a slash", "release/1.0", "branches: [release/1.0]", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := pushFilter(tt.filter)
			var want []hit
			if tt.wantMsg != "" {
				want = []hit{h(tt.wantMsg, lineOf(t, src, "  required:"))}
			}
			spec := repoSpec{branch: tt.branch, files: map[string]string{ciFile: src}}
			requireHits(t, evaluate(t, spec), "required-triggers", want)
		})
	}
}

func TestRequiredTriggersRulePathFilters(t *testing.T) {
	line := func(src, needle string) int { return lineOf(t, src, needle) }
	prPaths := requiredCI("on:\n  push:\n  pull_request:\n    paths: ['src/**']\n")
	pushPathsIgnore := pushFilter("paths-ignore: ['docs/**']")
	bothPaths := requiredCI("on:\n  push:\n    paths: ['src/**']\n  pull_request:\n    paths-ignore: ['docs/**']\n")
	withBranches := pushFilter("branches: [master]\n    paths: ['src/**']")
	runRuleCases(t, "required-triggers", []ruleCase{
		{"pull_request paths", prPaths, []hit{h("pull_request trigger", line(prPaths, "paths:"))}},
		{"push paths-ignore", pushPathsIgnore, []hit{h("paths-ignore filter", line(pushPathsIgnore, "paths-ignore:"))}},
		{"path filters on both events", bothPaths, []hit{
			h("push trigger", line(bothPaths, "paths:")),
			h("pull_request trigger", line(bothPaths, "paths-ignore:")),
		}},
		{"branches do not excuse a path filter", withBranches, []hit{h("paths filter", line(withBranches, "paths:"))}},
	})
}

func TestYAMLAnchorsRule(t *testing.T) {
	scalar := workflowHead + "  a:\n    runs-on: &runner ubuntu-latest\n    steps:\n      - run: task a\n" +
		"  b:\n    runs-on: *runner\n    steps:\n      - run: task b\n" +
		"  c:\n    runs-on: *runner\n    steps:\n      - run: task c\n"
	mapping := "name: ci\non: push\nenv: &shared\n  A: '1'\njobs:\n  a:\n    runs-on: ubuntu-latest\n    env: *shared\n" +
		"    steps:\n      - run: task a\n"
	plain := workflowHead + buildJob + "      - run: task a X=a&b Y=*c\n        name: 'a &b *c'\n"
	t.Run("scalar anchor and two aliases", func(t *testing.T) {
		aliasLines := linesOf(scalar, "*runner")
		requireHits(t, evaluate(t, ciOnly(scalar)), "yaml-anchors", []hit{
			h("YAML anchor &runner", lineOf(t, scalar, "&runner")),
			h("YAML alias *runner", aliasLines[0]),
			h("YAML alias *runner", aliasLines[1]),
		})
	})
	t.Run("mapping anchor and alias", func(t *testing.T) {
		requireHits(t, evaluate(t, ciOnly(mapping)), "yaml-anchors", []hit{
			h("YAML anchor &shared", lineOf(t, mapping, "&shared")),
			h("YAML alias *shared", lineOf(t, mapping, "*shared")),
		})
	})
	t.Run("ampersand and star inside scalars are not anchors", func(t *testing.T) {
		requireHits(t, evaluate(t, ciOnly(plain)), "yaml-anchors", nil)
	})
}

func TestZizmorSuppressionRule(t *testing.T) {
	const (
		comment = "zizmor: ignore comment"
		config  = "zizmor configuration"
		rules   = "rules: {}\n"
		pinned  = "uses: actions/checkout@" + sha40
	)
	plain := buildWorkflow(pinned)
	ignoreComment := buildWorkflow(pinned + " # zizmor: ignore[unpinned-uses]")
	noSpace := buildWorkflow(pinned + " #zizmor:ignore[unpinned-uses]")
	crlf := strings.ReplaceAll(ignoreComment, "\n", "\r\n")
	otherComment := buildWorkflow(pinned + " # pinned by zizmor")
	tests := []struct {
		name  string
		files map[string]string
		want  []hit
	}{
		{"clean", map[string]string{ciFile: plain}, nil},
		{"zizmor.yml in .github", map[string]string{".github/zizmor.yml": rules}, []hit{{".github/zizmor.yml", config, 0}}},
		{"zizmor.yaml in .github", map[string]string{".github/zizmor.yaml": rules}, []hit{{".github/zizmor.yaml", config, 0}}},
		{"zizmor.yml at the root", map[string]string{"zizmor.yml": rules}, []hit{{"zizmor.yml", config, 0}}},
		{"zizmor.yaml at the root", map[string]string{"zizmor.yaml": rules}, []hit{{"zizmor.yaml", config, 0}}},
		{"a zizmor.yml inside workflows is a workflow", map[string]string{ciFile: plain, ".github/workflows/zizmor.yml": plain}, nil},
		{"a zizmor.yml in a subdirectory is not discovered", map[string]string{"sub/zizmor.yml": rules}, nil},
		{"ignore comment", map[string]string{ciFile: ignoreComment}, []hit{h(comment, lineOf(t, ignoreComment, "zizmor: ignore"))}},
		{"ignore comment without spaces", map[string]string{ciFile: noSpace}, []hit{h(comment, lineOf(t, noSpace, "zizmor:ignore"))}},
		{"ignore comment in a CRLF file", map[string]string{ciFile: crlf}, []hit{h(comment, lineOf(t, crlf, "zizmor: ignore"))}},
		{"other comment mentioning zizmor", map[string]string{ciFile: otherComment}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireHits(t, evaluate(t, repoSpec{files: tt.files}), "zizmor-suppression", tt.want)
		})
	}
}

func TestActionlintRuleReportsEveryFinding(t *testing.T) {
	repo := repoSpec{files: map[string]string{"Taskfile.yml": "version: '3'\n"}}.load(t)
	repo.Lint = []workflowfacts.Finding{
		{File: ciFile, Kind: "runner-label", Message: `label "other" is unknown`, Line: 6, Column: 14},
		{File: ".github/workflows/b.yml", Kind: "syntax-check", Message: "unexpected key", Line: 2, Column: 1},
	}
	violations, err := newEngine(t).Evaluate(t.Context(), repo, taskProfile)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	requireHits(t, violations, "actionlint", []hit{
		{".github/workflows/b.yml", "unexpected key [syntax-check]", 2},
		h(`label "other" is unknown [runner-label]`, 6),
	})
	for _, v := range violationsOf(violations, "actionlint") {
		if v.Group != fleetpolicy.GroupUniversal {
			t.Fatalf("actionlint violation in group %q, want universal", v.Group)
		}
	}
}

var oneTaskCall = []string{
	"task build",
	"task -d sub lint GOOS=linux",
	"task --dir sub build",
	"task build:all",
	"task build.docker",
	"task _private",
	"task 1step",
	"task build A=1 B_2=x/y.z-w",
	"task build EMPTY=",
	"task build X=a=b",
	"task -d ./sub/dir_1 build",
}

var notOneTaskCall = []string{
	"make build",
	"task",
	"task  build",
	"task build; rm x",
	"task build && rm x",
	"task build || true",
	"task build | tee out",
	"task build > out",
	"task build < in",
	"task build $(whoami)",
	"task build `whoami`",
	"task build X=$HOME",
	"task build X='a b'",
	`task build X="a"`,
	`task build X=a\ b`,
	"task build X=(a)",
	"task build -- extra",
	"task --version",
	"task -x build",
	"task -d sub",
	"task -d 'sub dir' build",
	"task --dir=sub build",
	"./task build",
	"taskbuild",
	"mytask build",
	"echo task build",
	"task build X",
	"task build 1=2",
	"task build X=a Y",
	`""`,
}

func TestTaskRunRuleAcceptsOneCall(t *testing.T) {
	for _, call := range oneTaskCall {
		requireHits(t, evaluate(t, ciOnly(buildWorkflow("run: "+call))), "task-run", nil)
	}
}

func TestTaskRunRuleRejectsAnythingElseAtTheRunLine(t *testing.T) {
	for _, call := range notOneTaskCall {
		src := buildWorkflow("run: " + call)
		violations := violationsOf(evaluate(t, ciOnly(src)), "task-run")
		if len(violations) == 0 {
			t.Fatalf("%q passes the task-run rule", call)
		}
		for _, v := range violations {
			if v.File != ciFile || v.Line != lineOf(t, src, "run: ") {
				t.Fatalf("%q: violation at %s:%d, want the run line", call, v.File, v.Line)
			}
		}
	}
}

func TestTaskRunRuleSpecialForms(t *testing.T) {
	line := func(src string) int { return lineOf(t, src, "run:") }
	multi := buildWorkflow("run: |\n          task build\n          task lint")
	interp := buildWorkflow("run: task build ${{ inputs.x }}")
	interpValue := buildWorkflow("run: task build X=${{ inputs.x }}")
	interpMulti := buildWorkflow("run: |\n          task build\n          echo ${{ inputs.x }}")
	makeBuild := buildWorkflow("run: make build")
	const notOne, interpolates = "is not one Task call", "interpolates ${{ }}"
	cases := []ruleCase{
		{"a block holding one line", buildWorkflow("run: |\n          task build"), nil},
		{"a keep-chomped block with trailing blank lines", buildWorkflow("run: |+\n          task build\n\n"), nil},
		{"a folded block reaches the shell as one line", buildWorkflow("run: >\n          task build\n          X=1"), nil},
		{"two lines", multi, []hit{h("spans several lines", line(multi))}},
		{"make build names the command", makeBuild, []hit{h(`run "make build" in job "build" `+notOne, line(makeBuild))}},
		{"expression after the target", interp, []hit{h(interpolates, line(interp)), h(notOne, line(interp))}},
		{"expression in a value", interpValue, []hit{h(interpolates, line(interpValue)), h(notOne, line(interpValue))}},
		{"expression on a second line", interpMulti, []hit{h(interpolates, line(interpMulti)), h("spans several lines", line(interpMulti))}},
		{"a step that uses an action has no command", buildWorkflow("uses: actions/checkout@" + sha40), nil},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := violationsOf(evaluate(t, ciOnly(tt.src)), "task-run")
			if len(got) != len(tt.want) {
				t.Fatalf("got %d violation(s), want %d:\n%s", len(got), len(tt.want), describe(got))
			}
			for _, w := range tt.want {
				if !containsHit(got, w) {
					t.Fatalf("no violation at %s:%d containing %q:\n%s", w.file, w.line, w.msg, describe(got))
				}
			}
			for _, g := range got {
				if g.Group != fleetpolicy.GroupToolchain {
					t.Fatalf("task-run violation in group %q, want toolchain", g.Group)
				}
			}
		})
	}
}

func TestTaskfileRule(t *testing.T) {
	names := []string{
		"Taskfile.yml", "taskfile.yml", "Taskfile.yaml", "taskfile.yaml",
		"Taskfile.dist.yml", "taskfile.dist.yml", "Taskfile.dist.yaml", "taskfile.dist.yaml",
	}
	for _, name := range names {
		t.Run("accepts "+name, func(t *testing.T) {
			requireHits(t, evaluate(t, repoSpec{files: map[string]string{name: "version: '3'\n"}}), "taskfile", nil)
		})
	}
	missing := []map[string]string{
		{},
		{"README.md": "x"},
		{".github/Taskfile.yml": "version: '3'\n"},
		{"sub/Taskfile.yml": "version: '3'\n"},
		{"TASKFILE.yml": "version: '3'\n"},
		{"Taskfile": "version: '3'\n"},
		{"Taskfile.json": "{}"},
		{"Makefile": "all:\n"},
	}
	for i, files := range missing {
		violations := evaluate(t, repoSpec{files: files})
		requireHits(t, violations, "taskfile", []hit{{"", "no Taskfile", 0}})
		if violationsOf(violations, "taskfile")[0].Group != fleetpolicy.GroupToolchain {
			t.Fatalf("case %d: taskfile violation is not in the toolchain group", i)
		}
	}
}

func TestSetupTaskRule(t *testing.T) {
	const setup = "uses: " + setupTaskUses
	const action = "uses: abrosimov/.github/.github/actions/setup-task"
	const before = "before setting up Task"
	checkout := "uses: actions/checkout@" + sha40
	runFirst := buildWorkflow("run: task first", setup)
	setupAfterOne := buildWorkflow(checkout, "run: task first", setup, "run: task second")
	rejected := func(name, step string) ruleCase {
		src := buildWorkflow(step, "run: task build")
		return ruleCase{name, src, []hit{h(before, lineOf(t, src, "run: task build"))}}
	}
	noSetup := buildWorkflow("run: task build")
	reusable := workflowHead + "  call:\n    uses: abrosimov/.github/.github/workflows/x.yml@" + sha40 + "\n"
	runRuleCases(t, "setup-task", []ruleCase{
		{"set up before the first run", buildWorkflow(setup, "run: task build"), nil},
		{"set up before several runs", buildWorkflow(checkout, setup, "run: task a", "run: task b"), nil},
		{"set up after the run", runFirst, []hit{h(`job "build" runs a command `+before, lineOf(t, runFirst, "run: task first"))}},
		{"between two runs", setupAfterOne, []hit{h(`job "build"`, lineOf(t, setupAfterOne, "run: task first"))}},
		{"no setup at all", noSetup, []hit{h(before, lineOf(t, noSetup, "run: task build"))}},
		{"only uses steps", buildWorkflow(checkout), nil},
		{"a job calling a reusable workflow has no steps", reusable, nil},
		rejected("tag instead of a commit", action+"@v1"),
		rejected("branch ref", action+"@master"),
		rejected("short commit", action+"@"+sha40[:39]),
		rejected("long commit", action+"@"+sha40+"0"),
		rejected("sha256 length commit", action+"@"+sha40+sha40[:24]),
		rejected("upper-case commit", action+"@"+strings.ToUpper(sha40)),
		rejected("commit with a suffix", action+"@"+sha40+"-evil"),
		rejected("another action with the same prefix", action+"-evil@"+sha40),
		rejected("another owner", "uses: evil/.github/.github/actions/setup-task@"+sha40),
		rejected("a local copy", "uses: ./.github/actions/setup-task"),
	})
}

func TestSetupTaskRuleJudgesEachJobAlone(t *testing.T) {
	src := workflowHead +
		"  good:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: " + setupTaskUses + "\n      - run: task a\n" +
		"  bad:\n    runs-on: ubuntu-latest\n    steps:\n      - run: task b\n" +
		"  uses-only:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@" + sha40 + "\n"
	requireHits(t, evaluate(t, ciOnly(src)), "setup-task", []hit{h(`job "bad"`, lineOf(t, src, "run: task b"))})
}

func TestRulesCoverEveryWorkflowFile(t *testing.T) {
	bad := "name: x\non: workflow_run\njobs:\n" + buildJob + "      - uses: actions/checkout@" + sha40 + "\n"
	violations := evaluate(t, repoSpec{files: map[string]string{
		".github/workflows/a.yml":     bad,
		".github/workflows/b.yaml":    bad,
		".github/workflows/c.txt":     bad,
		".github/workflows/sub/d.yml": bad,
		"Taskfile.yml":                "version: '3'\n",
	}})
	requireHits(t, violations, "forbidden-trigger", []hit{
		{".github/workflows/a.yml", "workflow_run", 2},
		{".github/workflows/b.yaml", "workflow_run", 2},
	})
}
