package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/github"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const (
	BaselinePath = workflowfacts.WorkflowsDir + "/baseline.yml"

	ruleBaseline = "baseline"
	ruleParse    = "workflow-syntax"

	verdictFails    = "fails"
	verdictReported = "reported"

	scratchDirMode  = 0o700
	scratchFileMode = 0o600
)

type WorkflowChecker struct {
	engine *fleetpolicy.Engine
}

func NewWorkflowChecker(ctx context.Context) (*WorkflowChecker, error) {
	engine, err := fleetpolicy.NewEngine(ctx)
	if err != nil {
		return nil, err
	}
	return &WorkflowChecker{engine: engine}, nil
}

// Check applies the fleet CI policy and the baseline rule to the snapshot of a repository at the
// entry's stage, which decides for each violation whether it fails the check or is only reported.
func (w *WorkflowChecker) Check(ctx context.Context, repo *Repository, snapshot *WorkflowSnapshot, entry *cipolicy.Entry) (
	[]Violation, error,
) {
	facts, violations := normalise(repo, snapshot)
	lint, err := lint(snapshot, entry.Setting.Runner)
	if err != nil {
		return nil, fmt.Errorf("linting the workflows of %s/%s: %w", repo.Owner, repo.Name, err)
	}
	facts.Lint = lint
	evaluated, err := w.engine.Evaluate(ctx, facts, entry.Setting.Profile)
	if err != nil {
		return nil, fmt.Errorf("evaluating the workflows of %s/%s: %w", repo.Owner, repo.Name, err)
	}
	violations = append(violations, evaluated...)
	if v := baselineViolation(snapshot, entry.Baseline); v != nil {
		violations = append(violations, *v)
	}
	fullName := repo.Owner + "/" + repo.Name
	result := make([]Violation, 0, len(violations))
	for i := range violations {
		result = append(result, toViolation(fullName, entry.Setting.Stage, &violations[i]))
	}
	return result, nil
}

// normalise builds the facts the policy reads; a workflow that is not YAML at all is a violation of its
// own, since nothing else can be read of it.
func normalise(repo *Repository, snapshot *WorkflowSnapshot) (*workflowfacts.Repository, []fleetpolicy.Violation) {
	files := slices.Clone(snapshot.Files)
	slices.Sort(files)
	facts := &workflowfacts.Repository{
		Name:          repo.Owner + "/" + repo.Name,
		DefaultBranch: repo.DefaultBranch,
		Files:         files,
		Workflows:     make([]workflowfacts.Workflow, 0, len(snapshot.Workflows)),
		Lint:          []workflowfacts.Finding{},
	}
	var violations []fleetpolicy.Violation
	for _, file := range snapshot.Workflows {
		workflow, err := workflowfacts.NormaliseWorkflow(file.Path, file.Content)
		if err != nil {
			violations = append(violations, fleetpolicy.Violation{
				Rule: ruleParse, File: file.Path, Message: err.Error(), Group: fleetpolicy.GroupUniversal,
			})
			continue
		}
		facts.Workflows = append(facts.Workflows, *workflow)
	}
	return facts, violations
}

// lint writes the workflows to a scratch directory, because actionlint reads files from disk.
func lint(snapshot *WorkflowSnapshot, runner string) (findings []workflowfacts.Finding, err error) {
	dir, err := os.MkdirTemp("", "repo-conformance-*")
	if err != nil {
		return nil, fmt.Errorf("creating a scratch directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			err = errors.Join(err, fmt.Errorf("removing the scratch directory: %w", removeErr))
		}
	}()
	if err := writeWorkflows(dir, snapshot.Workflows); err != nil {
		return nil, err
	}
	return workflowfacts.Lint(dir, runner)
}

// writeWorkflows writes through an os.Root, so no file name GitHub reports can leave the directory.
func writeWorkflows(dir string, workflows []github.File) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("opening the scratch directory: %w", err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("closing the scratch directory: %w", closeErr))
		}
	}()
	if err := root.MkdirAll(filepath.FromSlash(workflowfacts.WorkflowsDir), scratchDirMode); err != nil {
		return fmt.Errorf("creating %s in the scratch directory: %w", workflowfacts.WorkflowsDir, err)
	}
	for _, file := range workflows {
		if err := root.WriteFile(filepath.FromSlash(file.Path), file.Content, scratchFileMode); err != nil {
			return fmt.Errorf("writing %s to the scratch directory: %w", file.Path, err)
		}
	}
	return nil
}

func baselineViolation(snapshot *WorkflowSnapshot, baseline *fleet.Workflow) *fleetpolicy.Violation {
	v := &fleetpolicy.Violation{Rule: ruleBaseline, File: BaselinePath, Group: fleetpolicy.GroupUniversal}
	for _, file := range snapshot.Workflows {
		if file.Path != BaselinePath {
			continue
		}
		if bytes.Equal(file.Content, baseline.Content) {
			return nil
		}
		v.Message = "differs from the rendering of fleet/baseline.yml.tmpl for the repository's stage, profile and runner, " +
			"sha256 " + baseline.SHA256 + ": workflow-sync replaces it"
		return v
	}
	v.Message = "missing: workflow-sync adds the rendering of fleet/baseline.yml.tmpl for the repository's stage, " +
		"profile and runner, sha256 " + baseline.SHA256
	return v
}

func toViolation(fullName string, stage fleetpolicy.Stage, v *fleetpolicy.Violation) Violation {
	verdict := verdictReported
	if stage.Fails(v.Group) {
		verdict = verdictFails
	}
	return Violation{
		Repository: fullName,
		Rule:       RuleWorkflowPolicy,
		Detail: fmt.Sprintf("%s at stage %s: %s rule %s: %s: %s",
			verdict, stage, v.Group, v.Rule, location(v), v.Message),
		Reported: !stage.Fails(v.Group),
	}
}

func location(v *fleetpolicy.Violation) string {
	switch {
	case v.File == "":
		return "repository"
	case v.Line > 0:
		return v.File + ":" + strconv.Itoa(v.Line)
	default:
		return v.File
	}
}
