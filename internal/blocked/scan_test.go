//go:build unit

package blocked_test

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/blocked"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	testToken = "blocked-test-token"
	testOwner = "abrosimov"
	testRepo  = "proj"

	grace    = time.Hour
	lookback = 24 * time.Hour

	repoPrefix = "/repos/" + testOwner + "/" + testRepo
	runsPath   = repoPrefix + "/actions/runs"
	pullsPath  = repoPrefix + "/pulls"
)

// now is the clock injected into every Scanner here; nothing under test reads the real one.
var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

type job struct {
	created    time.Time
	started    time.Time
	name       string
	status     string
	conclusion string
	id         int64
}

type run struct {
	created     time.Time
	jobs        []job
	listedUnder []string
	name        string
	branch      string
	sha         string
	status      string
	conclusion  string
	actor       string
	trigger     string
	id          int64
}

type pull struct {
	committed time.Time
	number    int
	sha       string
	base      string
	author    string
	mergeable string
	draft     bool
}

type repo struct {
	rules    map[string][]string
	name     string
	runs     []run
	pulls    []pull
	fork     bool
	archived bool
}

type handler func(w http.ResponseWriter, r *http.Request)

type recordedRequest struct {
	Query url.Values
	Path  string
}

type fakeGitHub struct {
	t        *testing.T
	routes   map[string]handler
	requests []recordedRequest
	mu       sync.Mutex
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	f.mu.Lock()
	f.requests = append(f.requests, recordedRequest{Path: path, Query: r.URL.Query()})
	route := f.routes[path]
	f.mu.Unlock()
	if route == nil {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	route(w, r)
}

func (f *fakeGitHub) Requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeGitHub) Count(path string) int {
	count := 0
	for _, request := range f.Requests() {
		if request.Path == path {
			count++
		}
	}
	return count
}

func (f *fakeGitHub) QueriesOf(path string) []url.Values {
	var queries []url.Values
	for _, request := range f.Requests() {
		if request.Path == path {
			queries = append(queries, request.Query)
		}
	}
	return queries
}

func writeJSON(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}

func respondJSON(value any) handler {
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, value) }
}

func respond(status int, headers map[string]string, body string) handler {
	return func(w http.ResponseWriter, _ *http.Request) {
		for name, value := range headers {
			w.Header().Set(name, value)
		}
		w.WriteHeader(status)
		if _, err := io.WriteString(w, body); err != nil {
			return
		}
	}
}

func timeText(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339)
}

func accountOrNull(login string) any {
	if login == "" {
		return nil
	}
	return map[string]any{"login": login, "type": "User"}
}

func stringOrNull(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func runURL(id int64) string {
	return "https://github.com/" + testOwner + "/" + testRepo + "/actions/runs/" + strconv.FormatInt(id, 10)
}

func jobURL(runID, id int64) string {
	return runURL(runID) + "/job/" + strconv.FormatInt(id, 10)
}

func pullURL(number int) string {
	return "https://github.com/" + testOwner + "/" + testRepo + "/pull/" + strconv.Itoa(number)
}

func (r *run) listedUnderStatus(status string) bool {
	under := r.listedUnder
	if under == nil {
		under = []string{r.status}
	}
	return slices.Contains(under, status)
}

func (r *run) json() map[string]any {
	return map[string]any{
		"id":               r.id,
		"name":             r.name,
		"head_branch":      r.branch,
		"head_sha":         r.sha,
		"html_url":         runURL(r.id),
		"status":           r.status,
		"conclusion":       stringOrNull(r.conclusion),
		"created_at":       timeText(r.created),
		"triggering_actor": accountOrNull(r.trigger),
		"actor":            accountOrNull(r.actor),
	}
}

func (j *job) json(runID int64) map[string]any {
	return map[string]any{
		"id":         j.id,
		"name":       j.name,
		"status":     j.status,
		"conclusion": stringOrNull(j.conclusion),
		"html_url":   jobURL(runID, j.id),
		"created_at": timeText(j.created),
		"started_at": timeText(j.started),
		"run_id":     runID,
	}
}

func (p *pull) json() map[string]any {
	return map[string]any{
		"number":   p.number,
		"html_url": pullURL(p.number),
		"draft":    p.draft,
		"user":     map[string]any{"login": p.author, "type": "User"},
		"head":     map[string]any{"ref": "feature-" + strconv.Itoa(p.number), "sha": p.sha},
		"base":     map[string]any{"ref": p.base, "sha": "base-sha"},
	}
}

// detail is the pull request as GET /pulls/{number} answers it; the listing leaves mergeable_state out.
func (p *pull) detail() map[string]any {
	detailed := p.json()
	detailed["mergeable_state"] = p.mergeable
	return detailed
}

func runsHandler(runs []run) handler {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		listed := []map[string]any{}
		for i := range runs {
			if sha := query.Get("head_sha"); sha != "" {
				if runs[i].sha == sha {
					listed = append(listed, runs[i].json())
				}
				continue
			}
			if runs[i].listedUnderStatus(query.Get("status")) {
				listed = append(listed, runs[i].json())
			}
		}
		writeJSON(w, map[string]any{"workflow_runs": listed})
	}
}

