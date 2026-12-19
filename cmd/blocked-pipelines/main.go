package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/blocked"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	exitNoneBlocked = 0
	exitBlocked     = 1
	exitError       = 2

	programName = "blocked-pipelines"

	defaultGrace    = time.Hour
	defaultLookback = 24 * time.Hour

	// Longer than GitHub's own processing limit, so a slow request fails with GitHub's error rather than ours.
	requestTimeout = 20 * time.Second
)

var (
	errTokenUnset       = errors.New("GITHUB_TOKEN is not set: export a token that can read the owners' repositories")
	errNoOwner          = errors.New("name at least one owner with --owner")
	errEmptyOwner       = errors.New("an owner cannot be empty")
	errNegativeGrace    = errors.New("--grace cannot be negative")
	errLookbackPositive = errors.New("--lookback must be positive")
)

type environment struct {
	stdout     io.Writer
	stderr     io.Writer
	getenv     func(string) string
	now        func() time.Time
	httpClient *http.Client
	backoff    github.Backoff
	endpoint   string
}

type options struct {
	owners   []string
	grace    time.Duration
	lookback time.Duration
}

func main() {
	env := &environment{
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		getenv:     os.Getenv,
		now:        time.Now,
		httpClient: &http.Client{Timeout: requestTimeout},
		backoff:    github.DefaultBackoff,
		endpoint:   github.APIURL,
	}
	os.Exit(run(context.Background(), os.Args[1:], env))
}

func run(ctx context.Context, args []string, env *environment) int {
	opts, code, ok := parse(args, env.stderr)
	if !ok {
		return code
	}
	token := env.getenv("GITHUB_TOKEN")
	if token == "" {
		return fail(env.stderr, errTokenUnset)
	}
	now := env.now()
	scanner := blocked.NewScanner(github.NewClient(env.httpClient, env.endpoint, token, env.backoff),
		&blocked.Options{Now: now, Grace: opts.grace, Lookback: opts.lookback})
	var findings []blocked.Finding
	scanned := 0
	for _, owner := range opts.owners {
		result, err := scanner.Scan(ctx, owner)
		if err != nil {
			return fail(env.stderr, err)
		}
		findings = append(findings, result.Findings...)
		scanned += result.Scanned
	}
	if err := blocked.Render(env.stdout, findings, now); err != nil {
		return fail(env.stderr, err)
	}
	code = exitNoneBlocked
	if len(findings) > 0 {
		code = exitBlocked
	}
	return report(env.stderr, code, fmt.Sprintf("%s: %d repositories scanned, %d blocked pipeline(s)\n",
		strings.Join(opts.owners, ", "), scanned, len(findings)))
}

// parse returns the options, or the exit code when the run ends here: 0 for --help, 2 for bad arguments.
func parse(args []string, stderr io.Writer) (options, int, bool) {
	opts := options{}
	flags := flag.NewFlagSet(programName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(flags) }
	flags.Func("owner", "GitHub user or organisation whose repositories are scanned; repeat for several", func(owner string) error {
		if owner == "" {
			return errEmptyOwner
		}
		if !slices.ContainsFunc(opts.owners, func(known string) bool { return strings.EqualFold(known, owner) }) {
			opts.owners = append(opts.owners, owner)
		}
		return nil
	})
	flags.DurationVar(&opts.grace, "grace", defaultGrace, "how long a check or run may wait before it counts as blocked")
	flags.DurationVar(&opts.lookback, "lookback", defaultLookback, "how far back a workflow that never started is reported")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return opts, exitNoneBlocked, false
		}
		return opts, exitError, false
	}
	if flags.NArg() != 0 {
		usage(flags)
		return opts, exitError, false
	}
	if err := validate(&opts); err != nil {
		return opts, fail(stderr, err), false
	}
	return opts, 0, true
}

func validate(opts *options) error {
	switch {
	case len(opts.owners) == 0:
		return errNoOwner
	case opts.grace < 0:
		return errNegativeGrace
	case opts.lookback <= 0:
		return errLookbackPositive
	default:
		return nil
	}
}

func usage(flags *flag.FlagSet) {
	text := "Usage: " + programName + " --owner LOGIN [--owner LOGIN]... [--grace DURATION] [--lookback DURATION]\n\n" +
		"Reports, as a Markdown table on stdout, the pipelines of every non-fork, non-archived repository of the\n" +
		"owners that are blocked rather than red: an open pull request missing a required check, or with one\n" +
		"queued or pending past the grace period, or with every required check green yet blocked by a rule;\n" +
		"a workflow run waiting to start past the grace period; a workflow that never started in the lookback.\n" +
		"Reads GitHub with the token in GITHUB_TOKEN, which needs read access to Metadata, Contents, Actions\n" +
		"and Pull requests. Exits 1 when anything is blocked, 2 on an error.\n\nFlags:\n"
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
