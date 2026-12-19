//go:build unit

package github_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	testRepo   = "project"
	testBranch = "main"
	testSHA    = "0123456789abcdef"

	rulesPath = "/repos/" + testOwner + "/" + testRepo + "/rules/branches/" + testBranch
	refPath   = "/repos/" + testOwner + "/" + testRepo + "/git/ref/heads/" + testBranch
	commitURL = "/repos/" + testOwner + "/" + testRepo + "/git/commits/" + testSHA
	runsPath  = "/repos/" + testOwner + "/" + testRepo + "/actions/runs"
)

func jobsPathOf(runID int64) string {
	return runsPath + "/" + strconv.FormatInt(runID, 10) + "/jobs"
}

func statusRule(contexts ...string) map[string]any {
	checks := make([]map[string]any, 0, len(contexts))
	for _, name := range contexts {
		checks = append(checks, map[string]any{"context": name, "integration_id": 15368})
	}
	return map[string]any{
		"type": "required_status_checks",
		"parameters": map[string]any{
			"strict_required_status_checks_policy": false,
			"required_status_checks":               checks,
		},
	}
}

func runJSON(id int64, overrides map[string]any) map[string]any {
	run := map[string]any{
		"id":               id,
		"name":             "ci",
		"head_branch":      testBranch,
		"head_sha":         testSHA,
		"html_url":         "https://github.com/" + testOwner + "/" + testRepo + "/actions/runs/" + strconv.FormatInt(id, 10),
		"status":           "completed",
		"conclusion":       "success",
		"created_at":       "2026-01-02T03:04:05Z",
		"triggering_actor": account("trigger-happy", "User"),
		"actor":            account("original", "User"),
	}
	maps.Copy(run, overrides)
	return run
}

func jobJSON(id int64, name string, overrides map[string]any) map[string]any {
	job := map[string]any{
		"id":         id,
		"name":       name,
		"status":     "completed",
		"conclusion": "success",
		"html_url":   "https://github.com/" + testOwner + "/" + testRepo + "/actions/runs/1/job/" + strconv.FormatInt(id, 10),
		"created_at": "2026-01-02T03:04:05Z",
		"started_at": "2026-01-02T03:05:06Z",
		"run_id":     11,
	}
	maps.Copy(job, overrides)
	return job
}

func runsPage(runs ...map[string]any) map[string]any {
	if runs == nil {
		runs = []map[string]any{}
	}
	return map[string]any{"total_count": len(runs), "workflow_runs": runs}
}

func jobsPage(jobs ...map[string]any) map[string]any {
	if jobs == nil {
		jobs = []map[string]any{}
	}
	return map[string]any{"total_count": len(jobs), "jobs": jobs}
}

func mustTime(t *testing.T, text string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("parsing %q: %v", text, err)
	}
	return parsed
}

// requireRefusalsNamePermission replaces the route of path with each refusal GitHub gives and checks which
// of them the call reports as a missing token permission.
func requireRefusalsNamePermission(
	t *testing.T, routes map[string]handler, path, permission string, call func(*testing.T, *github.Client) error,
) {
	t.Helper()
	refusals := []struct {
		respond    handler
		name       string
		status     int
		permission bool
	}{
		{respond(http.StatusForbidden, `{"message":"Resource not accessible"}`), "403", http.StatusForbidden, true},
		{respond(http.StatusNotFound, `{"message":"Not Found"}`), "404", http.StatusNotFound, true},
		{
			respondWithHeaders(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, "limit"),
			"403 with the rate limit spent", http.StatusForbidden, false,
		},
		{
			respondWithHeaders(http.StatusForbidden, map[string]string{"Retry-After": "60"}, "slow down"),
			"403 with Retry-After", http.StatusForbidden, false,
		},
		{respond(http.StatusUnauthorized, "bad credentials"), "401", http.StatusUnauthorized, false},
		{respond(http.StatusInternalServerError, "boom"), "500", http.StatusInternalServerError, false},
	}
	for _, refusal := range refusals {
		t.Run(refusal.name, func(t *testing.T) {
			replaced := maps.Clone(routes)
			replaced[path] = refusal.respond
			client, fake := newFakeGitHub(t, replaced)

			err := call(t, client)

			if !errors.Is(err, github.ErrStatus) || github.StatusOf(err) != refusal.status {
				t.Fatalf("err = %v, want the status error %d kept in the chain", err, refusal.status)
			}
			wording := "(" + permission + ": read)"
			if got := errors.Is(err, github.ErrPermission); got != refusal.permission {
				t.Errorf("errors.Is(err, ErrPermission) = %t, want %t", got, refusal.permission)
			}
			if got := strings.Contains(err.Error(), wording); got != refusal.permission {
				t.Errorf("err = %q mentions %s: %t, want %t", err, wording, got, refusal.permission)
			}
			if count := fake.Count(path); count != 1 {
				t.Errorf("%s requested %d times, want 1", path, count)
			}
			requireBackoffs(t, fake)
		})
	}
}

