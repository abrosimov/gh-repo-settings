package blocked

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const queryStatus = "status"

// Grace is how long a check or run may wait before it counts as blocked; Lookback how far back a workflow
// that never started is reported; Now the moment both are measured from.
type Options struct {
	Now      time.Time
	Grace    time.Duration
	Lookback time.Duration
}

type Scanner struct {
	api  *github.Client
	opts Options
}

type Result struct {
	Findings []Finding
	Scanned  int
}

type pullScan struct {
	repo   *github.Repository
	pull   *github.PullRequest
	checks []requiredCheck
}

func NewScanner(api *github.Client, opts *Options) *Scanner {
	return &Scanner{api: api, opts: *opts}
}

// Scan reads every repository of the owner that is neither a fork nor archived.
func (s *Scanner) Scan(ctx context.Context, owner string) (Result, error) {
	repositories, err := s.api.Repositories(ctx, owner)
	if err != nil {
		return Result{}, err
	}
	var result Result
	for i := range repositories {
		repo := &repositories[i]
		if repo.Fork || repo.Archived {
			continue
		}
		result.Scanned++
		runs, err := s.runFindings(ctx, repo)
		if err != nil {
			return Result{}, err
		}
		pulls, err := s.pullFindings(ctx, repo)
		if err != nil {
			return Result{}, err
		}
		result.Findings = append(append(result.Findings, runs...), pulls...)
	}
	return result, nil
}

func (s *Scanner) runFindings(ctx context.Context, repo *github.Repository) ([]Finding, error) {
	var findings []Finding
	seen := map[int64]bool{}
	for _, status := range stuckRunStatuses {
		runs, err := s.api.WorkflowRuns(ctx, repo.Owner.Login, repo.Name, url.Values{queryStatus: {status}})
		if err != nil {
			return nil, err
		}
		for i := range runs {
			if !seen[runs[i].ID] && s.pastGrace(runs[i].CreatedAt) {
				seen[runs[i].ID] = true
				findings = append(findings, runFinding(KindStuckRun, repo, &runs[i]))
			}
		}
	}
	since := s.opts.Now.Add(-s.opts.Lookback)
	filter := url.Values{queryStatus: {statusCompleted}, "created": {">=" + since.UTC().Format(time.RFC3339)}}
	runs, err := s.api.WorkflowRuns(ctx, repo.Owner.Login, repo.Name, filter)
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if runs[i].Conclusion == conclusionStartupFailure && !runs[i].CreatedAt.Before(since) {
			findings = append(findings, runFinding(KindNeverStarted, repo, &runs[i]))
		}
	}
	return findings, nil
}

func runFinding(kind Kind, repo *github.Repository, run *github.WorkflowRun) Finding {
	return Finding{
		Since:      run.CreatedAt,
		Kind:       kind,
		Repository: repo.FullName(),
		Place:      run.HeadBranch,
		Name:       run.Name,
		Link:       run.HTMLURL,
		Who:        runActor(run),
	}
}

func (s *Scanner) pullFindings(ctx context.Context, repo *github.Repository) ([]Finding, error) {
	pulls, err := s.api.OpenPulls(ctx, repo.Owner.Login, repo.Name)
	if err != nil {
		return nil, err
	}
	requiredByBase := map[string][]string{}
	var findings []Finding
	for i := range pulls {
		if pulls[i].Draft {
			continue
		}
		base := pulls[i].Base.Ref
		required, known := requiredByBase[base]
		if !known {
			if required, err = s.api.RequiredChecks(ctx, repo.Owner.Login, repo.Name, base); err != nil {
				return nil, err
			}
			requiredByBase[base] = required
		}
		found, err := s.pullFinding(ctx, repo, &pulls[i], required)
		if err != nil {
			return nil, err
		}
		findings = append(findings, found...)
	}
	return findings, nil
}

func (s *Scanner) pullFinding(
	ctx context.Context, repo *github.Repository, pull *github.PullRequest, required []string,
) ([]Finding, error) {
	jobs, err := s.api.CommitJobs(ctx, repo.Owner.Login, repo.Name, pull.Head.SHA)
	if err != nil {
		return nil, err
	}
	scan := pullScan{repo: repo, pull: pull, checks: assess(required, jobs)}
	findings := s.stuckChecks(&scan)
	passed := allPassed(scan.checks)
	if !passed && !anyMissing(scan.checks) {
		return findings, nil
	}
	committed, err := s.api.CommitTime(ctx, repo.Owner.Login, repo.Name, pull.Head.SHA)
	if err != nil {
		return nil, err
	}
	if !s.pastGrace(committed) {
		return findings, nil
	}
	if !passed {
		return append(findings, scan.missingChecks(committed)...), nil
	}
	detailed, err := s.api.Pull(ctx, repo.Owner.Login, repo.Name, pull.Number)
	if err != nil {
		return nil, err
	}
	if detailed.MergeableState == github.MergeableStateBlocked {
		findings = append(findings, scan.finding(KindBlockedByRule, "", pull.HTMLURL, committed))
	}
	return findings, nil
}

func (s *Scanner) stuckChecks(scan *pullScan) []Finding {
	var findings []Finding
	for i := range scan.checks {
		check := &scan.checks[i]
		if check.state != checkPending {
			continue
		}
		if since := jobSince(check.job); s.pastGrace(since) {
			findings = append(findings, scan.finding(KindStuckCheck, check.name, check.job.HTMLURL, since))
		}
	}
	return findings
}

func (p *pullScan) missingChecks(committed time.Time) []Finding {
	var findings []Finding
	for i := range p.checks {
		if p.checks[i].state == checkMissing {
			findings = append(findings, p.finding(KindMissingCheck, p.checks[i].name, p.pull.HTMLURL, committed))
		}
	}
	return findings
}

func (p *pullScan) finding(kind Kind, name, link string, since time.Time) Finding {
	return Finding{
		Since:      since,
		Kind:       kind,
		Repository: p.repo.FullName(),
		Place:      "#" + strconv.Itoa(p.pull.Number),
		Name:       name,
		Link:       link,
		Who:        p.pull.User.Login,
	}
}

func (s *Scanner) pastGrace(since time.Time) bool {
	return s.opts.Now.Sub(since) > s.opts.Grace
}
