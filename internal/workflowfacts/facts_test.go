//go:build unit

package workflowfacts_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

var errDisk = errors.New("disk failure")

type failingFS struct {
	fstest.MapFS

	failRead string
	failDir  string
}

func (f failingFS) Open(name string) (fs.File, error) {
	if name == f.failRead {
		return nil, &fs.PathError{Op: "open", Path: name, Err: errDisk}
	}
	return f.MapFS.Open(name)
}

func (f failingFS) ReadFile(name string) ([]byte, error) {
	if name == f.failRead {
		return nil, &fs.PathError{Op: "read", Path: name, Err: errDisk}
	}
	return f.MapFS.ReadFile(name)
}

func (f failingFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == f.failDir {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: errDisk}
	}
	return f.MapFS.ReadDir(name)
}

func mapFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

func lineOf(t *testing.T, src, needle string) int {
	t.Helper()
	for i, text := range strings.Split(src, "\n") {
		if strings.Contains(text, needle) {
			return i + 1
		}
	}
	t.Fatalf("%q does not occur in the source", needle)
	return 0
}

const richWorkflow = `# top comment
name: ci
on:
  push:
    branches: [master, 'release/**']
    paths-ignore: ['docs/**']
  pull_request:
    tags: ['v*']
    branches-ignore: [wip]
  schedule:
    - cron: '0 0 * * *'
  workflow_dispatch:
permissions:
  contents: read
  actions: write
defaults:
  run:
    shell: bash
jobs:
  zeta:
    runs-on: ubuntu-latest
    continue-on-error: ${{ matrix.x }}
    permissions: write-all
    defaults:
      run:
        shell: pwsh
    steps:
      - name: a
        run: task a
        shell: sh
        continue-on-error: false
      - uses: actions/checkout@abc # pinned
  alpha:
    name: Alpha
    uses: org/repo/.github/workflows/w.yml@sha
`

func normalise(t *testing.T, content string) *workflowfacts.Workflow {
	t.Helper()
	workflow, err := workflowfacts.NormaliseWorkflow(".github/workflows/ci.yml", []byte(content))
	if err != nil {
		t.Fatalf("NormaliseWorkflow: %v", err)
	}
	return workflow
}

func triggerOf(t *testing.T, workflow *workflowfacts.Workflow, event string) workflowfacts.Trigger {
	t.Helper()
	for _, trigger := range workflow.Triggers {
		if trigger.Event == event {
			return trigger
		}
	}
	t.Fatalf("no %s trigger in %+v", event, workflow.Triggers)
	return workflowfacts.Trigger{}
}

func requireSame[T any](t *testing.T, label string, got, want T) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: encoding the result: %v", label, err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: encoding the expectation: %v", label, err)
	}
	if !bytes.Equal(gotJSON, wantJSON) {
		t.Fatalf("%s:\n got %s\nwant %s", label, gotJSON, wantJSON)
	}
}