func TestRequiredChecks(t *testing.T) {
	decoys := []map[string]any{
		{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}},
		{"type": "deletion", "parameters": map[string]any{"required_status_checks": []map[string]any{{"context": "decoy"}}}},
		{"type": "non_fast_forward"},
	}
	cases := []struct {
		name  string
		rules []map[string]any
		body  string
		want  []string
	}{
		{name: "no rules require nothing", rules: []map[string]any{}, want: nil},
		{name: "a null body is no rules", body: "null", want: nil},
		{name: "a context a rule lists is required", rules: []map[string]any{statusRule("lint")}, want: []string{"lint"}},
		{name: "a context named required is listed like any other", rules: []map[string]any{statusRule("required")}, want: []string{"required"}},
		{
			name:  "contexts are de-duplicated across rules, then sorted",
			rules: []map[string]any{statusRule("test", "lint", "required"), statusRule("lint", "Zeta", "alpha")},
			want:  []string{"Zeta", "alpha", "lint", "required", "test"},
		},
		{
			name:  "other rule types are ignored, whatever their parameters hold",
			rules: append(slices.Clone(decoys), statusRule("lint")),
			want:  []string{"lint"},
		},
		{
			name: "a status rule with no usable parameters adds nothing",
			rules: []map[string]any{
				{"type": "required_status_checks"},
				{"type": "required_status_checks", "parameters": nil},
				{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []map[string]any{}}},
			},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handlerOf := respondJSON(tc.rules)
			if tc.body != "" {
				handlerOf = respond(http.StatusOK, tc.body)
			}
			client, fake := newFakeGitHub(t, map[string]handler{rulesPath: handlerOf})

			got, err := client.RequiredChecks(t.Context(), testOwner, testRepo, testBranch)

			if err != nil {
				t.Fatalf("RequiredChecks: %v", err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("RequiredChecks = %q, want %q", got, tc.want)
			}
			requirePaths(t, fake, rulesPath)
			if query := fake.Requests()[0].Query; query.Get("per_page") != "100" {
				t.Errorf("query = %q, want per_page=100", query.Encode())
			}
		})
	}
}

func TestRequiredChecksFollowsPagesAndEscapesTheBranch(t *testing.T) {
	branchPath := "/repos/" + testOwner + "/" + testRepo + "/rules/branches/release/1.0%20beta"
	routes := map[string]handler{branchPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+branchPath+`?page=2>; rel="next"`)
			writeJSON(w, []map[string]any{statusRule("lint")})
			return
		}
		writeJSON(w, []map[string]any{statusRule("test")})
	}}
	client, fake := newFakeGitHub(t, routes)

	got, err := client.RequiredChecks(t.Context(), testOwner, testRepo, "release/1.0 beta")

	if err != nil || !slices.Equal(got, []string{"lint", "test"}) {
		t.Errorf("RequiredChecks = %q, %v; want the checks of both pages", got, err)
	}
	requirePaths(t, fake, branchPath, branchPath)
}

