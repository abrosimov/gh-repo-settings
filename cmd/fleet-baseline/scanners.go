package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	eventPullRequest = "pull_request"
	eventPush        = "push"

	zeroSHA = "0000000000000000000000000000000000000000"

	gitleaksLeaks       = 1
	zizmorFindingsFirst = 11
	zizmorFindingsLast  = 14
)

var (
	errEventNameUnset = errors.New("GITHUB_EVENT_NAME is not set: run inside GitHub Actions, which sets it")
	errBaseRefUnset   = errors.New("GITHUB_BASE_REF is not set for a pull_request event")
	errInvalidSHA     = errors.New("not a commit SHA")
	errInvalidRef     = errors.New("not a branch name gitleaks can take")
)

var shaPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

type commitRange struct {
	logOpts string
	warning string
}

func runZizmor(ctx context.Context, args []string, env *environment) int {
	flags := newFlags("zizmor", "[--dir ROOT]", env)
	dir := flags.String("dir", defaultDir, "root of the checked-out repository")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	zizmorArgs := []string{"--persona=auditor", "--format=github"}
	if env.getenv("GH_TOKEN") == "" {
		zizmorArgs = append(zizmorArgs, "--offline")
	}
	code, err := runTool(ctx, env, *dir, "zizmor", append(zizmorArgs, ".")...)
	if err != nil {
		return fail(env.stderr, err)
	}
	switch {
	case code == exitAccepted:
		return exitAccepted
	case code >= zizmorFindingsFirst && code <= zizmorFindingsLast:
		return report(env.stderr, exitViolations, fmt.Sprintf("zizmor: findings reported (exit %d)\n", code))
	default:
		return report(env.stderr, exitError, fmt.Sprintf("zizmor: failed (exit %d)\n", code))
	}
}

func runGitleaks(ctx context.Context, args []string, env *environment) int {
	flags := newFlags("gitleaks", "[--dir ROOT]", env)
	dir := flags.String("dir", defaultDir, "root of the checked-out repository")
	if code, ok := parseFlags(flags, args); !ok {
		return code
	}
	scan, err := changeRange(env)
	if err != nil {
		return fail(env.stderr, err)
	}
	if scan.warning != "" {
		a := annotation{level: levelWarning, message: scan.warning}
		if err = a.write(env.stdout); err != nil {
			return fail(env.stderr, err)
		}
	}
	if _, err = fmt.Fprintf(env.stdout, "Scanning: git log %s\n", scan.logOpts); err != nil {
		return fail(env.stderr, err)
	}
	code, err := runTool(ctx, env, *dir, "gitleaks", "git", "--no-banner", "--redact", "--verbose", "--log-opts="+scan.logOpts, ".")
	if err != nil {
		return fail(env.stderr, err)
	}
	switch code {
	case exitAccepted:
		return exitAccepted
	case gitleaksLeaks:
		return report(env.stderr, exitViolations, "gitleaks: leaks found\n")
	default:
		return report(env.stderr, exitError, fmt.Sprintf("gitleaks: failed (exit %d)\n", code))
	}
}

// changeRange selects the commits the change adds, as git log options: on a pull request the commits
// its head has over the base branch, on a push those after the previous head, otherwise the head alone.
func changeRange(env *environment) (*commitRange, error) {
	eventName := env.getenv("GITHUB_EVENT_NAME")
	if eventName == "" {
		return nil, errEventNameUnset
	}
	payload, err := readEvent(env)
	if err != nil {
		return nil, err
	}
	head := env.getenv("GITHUB_SHA")
	if payload.PullRequest != nil && payload.PullRequest.Head.SHA != "" {
		head = payload.PullRequest.Head.SHA
	}
	if !shaPattern.MatchString(head) {
		return nil, fmt.Errorf("head commit %q: %w", head, errInvalidSHA)
	}
	switch eventName {
	case eventPullRequest:
		base := env.getenv("GITHUB_BASE_REF")
		if base == "" {
			return nil, errBaseRefUnset
		}
		if strings.HasPrefix(base, "-") || strings.ContainsFunc(base, isSpaceOrControl) {
			return nil, fmt.Errorf("base branch %q: %w", base, errInvalidRef)
		}
		return &commitRange{logOpts: "origin/" + base + ".." + head}, nil
	case eventPush:
		before := payload.Before
		if before == "" || before == zeroSHA {
			return &commitRange{
				logOpts: "-1 " + head,
				warning: "No previous commit for this push; scanning " + head + " alone.",
			}, nil
		}
		if !shaPattern.MatchString(before) {
			return nil, fmt.Errorf("previous commit %q: %w", before, errInvalidSHA)
		}
		return &commitRange{logOpts: before + ".." + head}, nil
	default:
		return &commitRange{logOpts: "-1 " + head}, nil
	}
}

func isSpaceOrControl(r rune) bool {
	return r <= ' ' || r == 0x7f
}

// runTool runs a scanner from PATH in the repository and returns its exit code. GitHub mounts the
// workspace owned by another user, so git is told the directory is safe through command-scope
// configuration, which leaves the repository and the global configuration untouched.
func runTool(ctx context.Context, env *environment, dir, name string, args ...string) (int, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return 0, fmt.Errorf("resolving %s: %w", dir, err)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = root
	cmd.Env = safeDirectoryEnv(env.environ(), root)
	cmd.Stdout = env.stdout
	cmd.Stderr = env.stderr
	err = cmd.Run()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		return exitErr.ExitCode(), nil
	}
	if err != nil {
		return 0, fmt.Errorf("running %s: %w", name, err)
	}
	return exitAccepted, nil
}

// safeDirectoryEnv appends safe.directory to the GIT_CONFIG_COUNT entries the environment already has.
func safeDirectoryEnv(environ []string, root string) []string {
	count := 0
	for _, entry := range environ {
		if value, ok := strings.CutPrefix(entry, "GIT_CONFIG_COUNT="); ok {
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				count = n
			}
		}
	}
	index := strconv.Itoa(count)
	return append(slices.Clip(environ),
		"GIT_CONFIG_KEY_"+index+"=safe.directory",
		"GIT_CONFIG_VALUE_"+index+"="+root,
		"GIT_CONFIG_COUNT="+strconv.Itoa(count+1),
	)
}