func TestNormaliseWorkflowTriggers(t *testing.T) {
	line := func(needle string) int { return lineOf(t, richWorkflow, needle) }
	workflow := normalise(t, richWorkflow)
	if workflow.File != ".github/workflows/ci.yml" {
		t.Fatalf("File = %q", workflow.File)
	}
	events := make([]string, 0, len(workflow.Triggers))
	for _, trigger := range workflow.Triggers {
		events = append(events, trigger.Event)
	}
	slices.Sort(events)
	if want := []string{"pull_request", "push", "schedule", "workflow_dispatch"}; !slices.Equal(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
	requireSame(t, "push", triggerOf(t, workflow, "push"), workflowfacts.Trigger{
		Event:       "push",
		Line:        line("  push:"),
		Branches:    &workflowfacts.Filter{Patterns: []string{"master", "release/**"}, Line: line("branches: [master")},
		PathsIgnore: &workflowfacts.Filter{Patterns: []string{"docs/**"}, Line: line("paths-ignore:")},
	})
	requireSame(t, "pull_request", triggerOf(t, workflow, "pull_request"), workflowfacts.Trigger{
		Event:          "pull_request",
		Line:           line("  pull_request:"),
		Tags:           &workflowfacts.Filter{Patterns: []string{"v*"}, Line: line("tags:")},
		BranchesIgnore: &workflowfacts.Filter{Patterns: []string{"wip"}, Line: line("branches-ignore:")},
	})
	requireSame(t, "schedule", triggerOf(t, workflow, "schedule"), workflowfacts.Trigger{Event: "schedule", Line: line("  schedule:")})
	requireSame(t, "workflow_dispatch", triggerOf(t, workflow, "workflow_dispatch"),
		workflowfacts.Trigger{Event: "workflow_dispatch", Line: line("workflow_dispatch:")})
}

func TestNormaliseWorkflowScalarAndSequenceTriggers(t *testing.T) {
	scalar := normalise(t, "name: ci\non: push\njobs: {}\n")
	if len(scalar.Triggers) != 1 || scalar.Triggers[0].Event != "push" || scalar.Triggers[0].Branches != nil || scalar.Triggers[0].Line != 2 {
		t.Fatalf("scalar trigger = %+v", scalar.Triggers)
	}
	sequence := normalise(t, "name: ci\non: [push, pull_request]\njobs: {}\n")
	if len(sequence.Triggers) != 2 || sequence.Triggers[0].Event != "push" || sequence.Triggers[1].Event != "pull_request" {
		t.Fatalf("sequence triggers = %+v", sequence.Triggers)
	}
}

func TestNormaliseWorkflowPermissionsAndShell(t *testing.T) {
	line := func(needle string) int { return lineOf(t, richWorkflow, needle) }
	workflow := normalise(t, richWorkflow)
	if workflow.Permissions == nil || workflow.Permissions.Line == 0 {
		t.Fatalf("workflow permissions = %+v", workflow.Permissions)
	}
	requireSame(t, "scopes sorted by name", workflow.Permissions.Scopes, []workflowfacts.PermissionScope{
		{Name: "actions", Access: "write", Line: line("actions: write")},
		{Name: "contents", Access: "read", Line: line("contents: read")},
	})
	if workflow.Permissions.All != "" {
		t.Fatalf("All = %q for a workflow that lists scopes", workflow.Permissions.All)
	}
	requireSame(t, "default shell", workflow.DefaultShell, &workflowfacts.Value{Value: "bash", Line: line("shell: bash")})
}

func TestNormaliseWorkflowAbsentOptionalFactsAreNil(t *testing.T) {
	src := "name: ci\non: push\ndefaults:\n  run:\n    working-directory: sub\njobs:\n  build:\n    runs-on: ubuntu-latest\n" +
		"    steps:\n      - run: task build\n"
	workflow := normalise(t, src)
	if workflow.Permissions != nil || workflow.DefaultShell != nil {
		t.Fatalf("absent permissions and shell must be nil: %+v %+v", workflow.Permissions, workflow.DefaultShell)
	}
	requireSame(t, "job", workflow.Jobs[0], workflowfacts.Job{
		ID:   "build",
		Line: lineOf(t, src, "  build:"),
		Steps: []workflowfacts.Step{{
			Run:  &workflowfacts.Value{Value: "task build", Line: lineOf(t, src, "run: task build")},
			Line: lineOf(t, src, "- run:"),
		}},
	})
}

func TestNormaliseWorkflowPermissionForms(t *testing.T) {
	tests := []struct {
		permissions string
		all         string
		scopes      int
	}{
		{"permissions: write-all\n", "write-all", 0},
		{"permissions: read-all\n", "read-all", 0},
		{"permissions: {}\n", "", 0},
		{"permissions:\n  contents: write\n  id-token: write\n  packages: read\n", "", 3},
	}
	for _, tt := range tests {
		workflow := normalise(t, "name: ci\non: push\n"+tt.permissions+"jobs: {}\n")
		p := workflow.Permissions
		if p == nil || p.All != tt.all || len(p.Scopes) != tt.scopes || p.Scopes == nil {
			t.Fatalf("%q: permissions = %+v", tt.permissions, p)
		}
	}
}

func TestNormaliseWorkflowJobsAndSteps(t *testing.T) {
	line := func(needle string) int { return lineOf(t, richWorkflow, needle) }
	workflow := normalise(t, richWorkflow)
	if len(workflow.Jobs) != 2 || workflow.Jobs[0].ID != "alpha" || workflow.Jobs[1].ID != "zeta" {
		t.Fatalf("jobs must be sorted by id: %+v", workflow.Jobs)
	}
	requireSame(t, "alpha", workflow.Jobs[0], workflowfacts.Job{
		ID:    "alpha",
		Name:  "Alpha",
		Uses:  "org/repo/.github/workflows/w.yml@sha",
		Steps: []workflowfacts.Step{},
		Line:  line("  alpha:"),
	})
	requireSame(t, "zeta", workflow.Jobs[1], workflowfacts.Job{
		ID:              "zeta",
		Line:            line("  zeta:"),
		DefaultShell:    &workflowfacts.Value{Value: "pwsh", Line: line("shell: pwsh")},
		ContinueOnError: &workflowfacts.Value{Value: "${{ matrix.x }}", Line: line("continue-on-error: ${{")},
		Permissions: &workflowfacts.Permissions{
			All:    "write-all",
			Scopes: []workflowfacts.PermissionScope{},
			Line:   line("permissions: write-all"),
		},
		Steps: []workflowfacts.Step{
			{
				Run:             &workflowfacts.Value{Value: "task a", Line: line("run: task a")},
				Shell:           &workflowfacts.Value{Value: "sh", Line: line("shell: sh")},
				ContinueOnError: &workflowfacts.Value{Value: "false", Line: line("continue-on-error: false")},
				Line:            line("- name: a"),
			},
			{Uses: "actions/checkout@abc", Line: line("uses: actions/checkout")},
		},
	})
}

func TestNormaliseWorkflowRunLineOfBlockScalar(t *testing.T) {
	src := "name: ci\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n" +
		"      - run: |\n          task a\n          task b\n"
	step := normalise(t, src).Jobs[0].Steps[0]
	if step.Run == nil || step.Run.Value != "task a\ntask b\n" {
		t.Fatalf("run = %+v", step.Run)
	}
	if want := lineOf(t, src, "run: |"); step.Run.Line != want {
		t.Fatalf("run line = %d, want the line of the run key, %d", step.Run.Line, want)
	}
}

func TestNormaliseWorkflowAnchors(t *testing.T) {
	src := "name: ci\non: push\njobs:\n  a:\n    runs-on: &runner ubuntu-latest\n    steps:\n      - run: task a\n" +
		"  b:\n    runs-on: *runner\n    steps:\n      - run: task b\n"
	workflow := normalise(t, src)
	want := []workflowfacts.Anchor{
		{Kind: workflowfacts.AnchorDefinition, Name: "runner", Line: lineOf(t, src, "&runner")},
		{Kind: workflowfacts.AnchorAlias, Name: "runner", Line: lineOf(t, src, "*runner")},
	}
	if !slices.Equal(workflow.Anchors, want) {
		t.Fatalf("anchors = %+v, want %+v", workflow.Anchors, want)
	}
	if len(workflow.Jobs) != 2 || workflow.Jobs[1].ID != "b" {
		t.Fatalf("jobs = %+v", workflow.Jobs)
	}
	none := normalise(t, "name: ci\non: push\njobs: {}\n")
	if none.Anchors == nil || len(none.Anchors) != 0 {
		t.Fatalf("a workflow without anchors has an empty, non-nil list: %#v", none.Anchors)
	}
}

func TestNormaliseWorkflowComments(t *testing.T) {
	workflow := normalise(t, richWorkflow)
	want := []workflowfacts.Comment{
		{Text: "# top comment", Line: 1},
		{Text: "# pinned", Line: lineOf(t, richWorkflow, "# pinned")},
	}
	if !slices.Equal(workflow.Comments, want) {
		t.Fatalf("comments = %+v, want %+v", workflow.Comments, want)
	}
}

func TestNormaliseWorkflowCommentDetection(t *testing.T) {
	type comments = []workflowfacts.Comment
	const (
		head = "name: ci\non: push\njobs: {}\n"
		job  = "jobs:\n  a:\n    runs-on: x\n    steps:\n"
	)
	tests := []struct {
		name string
		src  string
		want comments
	}{
		{"indented comment", head + "    # indented\n", comments{{Text: "# indented", Line: 4}}},
		{"tab before the hash", "name: ci\non: push\njobs: {}\t# tabbed\n", comments{{Text: "# tabbed", Line: 3}}},
		{"hash inside a word is not a comment", head + "# real\nenv-ish: a#b\n", comments{{Text: "# real", Line: 4}}},
		{"hash inside a url fragment is not a comment", "name: http://x/#frag\non: push\njobs: {}\n", comments{}},
		{"only the first comment of a line", "name: ci # one # two\non: push\njobs: {}\n", comments{{Text: "# one # two", Line: 1}}},
		{"crlf line endings", "name: ci # one\r\non: push # two\r\njobs: {}\r\n", comments{{Text: "# one", Line: 1}, {Text: "# two", Line: 2}}},
		{"no comments", head, comments{}},
		{"quoted text that looks like a comment is reported", "name: 'a # b'\non: push\njobs: {}\n", comments{{Text: "# b'", Line: 1}}},
		{
			"block scalar line that looks like a comment is reported",
			"name: ci\non: push\n" + job + "      - run: |\n          # zizmor: ignore\n          echo\n",
			comments{{Text: "# zizmor: ignore", Line: 8}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workflow := normalise(t, tt.src)
			if workflow.Comments == nil || !slices.Equal(workflow.Comments, tt.want) {
				t.Fatalf("comments = %#v, want %#v", workflow.Comments, tt.want)
			}
		})
	}
}

func TestNormaliseWorkflowRejectsWhatIsNotYAML(t *testing.T) {
	for name, src := range map[string]string{
		"unclosed flow sequence": "name: ci\non: [push\n",
		"tab indentation":        "name: ci\non:\n\tpush:\n",
	} {
		t.Run(name, func(t *testing.T) {
			workflow, err := workflowfacts.NormaliseWorkflow(".github/workflows/bad.yml", []byte(src))
			if err == nil {
				t.Fatalf("no error, workflow %+v", workflow)
			}
			if workflow != nil {
				t.Fatalf("workflow returned with the error: %+v", workflow)
			}
			if !strings.Contains(err.Error(), ".github/workflows/bad.yml") {
				t.Fatalf("the error does not name the file: %v", err)
			}
		})
	}
}

func TestNormaliseWorkflowOfAnEmptyFileHasNoFacts(t *testing.T) {
	workflow := normalise(t, "")
	if len(workflow.Triggers) != 0 || len(workflow.Jobs) != 0 || workflow.Permissions != nil {
		t.Fatalf("an empty file has no facts: %+v", workflow)
	}
}

func TestNormaliseWorkflowKeepsAWorkflowActionlintOnlyDislikes(t *testing.T) {
	workflow := normalise(t, "name: ci\non: push\njobs:\n  build:\n    steps:\n      - run: task build\n")
	if len(workflow.Jobs) != 1 || workflow.Jobs[0].ID != "build" {
		t.Fatalf("a job without runs-on is still a job: %+v", workflow.Jobs)
	}
}

func TestWorkflowFiles(t *testing.T) {
	fsys := mapFS(map[string]string{
		".github/workflows/b.yml":     "x",
		".github/workflows/a.yaml":    "x",
		".github/workflows/c.txt":     "x",
		".github/workflows/d.yml.bak": "x",
		".github/workflows/e.YML":     "x",
		".github/workflows/sub/f.yml": "x",
		".github/workflows/dir.yml/g": "x",
		"other/h.yml":                 "x",
	})
	got, err := workflowfacts.WorkflowFiles(fsys)
	if err != nil {
		t.Fatalf("WorkflowFiles: %v", err)
	}
	if want := []string{".github/workflows/a.yaml", ".github/workflows/b.yml"}; !slices.Equal(got, want) {
		t.Fatalf("WorkflowFiles = %v, want %v", got, want)
	}
}

func TestWorkflowFilesWithoutTheDirectoryIsEmpty(t *testing.T) {
	got, err := workflowfacts.WorkflowFiles(mapFS(map[string]string{"README.md": "x"}))
	if err != nil {
		t.Fatalf("WorkflowFiles: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Fatalf("WorkflowFiles = %#v, want an empty list", got)
	}
}

func TestWorkflowFilesReportsAListingFailure(t *testing.T) {
	fsys := failingFS{MapFS: mapFS(map[string]string{".github/workflows/a.yml": "x"}), failDir: ".github/workflows"}
	if _, err := workflowfacts.WorkflowFiles(fsys); !errors.Is(err, errDisk) {
		t.Fatalf("error = %v, want the disk failure", err)
	}
}

func TestNormaliseListsWorkflowsAndFiles(t *testing.T) {
	ci := "name: ci\non: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: task a\n"
	fsys := mapFS(map[string]string{
		".github/workflows/ci.yml":     ci,
		".github/workflows/lint.yaml":  ci,
		".github/workflows/notes.txt":  "not yaml: [",
		".github/workflows/sub/in.yml": "not yaml: [",
		".github/zizmor.yml":           "rules: {}\n",
		"Taskfile.yml":                 "version: '3'\n",
		"sub/Taskfile.yml":             "version: '3'\n",
	})
	repo, err := workflowfacts.Normalise(fsys)
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	files := make([]string, 0, len(repo.Workflows))
	for _, w := range repo.Workflows {
		files = append(files, w.File)
	}
	if want := []string{".github/workflows/ci.yml", ".github/workflows/lint.yaml"}; !slices.Equal(files, want) {
		t.Fatalf("workflows = %v, want %v: subdirectories and other extensions are not workflows", files, want)
	}
	for _, want := range []string{"Taskfile.yml", ".github", ".github/zizmor.yml", ".github/workflows", "sub"} {
		if !slices.Contains(repo.Files, want) {
			t.Fatalf("Files %v lacks %q", repo.Files, want)
		}
	}
	for _, unwanted := range []string{"sub/Taskfile.yml", ".github/workflows/ci.yml", ".github/workflows/sub"} {
		if slices.Contains(repo.Files, unwanted) {
			t.Fatalf("Files %v lists %q, which is deeper than the root and .github", repo.Files, unwanted)
		}
	}
	if repo.Name != "" || repo.DefaultBranch != "" || repo.Lint == nil || len(repo.Lint) != 0 {
		t.Fatalf("Name and DefaultBranch are left to the caller, Lint is empty: %+v", repo)
	}
}

func TestNormaliseWithoutWorkflowsDirectory(t *testing.T) {
	repo, err := workflowfacts.Normalise(mapFS(map[string]string{"Taskfile.yml": "version: '3'\n"}))
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if repo.Workflows == nil || len(repo.Workflows) != 0 {
		t.Fatalf("Workflows = %#v, want an empty list", repo.Workflows)
	}
	if !slices.Equal(repo.Files, []string{"Taskfile.yml"}) {
		t.Fatalf("Files = %v", repo.Files)
	}
}

func TestNormaliseEmptyRepository(t *testing.T) {
	repo, err := workflowfacts.Normalise(fstest.MapFS{})
	if err != nil {
		t.Fatalf("Normalise: %v", err)
	}
	if repo.Files == nil || len(repo.Files) != 0 || repo.Workflows == nil || len(repo.Workflows) != 0 {
		t.Fatalf("an empty repository has empty, non-nil lists: %#v", repo)
	}
}

func TestNormaliseFailsOnInvalidYAMLNamingTheFile(t *testing.T) {
	fsys := mapFS(map[string]string{
		".github/workflows/ok.yml":  "name: ci\non: push\njobs: {}\n",
		".github/workflows/bad.yml": "name: ci\non: [push\n",
	})
	repo, err := workflowfacts.Normalise(fsys)
	if err == nil {
		t.Fatalf("no error: %+v", repo)
	}
	if repo != nil {
		t.Fatalf("repository returned with the error: %+v", repo)
	}
	if !strings.Contains(err.Error(), ".github/workflows/bad.yml") {
		t.Fatalf("the error does not name the file: %v", err)
	}
}

func TestNormaliseReportsReadFailures(t *testing.T) {
	files := map[string]string{".github/workflows/a.yml": "name: ci\non: push\njobs: {}\n"}
	t.Run("unreadable workflow", func(t *testing.T) {
		fsys := failingFS{MapFS: mapFS(files), failRead: ".github/workflows/a.yml"}
		if _, err := workflowfacts.Normalise(fsys); !errors.Is(err, errDisk) {
			t.Fatalf("error = %v, want the disk failure", err)
		}
	})
	t.Run("unlistable workflows directory", func(t *testing.T) {
		fsys := failingFS{MapFS: mapFS(files), failDir: ".github/workflows"}
		if _, err := workflowfacts.Normalise(fsys); !errors.Is(err, errDisk) {
			t.Fatalf("error = %v, want the disk failure", err)
		}
	})
	t.Run("unlistable root", func(t *testing.T) {
		fsys := failingFS{MapFS: mapFS(files), failDir: "."}
		if _, err := workflowfacts.Normalise(fsys); !errors.Is(err, errDisk) {
			t.Fatalf("error = %v, want the disk failure", err)
		}
	})
	t.Run("unlistable .github", func(t *testing.T) {
		fsys := failingFS{MapFS: mapFS(files), failDir: ".github"}
		if _, err := workflowfacts.Normalise(fsys); !errors.Is(err, errDisk) {
			t.Fatalf("error = %v, want the disk failure", err)
		}
	})
}