func TestRequiredChecksNamesTheRulesInAFailure(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{rulesPath: respond(http.StatusInternalServerError, "boom")})

	got, err := client.RequiredChecks(t.Context(), testOwner, testRepo, testBranch)

	requireFailure(t, err, github.ErrStatus)
	if got != nil {
		t.Errorf("RequiredChecks = %q, want none alongside an error", got)
	}
	if want := "listing the rules of main in abrosimov/project: " + github.ErrStatus.Error() + ": 500 boom"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestRequiredChecksRetriesATransientStatus(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{rulesPath: failThenServe(1, http.StatusBadGateway, respondJSON([]map[string]any{}))})

	got, err := client.RequiredChecks(t.Context(), testOwner, testRepo, testBranch)

	if err != nil || len(got) != 0 {
		t.Errorf("RequiredChecks = %q, %v; want nothing required", got, err)
	}
	requireBackoffs(t, fake, 1)
}

func TestRequiredChecksAsksForTheMetadataPermission(t *testing.T) {
	routes := map[string]handler{rulesPath: respondJSON([]map[string]any{})}
	requireRefusalsNamePermission(t, routes, rulesPath, github.PermissionMetadata, func(t *testing.T, client *github.Client) error {
		_, err := client.RequiredChecks(t.Context(), testOwner, testRepo, testBranch)
		return err
	})
}

func TestBranchHead(t *testing.T) {
	t.Run("reads the sha of the branch", func(t *testing.T) {
		ref := map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": testSHA}}
		client, fake := newFakeGitHub(t, map[string]handler{refPath: respondJSON(ref)})

		got, err := client.BranchHead(t.Context(), testOwner, testRepo, testBranch)

		if err != nil || got != testSHA {
			t.Errorf("BranchHead = %q, %v; want %q", got, err, testSHA)
		}
		requirePaths(t, fake, refPath)
	})

	t.Run("escapes each segment of the branch", func(t *testing.T) {
		escaped := "/repos/" + testOwner + "/" + testRepo + "/git/ref/heads/release/1.0%20beta/q%3Fx"
		client, fake := newFakeGitHub(t, map[string]handler{escaped: respondJSON(map[string]any{"object": map[string]any{"sha": testSHA}})})

		got, err := client.BranchHead(t.Context(), testOwner, testRepo, "release/1.0 beta/q?x")

		if err != nil || got != testSHA {
			t.Errorf("BranchHead = %q, %v; want %q", got, err, testSHA)
		}
		requirePaths(t, fake, escaped)
	})

	t.Run("a body that is not JSON fails to decode", func(t *testing.T) {
		client, _ := newFakeGitHub(t, map[string]handler{refPath: respond(http.StatusOK, "{")})

		got, err := client.BranchHead(t.Context(), testOwner, testRepo, testBranch)

		if !isSyntaxError(err) || got != "" {
			t.Errorf("BranchHead = %q, %v; want a syntax error and no sha", got, err)
		}
		if want := "decoding the response to reading the head of main in abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
			t.Errorf("err = %q, want it to start with %q", err, want)
		}
	})

	t.Run("asks for the contents permission", func(t *testing.T) {
		routes := map[string]handler{refPath: respondJSON(map[string]any{"object": map[string]any{"sha": testSHA}})}
		requireRefusalsNamePermission(t, routes, refPath, github.PermissionContents, func(t *testing.T, client *github.Client) error {
			_, err := client.BranchHead(t.Context(), testOwner, testRepo, testBranch)
			return err
		})
	})
}

