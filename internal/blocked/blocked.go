// Package blocked finds pipelines that are blocked rather than red: a pull request waiting on a required
// check no workflow reports, a check or a workflow run that stays queued or pending, a workflow that never
// started, and a pull request whose checks all pass that a rule still holds back. A running check is not
// a blocked one. A red check or run is
// not a blocked one and is never reported.
package blocked

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

type Kind string

const (
	KindMissingCheck  Kind = "missing required check"
	KindStuckCheck    Kind = "stuck check"
	KindStuckRun      Kind = "stuck run"
	KindNeverStarted  Kind = "workflow never started"
	KindBlockedByRule Kind = "blocked by a rule"
)

const (
	conclusionStartupFailure = "startup_failure"
	statusCompleted          = "completed"
	statusQueued             = "queued"
	statusWaiting            = "waiting"
	statusPending            = "pending"
	statusRequested          = "requested"
	statusInProgress         = "in_progress"

	// A run waiting for a maintainer to approve a fork's pull request; it never times out.
	statusActionRequired = "action_required"

	pullPrefix = "#"
)

var (
	kindOrder = []Kind{KindMissingCheck, KindStuckCheck, KindStuckRun, KindNeverStarted, KindBlockedByRule}

	// The statuses of a job or a run that waits to start; a running one is not blocked.
	waitingStatuses = []string{statusQueued, statusWaiting, statusPending, statusRequested}

	stuckRunStatuses = append(slices.Clone(waitingStatuses), statusActionRequired)

	passingConclusions = []string{"success", "neutral", "skipped"}
)

// Finding is one blocked pipeline. Place is a pull request ("#12") or a branch, Name the check or
// workflow, Who the pull request's author or the run's triggering actor.
type Finding struct {
	Since      time.Time
	Kind       Kind
	Repository string
	Place      string
	Name       string
	Link       string
	Who        string
}

type checkState int

const (
	checkPassed checkState = iota
	checkMissing
	checkWaiting
	checkRunning
	checkRed
)

// requiredCheck is a required check and the latest job reporting it; job is nil when none does.
type requiredCheck struct {
	job   *github.Job
	name  string
	state checkState
}

func assess(required []string, jobs []github.Job) []requiredCheck {
	checks := make([]requiredCheck, 0, len(required))
	for _, name := range required {
		check := requiredCheck{name: name, state: checkMissing}
		for i := range jobs {
			if jobs[i].Name == name && (check.job == nil || later(&jobs[i], check.job)) {
				check.job, check.state = &jobs[i], jobState(&jobs[i])
			}
		}
		checks = append(checks, check)
	}
	return checks
}

func later(a, b *github.Job) bool {
	if a.CreatedAt.Equal(b.CreatedAt) {
		return a.ID > b.ID
	}
	return a.CreatedAt.After(b.CreatedAt)
}

func jobState(job *github.Job) checkState {
	switch {
	case slices.Contains(waitingStatuses, job.Status):
		return checkWaiting
	case job.Status == statusInProgress:
		return checkRunning
	case job.Status == statusCompleted && slices.Contains(passingConclusions, job.Conclusion):
		return checkPassed
	default:
		return checkRed
	}
}

func jobSince(job *github.Job) time.Time {
	if job.CreatedAt.IsZero() {
		return job.StartedAt
	}
	return job.CreatedAt
}

func allPassed(checks []requiredCheck) bool {
	return !slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.state != checkPassed })
}

func anyMissing(checks []requiredCheck) bool {
	return slices.ContainsFunc(checks, func(check requiredCheck) bool { return check.state == checkMissing })
}

func runActor(run *github.WorkflowRun) string {
	switch {
	case run.TriggeringActor != nil:
		return run.TriggeringActor.Login
	case run.Actor != nil:
		return run.Actor.Login
	default:
		return ""
	}
}

func compareFindings(a, b *Finding) int {
	return cmp.Or(
		cmp.Compare(slices.Index(kindOrder, a.Kind), slices.Index(kindOrder, b.Kind)),
		cmp.Compare(a.Repository, b.Repository),
		comparePlaces(a.Place, b.Place),
		cmp.Compare(a.Name, b.Name),
	)
}

// comparePlaces orders pull requests by number, so #9 comes before #10, and branches by name.
func comparePlaces(a, b string) int {
	numberA, pullA := pullNumber(a)
	numberB, pullB := pullNumber(b)
	if pullA && pullB {
		return cmp.Compare(numberA, numberB)
	}
	return cmp.Compare(a, b)
}

func pullNumber(place string) (int, bool) {
	digits, found := strings.CutPrefix(place, pullPrefix)
	if !found {
		return 0, false
	}
	number, err := strconv.Atoi(digits)
	return number, err == nil
}