func routesOf(repos ...repo) map[string]handler {
	routes := map[string]handler{
		"/users/" + testOwner: respondJSON(map[string]any{"login": testOwner, "type": "Organization"}),
	}
	listed := make([]map[string]any, 0, len(repos))
	for i := range repos {
		listed = append(listed, map[string]any{
			"name": repos[i].name, "owner": map[string]any{"login": testOwner, "type": "Organization"},
			"fork": repos[i].fork, "archived": repos[i].archived, "default_branch": "main",
		})
		addRepoRoutes(routes, &repos[i])
	}
	routes["/orgs/"+testOwner+"/repos"] = respondJSON(listed)
	return routes
}

func addRepoRoutes(routes map[string]handler, r *repo) {
	prefix := "/repos/" + testOwner + "/" + r.name
	routes[prefix+"/actions/runs"] = runsHandler(r.runs)
	for i := range r.runs {
		jobs := make([]map[string]any, 0, len(r.runs[i].jobs))
		for j := range r.runs[i].jobs {
			jobs = append(jobs, r.runs[i].jobs[j].json(r.runs[i].id))
		}
		routes[prefix+"/actions/runs/"+strconv.FormatInt(r.runs[i].id, 10)+"/jobs"] = respondJSON(map[string]any{"jobs": jobs})
	}
	open := make([]map[string]any, 0, len(r.pulls))
	for i := range r.pulls {
		p := &r.pulls[i]
		open = append(open, p.json())
		routes[prefix+"/pulls/"+strconv.Itoa(p.number)] = respondJSON(p.detail())
		routes[prefix+"/git/commits/"+p.sha] = respondJSON(map[string]any{"committer": map[string]any{"date": timeText(p.committed)}})
		routes[prefix+"/rules/branches/"+p.base] = respondJSON(rulesOf(r.rules[p.base]))
	}
	routes[prefix+"/pulls"] = respondJSON(open)
}

func rulesOf(contexts []string) []map[string]any {
	if len(contexts) == 0 {
		return []map[string]any{}
	}
	checks := make([]map[string]string, 0, len(contexts))
	for _, name := range contexts {
		checks = append(checks, map[string]string{"context": name})
	}
	return []map[string]any{{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}}
}

func newPull(number int) pull {
	return pull{
		number:    number,
		sha:       "sha-" + strconv.Itoa(number),
		base:      "main",
		author:    "author-" + strconv.Itoa(number),
		mergeable: "clean",
		committed: ago(2 * time.Hour),
	}
}

func jobOf(id int64, name, status, conclusion string, created time.Time) job {
	return job{id: id, name: name, status: status, conclusion: conclusion, created: created, started: created}
}

func passed(id int64, name string) job {
	return jobOf(id, name, "completed", "success", ago(3*time.Hour))
}

func runOf(id int64, status string) run {
	return run{id: id, name: "ci", branch: "feature", sha: "sha-run-" + strconv.FormatInt(id, 10), status: status, created: ago(2 * time.Hour)}
}

func pullRepo(p pull, jobs ...job) repo {
	pullRun := run{id: 1000 + int64(p.number), name: "ci", sha: p.sha, status: "in_progress", created: ago(30 * time.Minute), jobs: jobs}
	return repo{name: testRepo, pulls: []pull{p}, runs: []run{pullRun}, rules: map[string][]string{p.base: {"required"}}}
}

func runRepo(runs ...run) repo {
	return repo{name: testRepo, runs: runs}
}

func defaultOptions() blocked.Options {
	return blocked.Options{Now: now, Grace: grace, Lookback: lookback}
}

func startWorld(t *testing.T, routes map[string]handler) (*fakeGitHub, *github.Client) {
	t.Helper()
	fake := &fakeGitHub{t: t, routes: routes}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, github.NewClient(server.Client(), server.URL, testToken, func(int) time.Duration { return 0 })
}

func scanRoutes(t *testing.T, opts blocked.Options, routes map[string]handler) (*fakeGitHub, blocked.Result, error) {
	t.Helper()
	fake, client := startWorld(t, routes)
	result, err := blocked.NewScanner(client, &opts).Scan(t.Context(), testOwner)
	return fake, result, err
}

func scan(t *testing.T, repos ...repo) (*fakeGitHub, blocked.Result) {
	t.Helper()
	fake, result, err := scanRoutes(t, defaultOptions(), routesOf(repos...))
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	return fake, result
}

