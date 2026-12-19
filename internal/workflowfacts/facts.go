// Package workflowfacts turns a repository's GitHub Actions workflows and local actions into the facts the
// fleet CI policy evaluates. Workflow semantics come from actionlint's parser; the YAML node tree is read
// for the anchors and aliases actionlint resolves away and for composite action steps, and the raw lines
// only for comments.
package workflowfacts

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rhysd/actionlint"
	"go.yaml.in/yaml/v4"
)

const (
	dotGitHub    = ".github"
	WorkflowsDir = dotGitHub + "/workflows"
)

const (
	AnchorDefinition = "anchor"
	AnchorAlias      = "alias"
)

var errUnparsable = errors.New("not parsable as YAML")

// A YAML comment starts with # at the start of a line or after whitespace. Text in a quoted or block
// scalar may look the same; it is reported too, which errs on the side of the rule.
var commentPattern = regexp.MustCompile(`(?:^|\s)(#.*)$`)

// Repository is the input document of the policy. Name is owner/name; Files lists the entries of the
// repository root and of .github, as paths relative to the root. YAMLFiles holds every other .yml and
// .yaml file under .github, at any depth, and Actions the local actions among them.
type Repository struct {
	Name          string     `json:"name"`
	DefaultBranch string     `json:"default_branch"`
	Files         []string   `json:"files"`
	Workflows     []Workflow `json:"workflows"`
	Actions       []Action   `json:"actions"`
	YAMLFiles     []YAMLFile `json:"yaml_files"`
	Lint          []Finding  `json:"lint"`
}

type Workflow struct {
	File         string       `json:"file"`
	DefaultShell *Value       `json:"default_shell,omitempty"`
	Permissions  *Permissions `json:"permissions,omitempty"`
	Env          *Env         `json:"env,omitempty"`
	Triggers     []Trigger    `json:"triggers"`
	Jobs         []Job        `json:"jobs"`
	Anchors      []Anchor     `json:"anchors"`
	Comments     []Comment    `json:"comments"`
}

// Action is a local action defined by an action.yml or action.yaml; Steps are set only for a composite one.
type Action struct {
	File  string `json:"file"`
	Steps []Step `json:"steps"`
}

type YAMLFile struct {
	File     string    `json:"file"`
	Comments []Comment `json:"comments"`
}

// Env is an env: block: the variables it names or, when the whole block is one expression, that expression.
type Env struct {
	Expression *Value  `json:"expression,omitempty"`
	Vars       []Value `json:"vars"`
}

type Value struct {
	Value string `json:"value"`
	Line  int    `json:"line"`
}

type Permissions struct {
	All    string            `json:"all,omitempty"`
	Scopes []PermissionScope `json:"scopes"`
	Line   int               `json:"line"`
}

type PermissionScope struct {
	Name   string `json:"name"`
	Access string `json:"access"`
	Line   int    `json:"line"`
}

// Trigger is one event under on:. A filter is nil when the workflow does not declare it; Types holds the
// activity types listed under types:, at the line of the first.
type Trigger struct {
	Types          *Filter `json:"types,omitempty"`
	Branches       *Filter `json:"branches,omitempty"`
	BranchesIgnore *Filter `json:"branches_ignore,omitempty"`
	Tags           *Filter `json:"tags,omitempty"`
	TagsIgnore     *Filter `json:"tags_ignore,omitempty"`
	Paths          *Filter `json:"paths,omitempty"`
	PathsIgnore    *Filter `json:"paths_ignore,omitempty"`
	Event          string  `json:"event"`
	Line           int     `json:"line"`
}

type Filter struct {
	Patterns []string `json:"patterns"`
	Line     int      `json:"line"`
}

// Job is one job of a workflow. Uses is set for a job that calls a reusable workflow; ContainerEnv is the
// env: of its container, which the run steps executed in that container inherit.
type Job struct {
	ID              string       `json:"id"`
	Name            string       `json:"name,omitempty"`
	Uses            string       `json:"uses,omitempty"`
	If              *Value       `json:"if,omitempty"`
	DefaultShell    *Value       `json:"default_shell,omitempty"`
	ContinueOnError *Value       `json:"continue_on_error,omitempty"`
	Permissions     *Permissions `json:"permissions,omitempty"`
	Env             *Env         `json:"env,omitempty"`
	ContainerEnv    *Env         `json:"container_env,omitempty"`
	Needs           []string     `json:"needs,omitempty"`
	Steps           []Step       `json:"steps"`
	Line            int          `json:"line"`
}

