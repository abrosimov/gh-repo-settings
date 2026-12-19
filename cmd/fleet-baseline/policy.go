package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

var (
	errRepositoryUnset    = errors.New("GITHUB_REPOSITORY is not set to owner/name: run inside GitHub Actions, which sets it")
	errDefaultBranchUnset = errors.New("the event payload names no default branch of the repository")
)

const summaryFileMode = 0o600

var summaryEscaper = strings.NewReplacer("|", `\|`, "\r", " ", "\n", " ")

type policyOptions struct {
	stage   fleetpolicy.Stage
	profile string
	runner  string
	dir     string
}

func runPolicy(ctx context.Context, args []string, env *environment) int {
	flags := newFlags("policy", "--stage STAGE --profile PROFILE --runner LABEL [--dir ROOT]", env)
	stage := flags.String("stage", "", "how far the policy reaches: off, synced, gated or strict")
	profile := flags.String("profile", "", "toolchain profile whose rules apply: "+strings.Join(fleetpolicy.Profiles(), ", "))
	runner := flags.String("runner", "", "runner label of the repository, known to actionlint")
	dir := flags.String("dir", defaultDir, "root of the checked-out repository")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	parsed, err := fleetpolicy.ParseStage(*stage)
	if err != nil {
		return fail(env.stderr, err)
	}
	if parsed == fleetpolicy.StageOff {
		return report(env.stderr, exitAccepted, "policy: stage off, no rule is checked\n")
	}
	if err = fleetpolicy.CheckProfile(*profile); err != nil {
		return fail(env.stderr, err)
	}
	if strings.TrimSpace(*runner) == "" {
		return fail(env.stderr, workflowfacts.ErrRunnerUnset)
	}
	opts := policyOptions{stage: parsed, profile: *profile, runner: *runner, dir: *dir}
	violations, err := evaluatePolicy(ctx, env, &opts)
	if err != nil {
		return fail(env.stderr, err)
	}
	failing, err := reportViolations(env, &opts, violations)
	if err != nil {
		return fail(env.stderr, err)
	}
	code := exitAccepted
	if failing > 0 {
		code = exitViolations
	}
	return report(env.stderr, code, fmt.Sprintf("policy: stage %s, profile %s: %d violation(s), %d failing\n",
		opts.stage, opts.profile, len(violations), failing))
}

func evaluatePolicy(ctx context.Context, env *environment, opts *policyOptions) ([]fleetpolicy.Violation, error) {
	name := env.getenv("GITHUB_REPOSITORY")
	if owner, repo, ok := strings.Cut(name, "/"); !ok || owner == "" || repo == "" {
		return nil, errRepositoryUnset
	}
	payload, err := readEvent(env)
	if err != nil {
		return nil, err
	}
	if payload.Repository.DefaultBranch == "" {
		return nil, errDefaultBranchUnset
	}
	facts, unparsable, err := workflowfacts.Normalise(os.DirFS(opts.dir))
	if err != nil {
		return nil, err
	}
	facts.Name = name
	facts.DefaultBranch = payload.Repository.DefaultBranch
	if facts.Lint, err = workflowfacts.Lint(opts.dir, opts.runner); err != nil {
		return nil, err
	}
	engine, err := fleetpolicy.NewEngine(ctx)
	if err != nil {
		return nil, err
	}
	evaluated, err := engine.Evaluate(ctx, facts, opts.profile)
	if err != nil {
		return nil, err
	}
	return append(fleetpolicy.SyntaxViolations(unparsable), evaluated...), nil
}

// reportViolations annotates every violation, an error where the stage fails it and a warning where it
// only reports it, and appends the table to the step summary when GitHub provides one.
func reportViolations(env *environment, opts *policyOptions, violations []fleetpolicy.Violation) (int, error) {
	failing := 0
	summary := []string{fmt.Sprintf("### Workflow policy: stage %s, profile %s", opts.stage, opts.profile), ""}
	if len(violations) == 0 {
		summary = append(summary, "No violations.")
	} else {
		summary = append(summary, "| Result | Group | Rule | Location | Message |", "|---|---|---|---|---|")
	}
	for i := range violations {
		v := &violations[i]
		level, result := levelWarning, "reported"
		if opts.stage.Fails(v.Group) {
			level, result = levelError, "fails"
			failing++
		}
		a := annotation{level: level, file: v.File, line: v.Line, title: v.Rule, message: v.Message}
		if err := a.write(env.stdout); err != nil {
			return 0, err
		}
		summary = append(summary, fmt.Sprintf("| %s | %s | %s | %s | %s |", result, v.Group, v.Rule,
			summaryEscaper.Replace(location(v)), summaryEscaper.Replace(v.Message)))
	}
	if path := env.getenv("GITHUB_STEP_SUMMARY"); path != "" {
		if err := appendSummary(path, strings.Join(summary, "\n")+"\n"); err != nil {
			return 0, err
		}
	}
	return failing, nil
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

func appendSummary(path, text string) (err error) {
	file, err := os.OpenFile(filepath.Clean(path), os.O_APPEND|os.O_CREATE|os.O_WRONLY, summaryFileMode)
	if err != nil {
		return fmt.Errorf("opening the step summary: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("closing the step summary: %w", closeErr)
		}
	}()
	if _, err := file.WriteString(text); err != nil {
		return fmt.Errorf("writing the step summary: %w", err)
	}
	return nil
}