func TestCommitTime(t *testing.T) {
	t.Run("reads the committer date", func(t *testing.T) {
		body := map[string]any{
			"sha":       testSHA,
			"author":    map[string]any{"date": "2020-01-01T00:00:00Z"},
			"committer": map[string]any{"date": "2026-03-04T05:06:07+02:00"},
		}
		client, fake := newFakeGitHub(t, map[string]handler{commitURL: respondJSON(body)})

		got, err := client.CommitTime(t.Context(), testOwner, testRepo, testSHA)

		if err != nil || !got.Equal(mustTime(t, "2026-03-04T03:06:07Z")) {
			t.Errorf("CommitTime = %s, %v; want 2026-03-04T03:06:07Z, the committer date rather than the author date", got, err)
		}
		requirePaths(t, fake, commitURL)
	})

	t.Run("a date that is not a time fails to decode", func(t *testing.T) {
		body := map[string]any{"committer": map[string]any{"date": "yesterday"}}
		client, _ := newFakeGitHub(t, map[string]handler{commitURL: respondJSON(body)})

		got, err := client.CommitTime(t.Context(), testOwner, testRepo, testSHA)

		if err == nil || !got.IsZero() {
			t.Fatalf("CommitTime = %s, %v; want an error and the zero time", got, err)
		}
		if want := "decoding the response to reading the commit " + testSHA + " of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
			t.Errorf("err = %q, want it to start with %q", err, want)
		}
	})

	t.Run("asks for the contents permission", func(t *testing.T) {
		routes := map[string]handler{commitURL: respondJSON(map[string]any{"committer": map[string]any{"date": "2026-03-04T05:06:07Z"}})}
		requireRefusalsNamePermission(t, routes, commitURL, github.PermissionContents, func(t *testing.T, client *github.Client) error {
			_, err := client.CommitTime(t.Context(), testOwner, testRepo, testSHA)
			return err
		})
	})
}

func requireDecodedRun(t *testing.T, run *github.WorkflowRun) {
	t.Helper()
	if run.ID != 11 || run.Name != "ci" || run.HeadBranch != testBranch || run.HeadSHA != testSHA ||
		run.Status != "completed" || run.Conclusion != "success" || !run.CreatedAt.Equal(mustTime(t, "2026-01-02T03:04:05Z")) {
		t.Errorf("run = %+v, want the decoded fields", run)
	}
	if run.TriggeringActor == nil || run.TriggeringActor.Login != "trigger-happy" || run.Actor == nil || run.Actor.Login != "original" {
		t.Errorf("run actors = %+v, %+v, want trigger-happy and original", run.TriggeringActor, run.Actor)
	}
}

func TestWorkflowRunsDecodesTheRunsOfTheQuery(t *testing.T) {
	runs := []map[string]any{
		runJSON(11, nil),
		runJSON(12, map[string]any{"triggering_actor": nil, "conclusion": nil, "status": "queued"}),
	}
	client, fake := newFakeGitHub(t, map[string]handler{runsPath: respondJSON(runsPage(runs...))})

	got, err := client.WorkflowRuns(t.Context(), testOwner, testRepo, url.Values{"status": {"queued"}, "created": {">=2026-01-01T00:00:00Z"}})

	if err != nil || len(got) != 2 {
		t.Fatalf("WorkflowRuns = %+v, %v; want two runs", got, err)
	}
	requireDecodedRun(t, &got[0])
	second := &got[1]
	if second.TriggeringActor != nil || second.Actor == nil || second.Conclusion != "" || second.Status != "queued" {
		t.Errorf("second run = %+v, want no triggering actor, no conclusion, queued", second)
	}
	wantQuery := url.Values{
		"per_page": {"100"}, "exclude_pull_requests": {"true"}, "status": {"queued"}, "created": {">=2026-01-01T00:00:00Z"},
	}
	if got := fake.Requests()[0].Query; got.Encode() != wantQuery.Encode() {
		t.Errorf("query = %q, want %q", got.Encode(), wantQuery.Encode())
	}
	requireAuthorisedGets(t, fake.Requests())
}