func findingKey(f *blocked.Finding) string {
	return strings.Join([]string{string(f.Kind), f.Repository, f.Place, f.Name}, "|")
}

func requireFindings(t *testing.T, got []blocked.Finding, want ...blocked.Finding) {
	t.Helper()
	sorted := func(findings []blocked.Finding) []blocked.Finding {
		cloned := slices.Clone(findings)
		slices.SortFunc(cloned, func(a, b blocked.Finding) int { return cmp.Compare(findingKey(&a), findingKey(&b)) })
		return cloned
	}
	got, want = sorted(got), sorted(want)
	if len(got) != len(want) {
		t.Fatalf("findings = %+v, want %+v", got, want)
	}
	for i := range got {
		same := got[i].Kind == want[i].Kind && got[i].Repository == want[i].Repository && got[i].Place == want[i].Place &&
			got[i].Name == want[i].Name && got[i].Link == want[i].Link && got[i].Who == want[i].Who && got[i].Since.Equal(want[i].Since)
		if !same {
			t.Errorf("finding %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func kindsOf(findings []blocked.Finding) []blocked.Kind {
	kinds := make([]blocked.Kind, 0, len(findings))
	for i := range findings {
		kinds = append(kinds, findings[i].Kind)
	}
	slices.Sort(kinds)
	return kinds
}

func requireKinds(t *testing.T, findings []blocked.Finding, want ...blocked.Kind) {
	t.Helper()
	slices.Sort(want)
	if got := kindsOf(findings); !slices.Equal(got, want) {
		t.Errorf("finding kinds = %q, want %q (findings: %+v)", got, want, findings)
	}
}

func pullFindingOf(kind blocked.Kind, p *pull, name, link string, since time.Time) blocked.Finding {
	return blocked.Finding{
		Kind: kind, Repository: testOwner + "/" + testRepo, Place: "#" + strconv.Itoa(p.number),
		Name: name, Link: link, Who: p.author, Since: since,
	}
}

func TestScanReportsARequiredCheckNoJobReports(t *testing.T) {
	p := newPull(12)
	p.committed = ago(5 * time.Hour)

	fake, result := scan(t, pullRepo(p, passed(1, "lint")))

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindMissingCheck, &p, "required", pullURL(12), ago(5*time.Hour)))
	if result.Scanned != 1 {
		t.Errorf("Scanned = %d, want 1", result.Scanned)
	}
	if got := fake.Count(repoPrefix + "/rules/branches/main"); got != 1 {
		t.Errorf("rules requested %d times, want 1", got)
	}
}

func TestScanWaitsOutTheGraceBeforeReportingAMissingCheck(t *testing.T) {
	cases := []struct {
		name      string
		committed time.Duration
		want      bool
	}{
		{"just pushed", 0, false},
		{"one second inside the grace", grace - time.Second, false},
		{"exactly the grace", grace, false},
		{"one second past the grace", grace + time.Second, true},
		{"days old", 72 * time.Hour, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPull(12)
			p.committed = ago(tc.committed)

			_, result := scan(t, pullRepo(p))

			if tc.want {
				requireFindings(t, result.Findings, pullFindingOf(blocked.KindMissingCheck, &p, "required", pullURL(12), ago(tc.committed)))
			} else {
				requireFindings(t, result.Findings)
			}
		})
	}
}

func TestScanIgnoresDraftPullRequestsAltogether(t *testing.T) {
	p := newPull(7)
	p.draft = true
	p.base = "dev"
	p.mergeable = "blocked"

	fake, result := scan(t, pullRepo(p))

	requireFindings(t, result.Findings)
	for _, request := range fake.Requests() {
		concerned := request.Query.Get("head_sha") == p.sha || strings.Contains(request.Path, "/git/commits/") ||
			strings.HasSuffix(request.Path, "/pulls/7")
		if concerned {
			t.Errorf("request %s %s concerns a draft pull request", request.Path, request.Query.Encode())
		}
	}
	if got := fake.Count(repoPrefix + "/rules/branches/dev"); got != 0 {
		t.Errorf("the rules of a draft's base requested %d times, want 0", got)
	}
}

