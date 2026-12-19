package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/github"
	"github.com/abrosimov/gh-repo-settings/internal/workflowsync"
)

const (
	exitSynced  = 0
	exitFailed  = 1
	exitAborted = 2

	programName = "workflow-sync"

	// Longer than GitHub's own processing limit, so a slow request fails with GitHub's error rather than ours.
	requestTimeout = 20 * time.Second
)

var (
	errTokenUnset  = errors.New("GITHUB_TOKEN is not set: export a token that can write the owner's contents, pull requests and workflows")
	errOwnerUnset  = errors.New("name the owner with --owner")
	errPolicyUnset = errors.New("name the CI policy file with --ci-policy")
)

type environment struct {
	stdout     io.Writer
	stderr     io.Writer
	getenv     func(string) string
	httpClient *http.Client
	backoff    github.Backoff
	endpoint   string
}

type tally struct {
	inSync   int
	proposed int
	skipped  int
	failed   int
	off      int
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
	owner, policyPath, code, ok := parse(args, env.stderr)
	if !ok {
		return code
	}
	entries, err := loadPolicy(policyPath, owner)
	if err != nil {
		return fail(env.stderr, err)
	}
	token := env.getenv("GITHUB_TOKEN")
	if token == "" {
		return fail(env.stderr, errTokenUnset)
	}
	syncer := workflowsync.NewSyncer(github.NewClient(env.httpClient, env.endpoint, token, env.backoff), owner)
	var counts tally
	for i := range entries {
		var synced workflowsync.Report
		if entries[i].Setting.Stage == fleetpolicy.StageOff {
			synced = syncer.Withdraw(ctx, &entries[i])
		} else {
			synced = syncer.Sync(ctx, &entries[i])
		}
		counts.add(synced.Outcome)
		if synced.Outcome == workflowsync.OutcomeOff && synced.Detail == "" {
			continue
		}
		if _, err := fmt.Fprintln(env.stdout, synced.String()); err != nil {
			return fail(env.stderr, fmt.Errorf("writing the report: %w", err))
		}
	}
	code = exitSynced
	if counts.failed > 0 {
		code = exitFailed
	}
	return report(env.stderr, code, fmt.Sprintf("%s: %d in sync, %d given a pull request, %d skipped, %d failed, %d off\n",
		owner, counts.inSync, counts.proposed, counts.skipped, counts.failed, counts.off))
}

// loadPolicy renders the baseline workflow of every repository past the off stage, so a placeholder
// image or a bad runner label stops the run before GitHub is touched.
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

func (t *tally) add(outcome workflowsync.Outcome) {
	switch outcome {
	case workflowsync.OutcomeInSync:
		t.inSync++
	case workflowsync.OutcomeProposed:
		t.proposed++
	case workflowsync.OutcomeSkipped:
		t.skipped++
	case workflowsync.OutcomeFailed:
		t.failed++
	case workflowsync.OutcomeOff:
		t.off++
	default:
		t.failed++
	}
}

// parse returns the owner and the policy path, or the exit code when the run ends here: 0 for --help, 2
// for bad arguments.
func parse(args []string, stderr io.Writer) (owner, policyPath string, code int, ok bool) {
	flags := flag.NewFlagSet(programName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(flags) }
	flags.StringVar(&owner, "owner", "", "GitHub user or organisation whose repositories are synced")
	flags.StringVar(&policyPath, "ci-policy", "", "file holding the owner's fleet CI policy, the ci_policy output of its OpenTofu stack")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", "", exitSynced, false
		}
		return "", "", exitAborted, false
	}
	if flags.NArg() != 0 {
		usage(flags)
		return "", "", exitAborted, false
	}
	switch {
	case strings.TrimSpace(owner) == "":
		return "", "", fail(stderr, errOwnerUnset), false
	case policyPath == "":
		return "", "", fail(stderr, errPolicyUnset), false
	default:
		return owner, policyPath, exitSynced, true
	}
}

func usage(flags *flag.FlagSet) {
	text := "Usage: " + programName + " --owner LOGIN --ci-policy FILE\n\n" +
		"Keeps " + conformance.BaselinePath + " of every repository the CI policy names past the off stage, other\n" +
		"than archived, forked or empty ones, equal to its rendering of fleet/baseline.yml.tmpl: where it differs,\n" +
		"brings the branch " + workflowsync.SyncBranch + " to the default branch plus one commit GitHub signs, opens\n" +
		"a pull request from it unless one is open, and turns on auto-merge with a merge commit. Where it is\n" +
		"equal, and in a repository at off that is not archived, closes any pull request still open from\n" +
		workflowsync.SyncBranch + " and deletes the branch. Prints one line per repository, none for a repository\n" +
		"at off that needed nothing. Uses the token in GITHUB_TOKEN, which needs write access to Contents,\n" +
		"Pull requests and Workflows. Exits 1 when a repository failed, 2 when nothing could be done.\n\nFlags:\n"
	if _, err := io.WriteString(flags.Output(), text); err != nil {
		return
	}
	flags.PrintDefaults()
}

func fail(stderr io.Writer, err error) int {
	return report(stderr, exitAborted, fmt.Sprintf("%s: %v\n", programName, err))
}

func report(w io.Writer, code int, text string) int {
	if _, err := io.WriteString(w, text); err != nil {
		return exitAborted
	}
	return code
}
