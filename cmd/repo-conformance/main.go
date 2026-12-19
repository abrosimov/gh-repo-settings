package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	exitConforms   = 0
	exitViolations = 1
	exitError      = 2

	programName  = "repo-conformance"
	defaultOwner = "abrosimov"

	// Longer than GitHub's own processing limit, so a slow request fails with GitHub's error rather than ours.
	requestTimeout = 20 * time.Second
)

var errTokenUnset = errors.New("GITHUB_TOKEN is not set: export a token that can read the owner's repositories")

type environment struct {
	stdout     io.Writer
	stderr     io.Writer
	getenv     func(string) string
	httpClient *http.Client
	backoff    github.Backoff
	endpoint   string
}

func main() {
	env := &environment{
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		getenv:     os.Getenv,
		httpClient: &http.Client{Timeout: requestTimeout},
		backoff:    github.DefaultBackoff,
		endpoint:   github.APIURL,
	}
	os.Exit(run(context.Background(), os.Args[1:], env))
}

func run(ctx context.Context, args []string, env *environment) int {
	flags := flag.NewFlagSet(programName, flag.ContinueOnError)
	flags.SetOutput(env.stderr)
	flags.Usage = func() { usage(flags) }
	owner := flags.String("owner", defaultOwner, "GitHub user or organisation whose repositories are checked")
	onlyGate := flags.Bool("only-gate", false,
		"check only that a GitHub Actions job reports every required check, not the licence or community health files")
	policyPath := flags.String("ci-policy", "",
		"file holding the owner's fleet CI policy, the ci_policy output of its OpenTofu stack; "+
			"checks the workflows of every repository the policy reaches")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitConforms
		}
		return exitError
	}
	if flags.NArg() != 0 {
		usage(flags)
		return exitError
	}
	var entries cipolicy.Entries
	if *policyPath != "" {
		var err error
		if entries, err = loadPolicy(*policyPath, *owner); err != nil {
			return fail(env.stderr, err)
		}
	}

	token := env.getenv("GITHUB_TOKEN")
	if token == "" {
		return fail(env.stderr, errTokenUnset)
	}
	client := conformance.NewGitHubClient(env.httpClient, env.endpoint, token, env.backoff)
	repositories, err := client.Repositories(ctx, *owner)
	if err != nil {
		return fail(env.stderr, err)
	}

	check := conformance.Check
	if *onlyGate {
		check = conformance.CheckGate
	}
	result := check(repositories)
	if *policyPath == "" {
		return finish(env, *owner, &result)
	}
	belowStrict, err := checkWorkflows(ctx, client, repositories, entries, &result)
	if err != nil {
		return fail(env.stderr, err)
	}
	return finishWithPolicy(env, *owner, &result, belowStrict)
}

// loadPolicy renders the baseline workflow of every repository past the off stage, so a placeholder
// image or a bad runner label stops the run before GitHub is read.
func loadPolicy(path, owner string) (cipolicy.Entries, error) {
	policy, err := cipolicy.Read(path)
	if err != nil {
		return nil, err
	}
	if err := policy.CheckOwner(owner); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return policy.Entries()
}

func finish(env *environment, owner string, result *conformance.Result) int {
	if err := printViolations(env.stdout, result); err != nil {
		return fail(env.stderr, err)
	}
	code := exitConforms
	if len(result.Violations) > 0 {
		code = exitViolations
	}
	return report(env.stderr, code, fmt.Sprintf("%s: %d repositories checked, %d violation(s)\n",
		owner, result.Checked, len(result.Violations)))
}

func finishWithPolicy(env *environment, owner string, result *conformance.Result, belowStrict []stageRow) int {
	if err := printViolations(env.stdout, result); err != nil {
		return fail(env.stderr, err)
	}
	if err := printBelowStrict(env, owner, belowStrict); err != nil {
		return fail(env.stderr, err)
	}
	failing := result.Failing()
	code := exitConforms
	if failing > 0 {
		code = exitViolations
	}
	return report(env.stderr, code, fmt.Sprintf("%s: %d repositories checked, %d violation(s), %d failing, %d below strict\n",
		owner, result.Checked, len(result.Violations), failing, len(belowStrict)))
}

func printViolations(w io.Writer, result *conformance.Result) error {
	for i := range result.Violations {
		if _, err := fmt.Fprintln(w, result.Violations[i].String()); err != nil {
			return fmt.Errorf("writing violations: %w", err)
		}
	}
	return nil
}

func usage(flags *flag.FlagSet) {
	text := "Usage: " + programName + " [--owner LOGIN] [--only-gate] [--ci-policy FILE]\n\n" +
		"Fails when a non-fork, non-archived repository of the owner is not licensed under " + conformance.RequiredLicence + "\n" +
		"or carries community health files of its own instead of the defaults from its " + conformance.DefaultsRepository +
		" repository,\n" +
		"or when no GitHub Actions job reports a check its default branch requires, on the head of that branch\n" +
		"or of its last merged pull request. With --only-gate, only the last of these.\n" +
		"With --ci-policy, also checks the workflows of every repository past the off stage against the fleet\n" +
		"CI policy and " + conformance.BaselinePath + " against its rendering; a violation fails where the\n" +
		"repository's stage fails its group and is reported otherwise. Lists the repositories below strict.\n" +
		"Reads GitHub with the token in GITHUB_TOKEN, which needs read access to Metadata, Contents, Actions\n" +
		"and Pull requests. Exits 1 on a violation that fails, 2 on an error.\n\nFlags:\n"
	if _, err := io.WriteString(flags.Output(), text); err != nil {
		return
	}
	flags.PrintDefaults()
}

func fail(stderr io.Writer, err error) int {
	return report(stderr, exitError, fmt.Sprintf("%s: %v\n", programName, err))
}

func report(w io.Writer, code int, text string) int {
	if _, err := io.WriteString(w, text); err != nil {
		return exitError
	}
	return code
}