func TestScanClassifiesEachRequiredCheckByTheJobThatReportsIt(t *testing.T) {
	old := ago(2 * time.Hour)
	cases := []struct {
		name string
		jobs []job
		want []blocked.Kind
	}{
		{"no job", nil, []blocked.Kind{blocked.KindMissingCheck}},
		{"only jobs of other names", []job{passed(1, "lint")}, []blocked.Kind{blocked.KindMissingCheck}},
		{"a name that differs in case", []job{passed(1, "Required")}, []blocked.Kind{blocked.KindMissingCheck}},
		{"success", []job{passed(1, "required")}, []blocked.Kind{blocked.KindBlockedByRule}},
		{"neutral", []job{jobOf(1, "required", "completed", "neutral", old)}, []blocked.Kind{blocked.KindBlockedByRule}},
		{"skipped", []job{jobOf(1, "required", "completed", "skipped", old)}, []blocked.Kind{blocked.KindBlockedByRule}},
		{"failure", []job{jobOf(1, "required", "completed", "failure", old)}, nil},
		{"cancelled", []job{jobOf(1, "required", "completed", "cancelled", old)}, nil},
		{"timed out", []job{jobOf(1, "required", "completed", "timed_out", old)}, nil},
		{"action required", []job{jobOf(1, "required", "completed", "action_required", old)}, nil},
		{"stale", []job{jobOf(1, "required", "completed", "stale", old)}, nil},
		{"completed without a conclusion", []job{jobOf(1, "required", "completed", "", old)}, nil},
		{"queued", []job{jobOf(1, "required", "queued", "", old)}, []blocked.Kind{blocked.KindStuckCheck}},
		{"in progress", []job{jobOf(1, "required", "in_progress", "", old)}, nil},
		{"waiting", []job{jobOf(1, "required", "waiting", "", old)}, []blocked.Kind{blocked.KindStuckCheck}},
		{"pending", []job{jobOf(1, "required", "pending", "", old)}, []blocked.Kind{blocked.KindStuckCheck}},
		{"requested", []job{jobOf(1, "required", "requested", "", old)}, []blocked.Kind{blocked.KindStuckCheck}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPull(12)
			p.mergeable = "blocked"

			_, result := scan(t, pullRepo(p, tc.jobs...))

			requireKinds(t, result.Findings, tc.want...)
		})
	}
}

func TestScanReportsAStuckCheckWithTheLinkOfItsJobAndItsOwnAge(t *testing.T) {
	p := newPull(12)
	p.committed = ago(10 * time.Minute)
	stuck := jobOf(31, "required", "queued", "", ago(3*time.Hour))

	_, result := scan(t, pullRepo(p, stuck))

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindStuckCheck, &p, "required", jobURL(1012, 31), ago(3*time.Hour)))
}

func TestScanWaitsOutTheGraceBeforeReportingAStuckCheck(t *testing.T) {
	cases := []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"just queued", 0, false},
		{"one second inside the grace", grace - time.Second, false},
		{"exactly the grace", grace, false},
		{"one second past the grace", grace + time.Second, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPull(12)

			fake, result := scan(t, pullRepo(p, jobOf(31, "required", "queued", "", ago(tc.age))))

			if tc.want {
				requireFindings(t, result.Findings, pullFindingOf(blocked.KindStuckCheck, &p, "required", jobURL(1012, 31), ago(tc.age)))
			} else {
				requireFindings(t, result.Findings)
			}
			if got := fake.Count(repoPrefix + "/git/commits/" + p.sha); got != 0 {
				t.Errorf("the head commit read %d times, want 0: a pending check needs no commit age", got)
			}
		})
	}
}

func TestScanDatesAStuckCheckFromItsStartWhenGitHubGaveNoCreationTime(t *testing.T) {
	p := newPull(12)
	stuck := job{id: 31, name: "required", status: "queued", started: ago(4 * time.Hour)}

	_, result := scan(t, pullRepo(p, stuck))

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindStuckCheck, &p, "required", jobURL(1012, 31), ago(4*time.Hour)))
}

func TestScanTheLatestJobOfACheckDecidesItsState(t *testing.T) {
	older, newer := ago(3*time.Hour), ago(2*time.Hour)
	cases := []struct {
		name string
		jobs []job
		want []blocked.Kind
	}{
		{
			"a later success replaces an earlier failure",
			[]job{jobOf(1, "required", "completed", "failure", older), jobOf(2, "required", "completed", "success", newer)},
			[]blocked.Kind{blocked.KindBlockedByRule},
		},
		{
			"a later failure replaces an earlier success",
			[]job{jobOf(1, "required", "completed", "success", older), jobOf(2, "required", "completed", "failure", newer)},
			nil,
		},
		{
			"a later success replaces an earlier job still queued",
			[]job{jobOf(1, "required", "queued", "", older), jobOf(2, "required", "completed", "success", newer)},
			[]blocked.Kind{blocked.KindBlockedByRule},
		},
		{
			"a later queued job replaces an earlier success",
			[]job{jobOf(1, "required", "completed", "success", older), jobOf(2, "required", "queued", "", newer)},
			[]blocked.Kind{blocked.KindStuckCheck},
		},
		{
			"the higher ID breaks a tie on creation time in favour of success",
			[]job{jobOf(1, "required", "completed", "failure", newer), jobOf(2, "required", "completed", "success", newer)},
			[]blocked.Kind{blocked.KindBlockedByRule},
		},
		{
			"the higher ID breaks a tie on creation time in favour of failure",
			[]job{jobOf(1, "required", "completed", "success", newer), jobOf(2, "required", "completed", "failure", newer)},
			nil,
		},
		{
			"creation time outranks ID",
			[]job{jobOf(9, "required", "completed", "failure", older), jobOf(2, "required", "completed", "success", newer)},
			[]blocked.Kind{blocked.KindBlockedByRule},
		},
	}
	for _, tc := range cases {
		for _, reversed := range []bool{false, true} {
			t.Run(tc.name+" listed reversed "+strconv.FormatBool(reversed), func(t *testing.T) {
				p := newPull(12)
				p.mergeable = "blocked"
				jobs := slices.Clone(tc.jobs)
				if reversed {
					slices.Reverse(jobs)
				}

				_, result := scan(t, pullRepo(p, jobs...))

				requireKinds(t, result.Findings, tc.want...)
			})
		}
	}
}