type Step struct {
	Run             *Value `json:"run,omitempty"`
	Shell           *Value `json:"shell,omitempty"`
	ContinueOnError *Value `json:"continue_on_error,omitempty"`
	Env             *Env   `json:"env,omitempty"`
	Uses            string `json:"uses,omitempty"`
	Line            int    `json:"line"`
}

type Anchor struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	Line int    `json:"line"`
}

type Comment struct {
	Text string `json:"text"`
	Line int    `json:"line"`
}

// Finding is one actionlint error. File is relative to the repository root.
type Finding struct {
	File    string `json:"file"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
}

// Unparsable is a workflow or action file that is not YAML, of which nothing else is read. Err names the file.
type Unparsable struct {
	Err  error
	File string
}

// Normalise reads the workflows directly under .github/workflows, every other YAML file under .github and
// the entries of the root and of .github. Name, DefaultBranch and Lint are left for the caller, which
// knows the repository and the runner. A workflow or action file that is not YAML is left out of the
// facts and returned as Unparsable; only a file or directory that cannot be read fails it.
func Normalise(fsys fs.FS) (*Repository, []Unparsable, error) {
	files, err := repositoryFiles(fsys)
	if err != nil {
		return nil, nil, err
	}
	paths, err := WorkflowFiles(fsys)
	if err != nil {
		return nil, nil, err
	}
	repo := &Repository{
		Files:     files,
		Workflows: make([]Workflow, 0, len(paths)),
		Actions:   []Action{},
		YAMLFiles: []YAMLFile{},
		Lint:      []Finding{},
	}
	unparsable := []Unparsable{}
	for _, p := range paths {
		content, readErr := fs.ReadFile(fsys, p)
		if readErr != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", p, readErr)
		}
		workflow, parseErr := NormaliseWorkflow(p, content)
		if parseErr != nil {
			unparsable = append(unparsable, Unparsable{File: p, Err: parseErr})
			continue
		}
		repo.Workflows = append(repo.Workflows, *workflow)
	}
	unparsable, err = addOtherYAMLFiles(fsys, repo, unparsable)
	if err != nil {
		return nil, nil, err
	}
	return repo, unparsable, nil
}

// AddYAMLFile adds a .yml or .yaml file under .github that is not a workflow GitHub runs: its comments and,
// for an action.yml or action.yaml, the action it defines. It fails only when an action file is not YAML.
func (r *Repository) AddYAMLFile(file string, content []byte) error {
	r.YAMLFiles = append(r.YAMLFiles, YAMLFile{File: file, Comments: comments(content)})
	if base := path.Base(file); base != "action.yml" && base != "action.yaml" {
		return nil
	}
	action, err := normaliseAction(file, content)
	if err != nil {
		return err
	}
	r.Actions = append(r.Actions, *action)
	return nil
}

// WorkflowFiles lists the .yml and .yaml files directly under .github/workflows, the ones GitHub runs.
func WorkflowFiles(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, WorkflowsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return []string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", WorkflowsDir, err)
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !isYAML(name) {
			continue
		}
		paths = append(paths, path.Join(WorkflowsDir, name))
	}
	return paths, nil
}

// NormaliseWorkflow turns one workflow file into facts. It fails only when the file is not YAML at all;
// actionlint's other parse errors are lint findings, which Lint reports.
func NormaliseWorkflow(file string, content []byte) (*Workflow, error) {
	parsed, parseErrs := actionlint.Parse(content)
	if parsed == nil {
		reasons := make([]string, 0, len(parseErrs))
		for _, e := range parseErrs {
			reasons = append(reasons, fmt.Sprintf("line %d: %s", e.Line, e.Message))
		}
		return nil, fmt.Errorf("parsing %s: %w: %s", file, errUnparsable, strings.Join(reasons, "; "))
	}
	var root yaml.Node
	if err := yaml.Unmarshal(content, &root); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", file, err)
	}
	return &Workflow{
		File:         file,
		DefaultShell: defaultShell(parsed.Defaults),
		Permissions:  permissions(parsed.Permissions),
		Env:          env(parsed.Env),
		Triggers:     triggers(parsed.On),
		Jobs:         jobs(parsed.Jobs),
		Anchors:      anchors(&root, []Anchor{}),
		Comments:     comments(content),
	}, nil
}

func repositoryFiles(fsys fs.FS) ([]string, error) {
	files := []string{}
	for _, dir := range []string{".", dotGitHub} {
		entries, err := fs.ReadDir(fsys, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", dir, err)
		}
		for _, entry := range entries {
			files = append(files, path.Join(dir, entry.Name()))
		}
	}
	return files, nil
}

// addOtherYAMLFiles adds the .yml and .yaml files under .github, at any depth, other than the workflows,
// and appends the action files that are not YAML to unparsable.
func addOtherYAMLFiles(fsys fs.FS, repo *Repository, unparsable []Unparsable) ([]Unparsable, error) {
	err := fs.WalkDir(fsys, dotGitHub, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			if p == dotGitHub && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return fmt.Errorf("listing %s: %w", p, err)
		}
		if entry.IsDir() || !isYAML(p) || path.Dir(p) == WorkflowsDir {
			return nil
		}
		content, readErr := fs.ReadFile(fsys, p)
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", p, readErr)
		}
		if parseErr := repo.AddYAMLFile(p, content); parseErr != nil {
			unparsable = append(unparsable, Unparsable{File: p, Err: parseErr})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return unparsable, nil
}

func isYAML(name string) bool {
	return strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")
}

func value(s *actionlint.String) *Value {
	if s == nil {
		return nil
	}
	return &Value{Value: s.Value, Line: line(s.Pos)}
}

func boolValue(b *actionlint.Bool) *Value {
	if b == nil {
		return nil
	}
	if b.Expression != nil {
		return &Value{Value: b.Expression.Value, Line: line(b.Pos)}
	}
	return &Value{Value: strconv.FormatBool(b.Value), Line: line(b.Pos)}
}

func line(pos *actionlint.Pos) int {
	if pos == nil {
		return 0
	}
	return pos.Line
}

func defaultShell(defaults *actionlint.Defaults) *Value {
	if defaults == nil || defaults.Run == nil {
		return nil
	}
	return value(defaults.Run.Shell)
}

func permissions(p *actionlint.Permissions) *Permissions {
	if p == nil {
		return nil
	}
	result := &Permissions{Scopes: make([]PermissionScope, 0, len(p.Scopes)), Line: line(p.Pos)}
	if p.All != nil {
		result.All = p.All.Value
	}
	for _, scope := range p.Scopes {
		if scope.Name == nil || scope.Value == nil {
			continue
		}
		result.Scopes = append(result.Scopes, PermissionScope{
			Name:   scope.Name.Value,
			Access: scope.Value.Value,
			Line:   line(scope.Name.Pos),
		})
	}
	slices.SortFunc(result.Scopes, func(a, b PermissionScope) int { return strings.Compare(a.Name, b.Name) })
	return result
}

func triggers(events []actionlint.Event) []Trigger {
	result := make([]Trigger, 0, len(events))
	for _, event := range events {
		trigger := Trigger{Event: event.EventName()}
		switch e := event.(type) {
		case *actionlint.WebhookEvent:
			trigger.Line = line(e.Pos)
			trigger.Types = types(e.Types)
			trigger.Branches = filter(e.Branches)
			trigger.BranchesIgnore = filter(e.BranchesIgnore)
			trigger.Tags = filter(e.Tags)
			trigger.TagsIgnore = filter(e.TagsIgnore)
			trigger.Paths = filter(e.Paths)
			trigger.PathsIgnore = filter(e.PathsIgnore)
		case *actionlint.ScheduledEvent:
			trigger.Line = line(e.Pos)
		case *actionlint.WorkflowDispatchEvent:
			trigger.Line = line(e.Pos)
		case *actionlint.RepositoryDispatchEvent:
			trigger.Line = line(e.Pos)
		case *actionlint.WorkflowCallEvent:
			trigger.Line = line(e.Pos)
		case *actionlint.ImageVersionEvent:
			trigger.Line = line(e.Pos)
		default:
		}
		result = append(result, trigger)
	}
	return result
}

func filter(f *actionlint.WebhookEventFilter) *Filter {
	if f == nil {
		return nil
	}
	result := &Filter{Patterns: make([]string, 0, len(f.Values))}
	if f.Name != nil {
		result.Line = line(f.Name.Pos)
	}
	for _, v := range f.Values {
		result.Patterns = append(result.Patterns, v.Value)
	}
	return result
}

func types(values []*actionlint.String) *Filter {
	if len(values) == 0 {
		return nil
	}
	result := &Filter{Patterns: make([]string, 0, len(values)), Line: line(values[0].Pos)}
	for _, v := range values {
		result.Patterns = append(result.Patterns, v.Value)
	}
	return result
}

func env(e *actionlint.Env) *Env {
	if e == nil {
		return nil
	}
	result := &Env{Expression: value(e.Expression), Vars: make([]Value, 0, len(e.Vars))}
	for _, v := range e.Vars {
		if v == nil || v.Name == nil {
			continue
		}
		result.Vars = append(result.Vars, Value{Value: v.Name.Value, Line: line(v.Name.Pos)})
	}
	slices.SortFunc(result.Vars, func(a, b Value) int { return strings.Compare(a.Value, b.Value) })
	return result
}

func jobs(parsed map[string]*actionlint.Job) []Job {
	result := make([]Job, 0, len(parsed))
	for _, j := range parsed {
		if j == nil || j.ID == nil {
			continue
		}
		job := Job{
			ID:              j.ID.Value,
			If:              value(j.If),
			DefaultShell:    defaultShell(j.Defaults),
			ContinueOnError: boolValue(j.ContinueOnError),
			Permissions:     permissions(j.Permissions),
			Env:             env(j.Env),
			Steps:           steps(j.Steps),
			Line:            line(j.Pos),
		}
		if j.Name != nil {
			job.Name = j.Name.Value
		}
		if j.WorkflowCall != nil && j.WorkflowCall.Uses != nil {
			job.Uses = j.WorkflowCall.Uses.Value
		}
		if j.Container != nil {
			job.ContainerEnv = env(j.Container.Env)
		}
		for _, need := range j.Needs {
			if need != nil {
				job.Needs = append(job.Needs, need.Value)
			}
		}
		result = append(result, job)
	}
	slices.SortFunc(result, func(a, b Job) int { return strings.Compare(a.ID, b.ID) })
	return result
}

func steps(parsed []*actionlint.Step) []Step {
	result := make([]Step, 0, len(parsed))
	for _, s := range parsed {
		if s == nil {
			continue
		}
		step := Step{ContinueOnError: boolValue(s.ContinueOnError), Env: env(s.Env), Line: line(s.Pos)}
		switch exec := s.Exec.(type) {
		case *actionlint.ExecRun:
			step.Run = value(exec.Run)
			if step.Run != nil && step.Run.Line == 0 {
				step.Run.Line = line(exec.RunPos)
			}
			step.Shell = value(exec.Shell)
		case *actionlint.ExecAction:
			if exec.Uses != nil {
				step.Uses = exec.Uses.Value
			}
		default:
		}
		result = append(result, step)
	}
	return result
}

func anchors(n *yaml.Node, found []Anchor) []Anchor {
	if n.Anchor != "" {
		found = append(found, Anchor{Kind: AnchorDefinition, Name: n.Anchor, Line: n.Line})
	}
	if n.Kind == yaml.AliasNode {
		name := n.Value
		if n.Alias != nil {
			name = n.Alias.Anchor
		}
		return append(found, Anchor{Kind: AnchorAlias, Name: name, Line: n.Line})
	}
	for _, child := range n.Content {
		found = anchors(child, found)
	}
	return found
}

func comments(content []byte) []Comment {
	found := []Comment{}
	for i, text := range bytes.Split(content, []byte("\n")) {
		match := commentPattern.FindSubmatch(bytes.TrimRight(text, "\r"))
		if match == nil {
			continue
		}
		found = append(found, Comment{Text: string(match[1]), Line: i + 1})
	}
	return found
}