func TestWorkflowRunsFollowsPages(t *testing.T) {
	routes := map[string]handler{runsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+runsPath+`?page=2>; rel="next"`)
			writeJSON(w, runsPage(runJSON(11, nil)))
			return
		}
		writeJSON(w, runsPage(runJSON(12, nil)))
	}}
	client, fake := newFakeGitHub(t, routes)

	got, err := client.WorkflowRuns(t.Context(), testOwner, testRepo, nil)

	if err != nil || len(got) != 2 || got[0].ID != 11 || got[1].ID != 12 {
		t.Errorf("WorkflowRuns = %+v, %v; want runs 11 and 12", got, err)
	}
	requirePaths(t, fake, runsPath, runsPath)
}

func TestWorkflowRunsOfNothingIsEmpty(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{runsPath: respondJSON(runsPage())})

	got, err := client.WorkflowRuns(t.Context(), testOwner, testRepo, nil)

	if err != nil || len(got) != 0 {
		t.Errorf("WorkflowRuns = %+v, %v; want none", got, err)
	}
}

func TestWorkflowRunsFailureOnALaterPageDiscardsEarlierRuns(t *testing.T) {
	routes := map[string]handler{runsPath: func(attempt int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "" {
			respond(http.StatusInternalServerError, "boom")(attempt, w, r)
			return
		}
		w.Header().Set("Link", "<"+serverURL(r)+runsPath+`?page=2>; rel="next"`)
		writeJSON(w, runsPage(runJSON(11, nil)))
	}}
	client, _ := newFakeGitHub(t, routes)

	got, err := client.WorkflowRuns(t.Context(), testOwner, testRepo, nil)

	requireFailure(t, err, github.ErrStatus)
	if got != nil {
		t.Errorf("WorkflowRuns = %+v, want none alongside an error", got)
	}
	if want := "listing workflow runs of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestWorkflowRunsAsksForTheActionsPermission(t *testing.T) {
	routes := map[string]handler{runsPath: respondJSON(runsPage())}
	requireRefusalsNamePermission(t, routes, runsPath, github.PermissionActions, func(t *testing.T, client *github.Client) error {
		_, err := client.WorkflowRuns(t.Context(), testOwner, testRepo, nil)
		return err
	})
}

func commitJobsRoutes() map[string]handler {
	return map[string]handler{
		runsPath:       respondJSON(runsPage(runJSON(11, nil), runJSON(12, nil))),
		jobsPathOf(11): respondJSON(jobsPage(jobJSON(101, "required", nil), jobJSON(102, "lint", nil))),
		jobsPathOf(12): respondJSON(jobsPage(jobJSON(103, "deploy", map[string]any{"status": "queued", "conclusion": nil, "run_id": 12}))),
	}
}

func TestCommitJobsListsTheJobsOfTheLatestAttemptOfEveryRunOnTheCommit(t *testing.T) {
	client, fake := newFakeGitHub(t, commitJobsRoutes())

	jobs, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)

	if err != nil {
		t.Fatalf("CommitJobs: %v", err)
	}
	names := make([]string, 0, len(jobs))
	for i := range jobs {
		names = append(names, jobs[i].Name)
	}
	if !slices.Equal(names, []string{"required", "lint", "deploy"}) {
		t.Errorf("job names = %q, want the jobs of run 11 and then run 12 in order", names)
	}
	requirePaths(t, fake, runsPath, jobsPathOf(11), jobsPathOf(12))
	requests := fake.Requests()
	if got := requests[0].Query; got.Get("head_sha") != testSHA || got.Get("exclude_pull_requests") != "true" || got.Get("per_page") != "100" {
		t.Errorf("runs query = %q, want head_sha, exclude_pull_requests and per_page", got.Encode())
	}
	for _, request := range requests[1:] {
		if got := request.Query; got.Get("filter") != "latest" || got.Get("per_page") != "100" {
			t.Errorf("%s query = %q, want filter=latest and per_page=100", request.Path, got.Encode())
		}
	}
	requireAuthorisedGets(t, requests)
}