func TestScanReportsBlockedByARuleOnlyWhenEveryRequiredCheckPassedAndTheCommitIsPastTheGrace(t *testing.T) {
	cases := []struct {
		name      string
		mergeable string
		committed time.Duration
		want      bool
	}{
		{"blocked", "blocked", 2 * time.Hour, true},
		{"blocked one second past the grace", "blocked", grace + time.Second, true},
		{"blocked exactly at the grace", "blocked", grace, false},
		{"blocked and just pushed", "blocked", time.Minute, false},
		{"clean", "clean", 2 * time.Hour, false},
		{"unknown", "unknown", 2 * time.Hour, false},
		{"behind", "behind", 2 * time.Hour, false},
		{"dirty", "dirty", 2 * time.Hour, false},
		{"unstable", "unstable", 2 * time.Hour, false},
		{"has hooks", "has_hooks", 2 * time.Hour, false},
		{"absent", "", 2 * time.Hour, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPull(12)
			p.mergeable = tc.mergeable
			p.committed = ago(tc.committed)

			fake, result := scan(t, pullRepo(p, passed(1, "required")))

			if tc.want {
				requireFindings(t, result.Findings, pullFindingOf(blocked.KindBlockedByRule, &p, "", pullURL(12), ago(tc.committed)))
			} else {
				requireFindings(t, result.Findings)
			}
			if !tc.want && tc.committed <= grace && fake.Count(repoPrefix+"/pulls/12") != 0 {
				t.Errorf("the pull request read in full although its commit is inside the grace")
			}
		})
	}
}

func TestScanReportsAStuckCheckBesideAMissingOne(t *testing.T) {
	cases := []struct {
		name      string
		committed time.Duration
		want      []blocked.Kind
	}{
		{"commit past the grace", 2 * time.Hour, []blocked.Kind{blocked.KindStuckCheck, blocked.KindMissingCheck}},
		{"commit inside the grace", 10 * time.Minute, []blocked.Kind{blocked.KindStuckCheck}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPull(12)
			p.committed = ago(tc.committed)
			world := pullRepo(p, jobOf(31, "lint", "queued", "", ago(2*time.Hour)))
			world.rules = map[string][]string{"main": {"lint", "required"}}

			_, result := scan(t, world)

			requireKinds(t, result.Findings, tc.want...)
			for i := range result.Findings {
				switch result.Findings[i].Kind {
				case blocked.KindStuckCheck:
					if result.Findings[i].Name != "lint" {
						t.Errorf("stuck check named %q, want lint", result.Findings[i].Name)
					}
				case blocked.KindMissingCheck:
					if result.Findings[i].Name != "required" {
						t.Errorf("missing check named %q, want required", result.Findings[i].Name)
					}
				default:
				}
			}
		})
	}
}

func TestScanReportsOnlyTheMissingCheckBesideARedOne(t *testing.T) {
	p := newPull(12)
	p.mergeable = "blocked"
	world := pullRepo(p, jobOf(31, "lint", "completed", "failure", ago(2*time.Hour)))
	world.rules = map[string][]string{"main": {"lint", "required"}}

	_, result := scan(t, world)

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindMissingCheck, &p, "required", pullURL(12), p.committed))
}

func TestScanAssessesTheChecksTheRulesRequireBesideTheBaseline(t *testing.T) {
	p := newPull(12)
	p.mergeable = "blocked"
	world := pullRepo(p, passed(1, "required"), passed(2, "lint"))
	world.rules = map[string][]string{"main": {"lint", "required", "lint"}}

	_, result := scan(t, world)

	requireKinds(t, result.Findings, blocked.KindBlockedByRule)
}

