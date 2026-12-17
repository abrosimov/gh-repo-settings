package github

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"time"
)

const (
	// BaselineCheck is the check the baseline ruleset requires on the default branch of every repository.
	BaselineCheck = "required"

	PermissionActions      = "Actions"
	PermissionContents     = "Contents"
	PermissionMetadata     = "Metadata"
	PermissionPullRequests = "Pull requests"

	ruleRequiredStatusChecks = "required_status_checks"
)

// Job is a job of a workflow run: GitHub Actions reports each job as a check run of the same name. Jobs
// are read instead of check runs because a fine-grained token cannot read a private repository's check runs.
type Job struct {
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"started_at"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	HTMLURL    string    `json:"html_url"`
	ID         int64     `json:"id"`
}

type WorkflowRun struct {
	CreatedAt       time.Time `json:"created_at"`
	TriggeringActor *Account  `json:"triggering_actor"`
	Actor           *Account  `json:"actor"`
	Name            string    `json:"name"`
	HeadBranch      string    `json:"head_branch"`
	HeadSHA         string    `json:"head_sha"`
	HTMLURL         string    `json:"html_url"`
	Status          string    `json:"status"`
	Conclusion      string    `json:"conclusion"`
	ID              int64     `json:"id"`
}

type branchRule struct {
	Type       string `json:"type"`
	Parameters struct {
		RequiredStatusChecks []struct {
			Context string `json:"context"`
		} `json:"required_status_checks"`
	} `json:"parameters"`
}

type workflowRunsPage struct {
	WorkflowRuns []WorkflowRun `json:"workflow_runs"`
}

type jobsPage struct {
	Jobs []Job `json:"jobs"`
}

type gitReference struct {
	Object struct {
		SHA string `json:"sha"`
	} `json:"object"`
}

type gitCommit struct {
	Committer struct {
		Date time.Time `json:"date"`
	} `json:"committer"`
}

// RequiredChecks returns BaselineCheck and every check the rulesets on the branch require, sorted.
func (c *Client) RequiredChecks(ctx context.Context, owner, repo, branch string) ([]string, error) {
	path := RepositoryPath(owner, repo) + "/rules/branches/" + EscapeRef(branch) + "?" + queryPerPage + "=" + pageSize
	rules, err := List[branchRule](ctx, c, path, "the rules of "+branch+" in "+owner+"/"+repo)
	if err != nil {
		return nil, RequirePermission(err, PermissionMetadata)
	}
	checks := []string{BaselineCheck}
	for i := range rules {
		if rules[i].Type != ruleRequiredStatusChecks {
			continue
		}
		for _, check := range rules[i].Parameters.RequiredStatusChecks {
			checks = append(checks, check.Context)
		}
	}
	slices.Sort(checks)
	return slices.Compact(checks), nil
}

func (c *Client) BranchHead(ctx context.Context, owner, repo, branch string) (string, error) {
	path := RepositoryPath(owner, repo) + "/git/ref/heads/" + EscapeRef(branch)
	ref, err := Get[gitReference](ctx, c, path, "reading the head of "+branch+" in "+owner+"/"+repo)
	if err != nil {
		return "", RequirePermission(err, PermissionContents)
	}
	return ref.Object.SHA, nil
}

func (c *Client) CommitTime(ctx context.Context, owner, repo, sha string) (time.Time, error) {
	path := RepositoryPath(owner, repo) + "/git/commits/" + url.PathEscape(sha)
	commit, err := Get[gitCommit](ctx, c, path, "reading the commit "+sha+" of "+owner+"/"+repo)
	if err != nil {
		return time.Time{}, RequirePermission(err, PermissionContents)
	}
	return commit.Committer.Date, nil
}

// WorkflowRuns lists the runs of a repository that match the query, as GET /repos/{owner}/{repo}/actions/runs takes it.
func (c *Client) WorkflowRuns(ctx context.Context, owner, repo string, filter url.Values) ([]WorkflowRun, error) {
	query := url.Values{queryPerPage: {pageSize}, "exclude_pull_requests": {"true"}}
	maps.Copy(query, filter)
	path := RepositoryPath(owner, repo) + "/actions/runs?" + query.Encode()
	var runs []WorkflowRun
	for page, err := range Pages[workflowRunsPage](ctx, c, path, "workflow runs of "+owner+"/"+repo) {
		if err != nil {
			return nil, RequirePermission(err, PermissionActions)
		}
		runs = append(runs, page.WorkflowRuns...)
	}
	return runs, nil
}

// CommitJobs lists the jobs of the latest attempt of every workflow run on the commit.
func (c *Client) CommitJobs(ctx context.Context, owner, repo, sha string) ([]Job, error) {
	runs, err := c.WorkflowRuns(ctx, owner, repo, url.Values{"head_sha": {sha}})
	if err != nil {
		return nil, err
	}
	var jobs []Job
	for i := range runs {
		runID := strconv.FormatInt(runs[i].ID, 10)
		path := RepositoryPath(owner, repo) + "/actions/runs/" + runID + "/jobs?filter=latest&" + queryPerPage + "=" + pageSize
		for page, err := range Pages[jobsPage](ctx, c, path, "the jobs of run "+runID+" of "+owner+"/"+repo) {
			if err != nil {
				return nil, RequirePermission(err, PermissionActions)
			}
			jobs = append(jobs, page.Jobs...)
		}
	}
	return jobs, nil
}
