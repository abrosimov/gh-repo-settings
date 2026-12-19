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

var (
	errTokenUnset  = errors.New("GITHUB_TOKEN is not set: export a token that can read the owner's repositories")
	errPolicyEmpty = errors.New("--ci-policy names no file: give the policy file, or leave the flag out to check no workflows")
)

type options struct {
	owner       string
	policyPath  string
	onlyGate    bool
	reportDrift bool
}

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
	opts, code := parseFlags(args, env.stderr)
	if opts == nil {
		return code
	}
	var entries cipolicy.Entries
	if opts.policyPath != "" {
		var err error
		if entries, err = loadPolicy(opts.policyPath, opts.owner); err != nil {
			return fail(env.stderr, err)
		}
	}

	token := env.getenv("GITHUB_TOKEN")
	if token == "" {
		return fail(env.stderr, errTokenUnset)
	}
	client := conformance.NewGitHubClient(env.httpClient, env.endpoint, token, env.backoff)
	repositories, err := client.Repositories(ctx, opts.owner)
	if err != nil {
		return fail(env.stderr, err)
	}

	check := conformance.Check
	if opts.onlyGate {
		check = conformance.CheckGate
	}
	result := check(repositories)
	if opts.policyPath == "" {
		return finish(env, opts.owner, &result)
	}
	var checkerOptions []conformance.CheckerOption
	if opts.reportDrift {
		checkerOptions = append(checkerOptions, conformance.ReportBaselineDrift())
	}
	belowStrict, err := checkWorkflows(ctx, client, repositories, entries, &result, checkerOptions...)
	if err != nil {
		return fail(env.stderr, err)
	}
	return finishWithPolicy(env, opts.owner, &result, belowStrict)
}

// parseFlags returns the options, or nil and the exit code when the run ends here: 0 for --help, 2 for bad
// arguments.
func parseFlags(args []string, stderr io.Writer) (parsed *options, code int) {
	opts := &options{}
	flags := flag.NewFlagSet(programName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(flags) }
	flags.StringVar(&opts.owner, "owner", defaultOwner, "GitHub user or organisation whose repositories are checked")
	flags.BoolVar(&opts.onlyGate, "only-gate", false,
		"check only that a GitHub Actions job reports every required check, not the licence or community health files")
	flags.StringVar(&opts.policyPath, "ci-policy", "",
		"file holding the owner's fleet CI policy, the ci_policy output of its OpenTofu stack; "+
			"checks the workflows of every repository the policy reaches")
	flags.BoolVar(&opts.reportDrift, "report-baseline-drift", false,
		"with --ci-policy, report a "+conformance.BaselinePath+" that differs from its rendering or is missing, "+
			"never failing on it whatever the stage")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, exitConforms
		}
		return nil, exitError
	}
	if flags.NArg() != 0 {
		usage(flags)
		return nil, exitError
	}
	if opts.policyPath == "" && isSet(flags, "ci-policy") {
		return nil, fail(stderr, errPolicyEmpty)
	}
	return opts, exitConforms
}

func isSet(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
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
	text := "Usage: " + programName + " [--owner LOGIN] [--only-gate] [--ci-policy FILE] [--report-baseline-drift]\n\n" +
		"Fails when a non-fork, non-archived repository of the owner is not licensed under " + conformance.RequiredLicence + "\n" +
		"or carries community health files of its own instead of the defaults from its " + conformance.DefaultsRepository +
		" repository,\n" +
		"or when no GitHub Actions job reports a check its default branch requires, on the head of that branch\n" +
		"or of its last merged pull request. With --only-gate, only the last of these.\n" +
		"With --ci-policy, also checks the workflows of every repository past the off stage against the fleet\n" +
		"CI policy and " + conformance.BaselinePath + " against its rendering; a violation fails where the\n" +
		"repository's stage fails its group and is reported otherwise. Lists the repositories below strict.\n" +
		"With --report-baseline-drift, a " + conformance.BaselinePath + " that differs from its rendering or is\n" +
		"missing is reported and never fails: a pull request's plan renders the change it proposes, which\n" +
		"workflow-sync carries to each repository only after the apply on the default branch.\n" +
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