func TestScanReadsTheRequiredChecksOncePerBaseBranch(t *testing.T) {
	first, second, release, draft := newPull(1), newPull(2), newPull(3), newPull(4)
	release.base = "release/1.0"
	draft.base = "dev"
	draft.draft = true
	world := repo{
		name:  testRepo,
		pulls: []pull{first, second, release, draft},
		rules: map[string][]string{"main": {"required"}, "release/1.0": {"required", "release-gate"}},
	}
	for _, p := range world.pulls {
		passing := []job{passed(int64(p.number), "required")}
		world.runs = append(world.runs, run{id: 1000 + int64(p.number), sha: p.sha, status: "in_progress", jobs: passing})
	}

	fake, result := scan(t, world)

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindMissingCheck, &release, "release-gate", pullURL(3), release.committed))
	for path, want := range map[string]int{
		repoPrefix + "/rules/branches/main":        1,
		repoPrefix + "/rules/branches/release/1.0": 1,
		repoPrefix + "/rules/branches/dev":         0,
	} {
		if got := fake.Count(path); got != want {
			t.Errorf("%s requested %d times, want %d", path, got, want)
		}
	}
}

func TestScanReportsAStuckRunOnlyPastTheGrace(t *testing.T) {
	cases := []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"just queued", 0, false},
		{"one second inside the grace", grace - time.Second, false},
		{"exactly the grace", grace, false},
		{"one second past the grace", grace + time.Second, true},
		{"a day old", 24 * time.Hour, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stuck := runOf(5, "queued")
			stuck.created = ago(tc.age)
			stuck.trigger = "trigger"

			_, result := scan(t, runRepo(stuck))

			want := blocked.Finding{
				Kind: blocked.KindStuckRun, Repository: testOwner + "/" + testRepo, Place: "feature", Name: "ci", Link: runURL(5),
				Who: "trigger", Since: ago(tc.age),
			}
			if tc.want {
				requireFindings(t, result.Findings, want)
			} else {
				requireFindings(t, result.Findings)
			}
		})
	}
}

func TestScanReportsARunWaitingToStartUnderEveryStatusThatMeansWaiting(t *testing.T) {
	for _, status := range []string{"queued", "waiting", "pending", "requested"} {
		t.Run(status, func(t *testing.T) {
			_, result := scan(t, runRepo(runOf(5, status)))

			requireKinds(t, result.Findings, blocked.KindStuckRun)
		})
	}
}

func TestScanReportsAnActionRequiredRunOnlyWhileAnOpenPullRequestHeadWaitsOnIt(t *testing.T) {
	month := 30 * 24 * time.Hour
	stuck := []blocked.Kind{blocked.KindStuckRun}
	cases := []struct {
		name     string
		draft    bool
		runSHA   string
		age      time.Duration
		withPull bool
		want     []blocked.Kind
	}{
		{name: "no pull request", runSHA: "sha-run-5", age: month},
		{name: "a pull request on another head", runSHA: "sha-elsewhere", age: month, withPull: true},
		{name: "an open pull request on its head", runSHA: "sha-12", age: month, withPull: true, want: stuck},
		{name: "a draft pull request on its head", runSHA: "sha-12", age: month, withPull: true, draft: true, want: stuck},
		{name: "an open pull request on its head inside the grace", runSHA: "sha-12", age: grace, withPull: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waiting := runOf(5, "action_required")
			waiting.sha, waiting.created = tc.runSHA, ago(tc.age)
			world := runRepo(waiting)
			if tc.withPull {
				p := newPull(12)
				p.draft = tc.draft
				world = pullRepo(p, passed(1, "required"))
				world.runs = append(world.runs, waiting)
			}

			_, result := scan(t, world)

			requireKinds(t, result.Findings, tc.want...)
		})
	}
}

func TestScanReportsAWaitingRunOnceWhenItsWaitingJobsAreAlreadyAStuckCheck(t *testing.T) {
	p := newPull(12)
	world := pullRepo(p, jobOf(31, "required", "queued", "", ago(2*time.Hour)))
	world.runs[0].status, world.runs[0].created = "queued", ago(2*time.Hour)

	_, result := scan(t, world)

	requireFindings(t, result.Findings, pullFindingOf(blocked.KindStuckCheck, &p, "required", jobURL(1012, 31), ago(2*time.Hour)))
}

func TestScanReportsAWaitingRunWhoseWaitingJobsAreNotRequiredChecksAsAStuckRun(t *testing.T) {
	p := newPull(12)
	world := pullRepo(p, jobOf(31, "lint", "queued", "", ago(2*time.Hour)))
	world.runs[0].status, world.runs[0].created = "queued", ago(2*time.Hour)
	world.runs = append(world.runs, run{id: 2000, name: "ci", sha: p.sha, status: "in_progress", jobs: []job{passed(2, "required")}})

	_, result := scan(t, world)

	requireFindings(t, result.Findings, blocked.Finding{
		Kind: blocked.KindStuckRun, Repository: testOwner + "/" + testRepo, Place: "", Name: "ci", Link: runURL(1012), Since: ago(2 * time.Hour),
	})
}