func TestCommitJobsDecodesEachJob(t *testing.T) {
	client, _ := newFakeGitHub(t, commitJobsRoutes())

	jobs, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)

	if err != nil || len(jobs) != 3 {
		t.Fatalf("CommitJobs = %+v, %v; want three jobs", jobs, err)
	}
	required, deploy := &jobs[0], &jobs[2]
	if required.ID != 101 || required.Status != "completed" || required.Conclusion != "success" ||
		!strings.HasSuffix(required.HTMLURL, "/job/101") ||
		!required.CreatedAt.Equal(mustTime(t, "2026-01-02T03:04:05Z")) || !required.StartedAt.Equal(mustTime(t, "2026-01-02T03:05:06Z")) {
		t.Errorf("required job = %+v, want the decoded fields", required)
	}
	if required.RunID != 11 || deploy.RunID != 12 {
		t.Errorf("run IDs = %d and %d, want the runs 11 and 12 the jobs belong to", required.RunID, deploy.RunID)
	}
	if deploy.Status != "queued" || deploy.Conclusion != "" {
		t.Errorf("deploy job = %+v, want queued with no conclusion", deploy)
	}
}

func TestCommitJobsOfACommitWithoutRunsReadsNoJobs(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{runsPath: respondJSON(runsPage())})

	jobs, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)

	if err != nil || len(jobs) != 0 {
		t.Errorf("CommitJobs = %+v, %v; want none", jobs, err)
	}
	requirePaths(t, fake, runsPath)
}

func TestCommitJobsFollowsThePagesOfJobs(t *testing.T) {
	routes := map[string]handler{
		runsPath: respondJSON(runsPage(runJSON(11, nil))),
		jobsPathOf(11): func(_ int, w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", "<"+serverURL(r)+jobsPathOf(11)+`?filter=latest&page=2>; rel="next"`)
				writeJSON(w, jobsPage(jobJSON(101, "required", nil)))
				return
			}
			writeJSON(w, jobsPage(jobJSON(102, "lint", nil)))
		},
	}
	client, fake := newFakeGitHub(t, routes)

	jobs, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)

	if err != nil || len(jobs) != 2 || jobs[0].Name != "required" || jobs[1].Name != "lint" {
		t.Errorf("CommitJobs = %+v, %v; want both pages", jobs, err)
	}
	requirePaths(t, fake, runsPath, jobsPathOf(11), jobsPathOf(11))
}

func TestCommitJobsFailureOnALaterRunDiscardsTheJobsRead(t *testing.T) {
	routes := commitJobsRoutes()
	routes[jobsPathOf(12)] = respond(http.StatusInternalServerError, "boom")
	client, _ := newFakeGitHub(t, routes)

	jobs, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)

	requireFailure(t, err, github.ErrStatus)
	if jobs != nil {
		t.Errorf("CommitJobs = %+v, want none alongside an error", jobs)
	}
	if want := "listing the jobs of run 12 of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestCommitJobsAsksForTheActionsPermissionOnEveryRequest(t *testing.T) {
	for _, path := range []string{runsPath, jobsPathOf(11), jobsPathOf(12)} {
		t.Run(path, func(t *testing.T) {
			requireRefusalsNamePermission(t, commitJobsRoutes(), path, github.PermissionActions, func(t *testing.T, client *github.Client) error {
				_, err := client.CommitJobs(t.Context(), testOwner, testRepo, testSHA)
				return err
			})
		})
	}
}

func TestCommitJobsWithACancelledContextMakesNoRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, commitJobsRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	jobs, err := client.CommitJobs(ctx, testOwner, testRepo, testSHA)

	requireFailure(t, err, context.Canceled)
	if jobs != nil {
		t.Errorf("CommitJobs = %+v, want none alongside an error", jobs)
	}
	requirePaths(t, fake)
}