func TestScanDoesNotCallARunningCheckBlockedHoweverLongItRuns(t *testing.T) {
	p := newPull(12)
	p.mergeable = "blocked"

	fake, result := scan(t, pullRepo(p, jobOf(31, "required", "in_progress", "", ago(30*24*time.Hour))))

	requireFindings(t, result.Findings)
	if got := fake.Count(repoPrefix + "/pulls/12"); got != 0 {
		t.Errorf("the pull request read in full %d times, want 0: a running check settles nothing", got)
	}
}

func TestScanRequiresNothingOfAPullRequestIntoABranchNoRulesetGates(t *testing.T) {
	p := newPull(5)
	p.base = "dev"
	world := pullRepo(p)
	world.rules, world.runs = nil, nil

	fake, result := scan(t, world)

	requireFindings(t, result.Findings)
	if got := fake.Count(repoPrefix + "/rules/branches/dev"); got != 1 {
		t.Errorf("the rules of dev requested %d times, want 1", got)
	}
}

func TestScanDoesNotReportRunsThatAreRunningOrFinished(t *testing.T) {
	running := runOf(5, "in_progress")
	failed := runOf(6, "completed")
	failed.conclusion = "failure"
	succeeded := runOf(7, "completed")
	succeeded.conclusion = "success"

	_, result := scan(t, runRepo(running, failed, succeeded))

	requireFindings(t, result.Findings)
}

func TestScanNamesTheRunsActorFromTheTriggeringActorThenTheActor(t *testing.T) {
	cases := []struct{ name, trigger, actor, want string }{
		{"the triggering actor wins", "trigger", "original", "trigger"},
		{"the actor stands in for a missing triggering actor", "", "original", "original"},
		{"nobody is named when neither is known", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stuck := runOf(5, "queued")
			stuck.trigger, stuck.actor = tc.trigger, tc.actor

			_, result := scan(t, runRepo(stuck))

			if len(result.Findings) != 1 || result.Findings[0].Who != tc.want {
				t.Errorf("findings = %+v, want one with Who %q", result.Findings, tc.want)
			}
		})
	}
}

func TestScanReportsARunListedUnderSeveralStatusesOnce(t *testing.T) {
	both := runOf(5, "queued")
	both.listedUnder = []string{"queued", "pending", "waiting", "requested", "action_required"}
	other := runOf(6, "waiting")

	_, result := scan(t, runRepo(both, other))

	if len(result.Findings) != 2 {
		t.Fatalf("findings = %+v, want one per run", result.Findings)
	}
	links := []string{result.Findings[0].Link, result.Findings[1].Link}
	slices.Sort(links)
	if !slices.Equal(links, []string{runURL(5), runURL(6)}) {
		t.Errorf("links = %v, want runs 5 and 6 once each", links)
	}
}

func TestScanReportsAWorkflowThatNeverStartedOnlyInsideTheLookback(t *testing.T) {
	cases := []struct {
		name       string
		conclusion string
		age        time.Duration
		want       bool
	}{
		{"just now", "startup_failure", 0, true},
		{"inside the lookback", "startup_failure", lookback - time.Hour, true},
		{"exactly at the edge of the lookback", "startup_failure", lookback, true},
		{"one second outside the lookback", "startup_failure", lookback + time.Second, false},
		{"long ago", "startup_failure", 30 * 24 * time.Hour, false},
		{"a failure inside the lookback is red, not blocked", "failure", time.Hour, false},
		{"a success inside the lookback", "success", time.Hour, false},
		{"a cancelled run inside the lookback", "cancelled", time.Hour, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startup := runOf(5, "completed")
			startup.conclusion = tc.conclusion
			startup.created = ago(tc.age)
			startup.actor = "pusher"

			fake, result := scan(t, runRepo(startup))

			want := blocked.Finding{
				Kind: blocked.KindNeverStarted, Repository: testOwner + "/" + testRepo, Place: "feature", Name: "ci", Link: runURL(5),
				Who: "pusher", Since: ago(tc.age),
			}
			if tc.want {
				requireFindings(t, result.Findings, want)
			} else {
				requireFindings(t, result.Findings)
			}
			var asked []url.Values
			for _, query := range fake.QueriesOf(runsPath) {
				if query.Get("status") == "completed" {
					asked = append(asked, query)
				}
			}
			wantCreated := ">=" + ago(lookback).Format(time.RFC3339)
			if len(asked) != 1 || asked[0].Get("created") != wantCreated {
				t.Errorf("completed-run queries = %v, want one asking for created %s", asked, wantCreated)
			}
		})
	}
}

func TestScanAsksForEachWaitingStatusAndThenForTheCompletedRunsOfTheLookback(t *testing.T) {
	fake, _ := scan(t, runRepo())

	queries := fake.QueriesOf(runsPath)
	statuses := make([]string, 0, len(queries))
	for _, query := range queries {
		statuses = append(statuses, query.Get("status"))
	}
	want := []string{"queued", "waiting", "pending", "requested", "action_required", "completed"}
	if !slices.Equal(statuses, want) {
		t.Errorf("statuses asked for = %v, want %v", statuses, want)
	}
}

func TestScanSkipsForksAndArchivedRepositoriesAndCountsTheRest(t *testing.T) {
	forked := runRepo(runOf(5, "queued"))
	forked.name, forked.fork = "forked", true
	archived := runRepo(runOf(6, "queued"))
	archived.name, archived.archived = "old", true
	live := runRepo(runOf(7, "queued"))
	other := runRepo()
	other.name = "other"

	fake, result := scan(t, forked, archived, live, other)

	if result.Scanned != 2 {
		t.Errorf("Scanned = %d, want 2", result.Scanned)
	}
	requireKinds(t, result.Findings, blocked.KindStuckRun)
	for _, name := range []string{"forked", "old"} {
		if got := fake.Count("/repos/" + testOwner + "/" + name + "/actions/runs"); got != 0 {
			t.Errorf("runs of %s requested %d times, want 0", name, got)
		}
	}
}

func TestScanCombinesTheFindingsOfEveryRepository(t *testing.T) {
	first := runRepo(runOf(5, "queued"))
	first.name = "first"
	p := newPull(12)
	second := pullRepo(p)
	second.name = "second"

	_, result := scan(t, first, second)

	if result.Scanned != 2 {
		t.Errorf("Scanned = %d, want 2", result.Scanned)
	}
	repositories := make([]string, 0, len(result.Findings))
	for i := range result.Findings {
		repositories = append(repositories, result.Findings[i].Repository)
	}
	slices.Sort(repositories)
	if want := []string{testOwner + "/first", testOwner + "/second"}; !slices.Equal(repositories, want) {
		t.Errorf("finding repositories = %v, want %v", repositories, want)
	}
}

func TestScanOfAnUnknownOwnerFails(t *testing.T) {
	routes := map[string]handler{"/users/" + testOwner: respond(http.StatusNotFound, nil, `{"message":"Not Found"}`)}

	_, result, err := scanRoutes(t, defaultOptions(), routes)

	if !errors.Is(err, github.ErrOwnerNotFound) {
		t.Fatalf("err = %v, want %v", err, github.ErrOwnerNotFound)
	}
	if len(result.Findings) != 0 || result.Scanned != 0 {
		t.Errorf("result = %+v, want the zero result", result)
	}
}

type refusalTarget struct {
	name       string
	permission string
	path       string
}

func refusalTargets() []refusalTarget {
	return []refusalTarget{
		{"runs", "Actions", runsPath},
		{"open pull requests", "Pull requests", pullsPath},
		{"rules", "Metadata", repoPrefix + "/rules/branches/main"},
		{"jobs of the head", "Actions", runsPath + "/1012/jobs"},
		{"head commit", "Contents", repoPrefix + "/git/commits/sha-12"},
		{"pull request in full", "Pull requests", pullsPath + "/12"},
	}
}

func refusedWorld(t *testing.T, path string, refusal handler) (blocked.Result, error) {
	t.Helper()
	p := newPull(12)
	p.mergeable = "blocked"
	routes := routesOf(pullRepo(p, passed(1, "required")))
	routes[path] = refusal
	_, result, err := scanRoutes(t, defaultOptions(), routes)
	return result, err
}

func TestScanNamesThePermissionAMissingOneRefusesAtAndReportsNoFinding(t *testing.T) {
	for _, target := range refusalTargets() {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(target.name+" "+strconv.Itoa(status), func(t *testing.T) {
				result, err := refusedWorld(t, target.path, respond(status, nil, `{"message":"Resource not accessible"}`))

				if !errors.Is(err, github.ErrPermission) {
					t.Fatalf("err = %v, want %v", err, github.ErrPermission)
				}
				if want := "(" + target.permission + ": read)"; !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to name %s", err, want)
				}
				if len(result.Findings) != 0 || result.Scanned != 0 {
					t.Errorf("result = %+v, want the zero result alongside an error", result)
				}
				if strings.Contains(err.Error(), testToken) {
					t.Errorf("err = %q leaks the token", err)
				}
			})
		}
	}
}

func TestScanDoesNotBlameAPermissionForASpentRateLimit(t *testing.T) {
	limited := respond(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"rate limit"}`)
	for _, target := range refusalTargets() {
		t.Run(target.name, func(t *testing.T) {
			_, err := refusedWorld(t, target.path, limited)

			if !errors.Is(err, github.ErrStatus) || errors.Is(err, github.ErrPermission) || strings.Contains(err.Error(), ": read)") {
				t.Errorf("err = %v, want a plain 403 without permission wording", err)
			}
		})
	}
}
