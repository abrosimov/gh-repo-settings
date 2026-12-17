//go:build unit

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testToken = "s3cr3t-token-value"
	testOwner = "abrosimov"
	testRepo  = "proj"

	tableHeader = "| Kind | Repository | Where | Who | Since |\n|---|---|---|---|---|\n"
)

// now is the clock the command reads through its environment; every run age here is an offset from it.
var now = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

var errWriteRefused = errors.New("write refused")

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errWriteRefused }

type request struct {
	path          string
	authorization string
}

type handler func(w http.ResponseWriter, r *http.Request)

type fakeGitHub struct {
	t        *testing.T
	routes   map[string]handler
	requests []request
	mu       sync.Mutex
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, request{path: r.URL.EscapedPath(), authorization: r.Header.Get("Authorization")})
	route := f.routes[r.URL.EscapedPath()]
	f.mu.Unlock()
	if route == nil {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	route(w, r)
}

func (f *fakeGitHub) Requests() []request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]request(nil), f.requests...)
}

func (f *fakeGitHub) Count(path string) int {
	count := 0
	for _, r := range f.Requests() {
		if r.path == path {
			count++
		}
	}
	return count
}

type harness struct {
	env    *environment
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	github *fakeGitHub
}

func newHarness(t *testing.T, token string, routes map[string]handler) *harness {
	t.Helper()
	github := &fakeGitHub{t: t, routes: routes}
	server := httptest.NewServer(github)
	t.Cleanup(server.Close)
	h := &harness{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, github: github}
	h.env = &environment{
		stdout: h.stdout,
		stderr: h.stderr,
		getenv: func(key string) string {
			if key == "GITHUB_TOKEN" {
				return token
			}
			return ""
		},
		now:        func() time.Time { return now },
		httpClient: server.Client(),
		backoff:    func(int) time.Duration { return 0 },
		endpoint:   server.URL,
	}
	return h
}

func (h *harness) run(args ...string) int {
	return run(context.Background(), args, h.env)
}

func respondWith(status int, headers map[string]string, body string) handler {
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

func respondJSON(value any) handler {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			return
		}
	}
}

// ownerWorld is an organisation whose repositories each have the given runs: queued ones that wait to start,
// and runs that finished with a startup failure. Ages are measured back from now.
type ownerWorld struct {
	owner   string
	repos   []string
	queued  []time.Duration
	startup []time.Duration
}

func runBody(owner, repo string, id int, status, conclusion string, age time.Duration) map[string]any {
	body := map[string]any{
		"id":               id,
		"name":             "ci",
		"head_branch":      "feature",
		"html_url":         "https://github.com/" + owner + "/" + repo + "/actions/runs/" + strconv.Itoa(id),
		"status":           status,
		"conclusion":       nil,
		"created_at":       now.Add(-age).Format(time.RFC3339),
		"triggering_actor": map[string]any{"login": "trigger", "type": "User"},
	}
	if conclusion != "" {
		body["conclusion"] = conclusion
	}
	return body
}

func (w ownerWorld) runs(repo, status string) []map[string]any {
	runs := []map[string]any{}
	switch status {
	case "queued":
		for i, age := range w.queued {
			runs = append(runs, runBody(w.owner, repo, i+1, "queued", "", age))
		}
	case "completed":
		for i, age := range w.startup {
			runs = append(runs, runBody(w.owner, repo, 100+i, "completed", "startup_failure", age))
		}
	default:
	}
	return runs
}

func (w ownerWorld) routes() map[string]handler {
	routes := map[string]handler{usersPath(w.owner): respondJSON(map[string]any{"login": w.owner, "type": "Organization"})}
	listed := make([]map[string]any, 0, len(w.repos))
	for _, repo := range w.repos {
		listed = append(listed, map[string]any{
			"name": repo, "owner": map[string]any{"login": w.owner, "type": "Organization"}, "default_branch": "main",
		})
		prefix := "/repos/" + w.owner + "/" + repo
		routes[prefix+"/actions/runs"] = func(rw http.ResponseWriter, r *http.Request) {
			respondJSON(map[string]any{"workflow_runs": w.runs(repo, r.URL.Query().Get("status"))})(rw, r)
		}
		routes[prefix+"/pulls"] = respondJSON([]map[string]any{})
	}
	routes["/orgs/"+w.owner+"/repos"] = respondJSON(listed)
	return routes
}

func usersPath(owner string) string { return "/users/" + owner }

func worlds(all ...ownerWorld) map[string]handler {
	routes := map[string]handler{}
	for _, w := range all {
		maps.Copy(routes, w.routes())
	}
	return routes
}

func quietWorld() map[string]handler {
	return worlds(ownerWorld{owner: testOwner, repos: []string{testRepo}})
}

func stuckWorld(owner string) ownerWorld {
	return ownerWorld{owner: owner, repos: []string{testRepo}, queued: []time.Duration{2 * time.Hour}}
}

func TestRunWithNothingBlockedExitsZeroAndSaysSoOnStdout(t *testing.T) {
	h := newHarness(t, testToken, quietWorld())

	code := h.run("--owner", testOwner)

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if got, want := h.stdout.String(), "No blocked pipelines\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories scanned, 0 blocked pipeline(s)\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunWithABlockedPipelineExitsOneAndPrintsTheTableOnStdoutOnly(t *testing.T) {
	h := newHarness(t, testToken, worlds(stuckWorld(testOwner)))

	code := h.run("--owner", testOwner)

	if code != 1 {
		t.Errorf("exit code = %d, want 1; stderr: %s", code, h.stderr)
	}
	want := tableHeader +
		"| stuck run | abrosimov/proj | [feature · ci](https://github.com/abrosimov/proj/actions/runs/1) | trigger | 2h 0m |\n"
	if got := h.stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories scanned, 1 blocked pipeline(s)\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunCombinesTheFindingsOfSeveralOwnersIntoOneTable(t *testing.T) {
	h := newHarness(t, testToken, worlds(stuckWorld("zeta"), stuckWorld("alpha")))

	code := h.run("--owner", "zeta", "--owner", "alpha")

	if code != 1 {
		t.Errorf("exit code = %d, want 1; stderr: %s", code, h.stderr)
	}
	out := h.stdout.String()
	if strings.Count(out, tableHeader) != 1 || strings.Count(out, "\n") != 4 {
		t.Fatalf("stdout = %q, want one table with two rows", out)
	}
	if alpha, zeta := strings.Index(out, "alpha/proj"), strings.Index(out, "zeta/proj"); alpha < 0 || zeta < 0 || alpha > zeta {
		t.Errorf("stdout = %q, want both owners' rows, ordered by repository", out)
	}
	if got, want := h.stderr.String(), "zeta, alpha: 2 repositories scanned, 2 blocked pipeline(s)\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunScansAnOwnerNamedTwiceOnce(t *testing.T) {
	h := newHarness(t, testToken, quietWorld())

	code := h.run("--owner", testOwner, "--owner", "Abrosimov", "-owner=ABROSIMOV")

	if code != 0 {
		t.Errorf("exit code = %d, want 0; stderr: %s", code, h.stderr)
	}
	if got := h.github.Count(usersPath(testOwner)); got != 1 {
		t.Errorf("the owner was looked up %d times, want 1", got)
	}
	if got, want := h.stderr.String(), "abrosimov: 1 repositories scanned, 0 blocked pipeline(s)\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
}

func TestRunAnOwnerThatCannotBeReadFailsTheWholeRunWithoutAPartialReport(t *testing.T) {
	routes := worlds(stuckWorld("good"))
	routes[usersPath("missing")] = respondWith(http.StatusNotFound, nil, `{"message":"Not Found"}`)
	h := newHarness(t, testToken, routes)

	code := h.run("--owner", "good", "--owner", "missing")

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty: no partial report", h.stdout)
	}
	if !strings.HasPrefix(h.stderr.String(), "blocked-pipelines: ") || !strings.Contains(h.stderr.String(), "no GitHub user or organisation") {
		t.Errorf("stderr = %q, want a blocked-pipelines message about the missing owner", h.stderr)
	}
}

func TestRunMeasuresTheGraceFromTheFlag(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"the default of an hour", nil, 1},
		{"three hours", []string{"--grace", "3h"}, 0},
		{"none at all", []string{"--grace", "0"}, 1},
		{"a minute inside the age", []string{"--grace=119m"}, 1},
		{"exactly the age", []string{"-grace", "2h"}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken, worlds(stuckWorld(testOwner)))

			code := h.run(append([]string{"--owner", testOwner}, tc.args...)...)

			if code != tc.want {
				t.Errorf("exit code = %d, want %d; stderr: %s", code, tc.want, h.stderr)
			}
		})
	}
}

func TestRunMeasuresTheLookbackFromTheFlag(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"the default of a day", nil, 1},
		{"an hour", []string{"--lookback", "1h"}, 0},
		{"a minute inside the age", []string{"--lookback=121m"}, 1},
		{"exactly the age", []string{"-lookback", "2h"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			world := ownerWorld{owner: testOwner, repos: []string{testRepo}, startup: []time.Duration{2 * time.Hour}}
			h := newHarness(t, testToken, worlds(world))

			code := h.run(append([]string{"--owner", testOwner}, tc.args...)...)

			if code != tc.want {
				t.Errorf("exit code = %d, want %d; stdout: %s stderr: %s", code, tc.want, h.stdout, h.stderr)
			}
			if tc.want == 1 && !strings.Contains(h.stdout.String(), "workflow never started") {
				t.Errorf("stdout = %q, want a workflow that never started", h.stdout)
			}
		})
	}
}

func TestRunRejectsBadArgumentsWithExitTwoBeforeCallingGitHub(t *testing.T) {
	cases := []struct {
		name string
		want string
		args []string
	}{
		{"no owner", "name at least one owner with --owner", nil},
		{"an empty owner", "an owner cannot be empty", []string{"--owner", ""}},
		{"a negative grace", "--grace cannot be negative", []string{"--owner", "x", "--grace", "-1s"}},
		{"a zero lookback", "--lookback must be positive", []string{"--owner", "x", "--lookback", "0"}},
		{"a negative lookback", "--lookback must be positive", []string{"--owner", "x", "--lookback", "-1h"}},
		{"a grace that is not a duration", "invalid value", []string{"--owner", "x", "--grace", "soon"}},
		{"a lookback that is not a duration", "invalid value", []string{"--owner", "x", "--lookback", "24"}},
		{"a positional argument", "Usage: blocked-pipelines", []string{"--owner", "x", "extra"}},
		{"an unknown flag", "Usage: blocked-pipelines", []string{"--owner", "x", "--bogus"}},
		{"an owner flag without a value", "flag needs an argument", []string{"--owner"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, testToken, nil)

			code := h.run(tc.args...)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			if !strings.Contains(h.stderr.String(), tc.want) {
				t.Errorf("stderr = %q, want it to contain %q", h.stderr, tc.want)
			}
			if got := len(h.github.Requests()); got != 0 {
				t.Errorf("got %d requests, want 0", got)
			}
		})
	}
}

func TestRunWithoutTokenExitsTwoBeforeCallingGitHub(t *testing.T) {
	h := newHarness(t, "", nil)

	code := h.run("--owner", testOwner)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", h.stdout)
	}
	if want := "GITHUB_TOKEN is not set: export a token"; !strings.Contains(h.stderr.String(), want) {
		t.Errorf("stderr = %q, want it to contain %q", h.stderr, want)
	}
	if got := len(h.github.Requests()); got != 0 {
		t.Errorf("got %d requests without a token, want 0", got)
	}
}

func TestRunHelpExitsZeroWithUsageOnStderr(t *testing.T) {
	for _, flag := range []string{"-h", "--help", "-help"} {
		t.Run(flag, func(t *testing.T) {
			h := newHarness(t, "", nil)

			code := h.run(flag)

			if code != 0 {
				t.Errorf("exit code = %d, want 0", code)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			stderr := h.stderr.String()
			for _, want := range []string{"Usage: blocked-pipelines", "-owner", "-grace", "-lookback"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want usage mentioning %q", stderr, want)
				}
			}
			if got := len(h.github.Requests()); got != 0 {
				t.Errorf("got %d requests, want 0", got)
			}
		})
	}
}

func TestRunSendsTheTokenAsABearerOnEveryRequestAndNeverPrintsIt(t *testing.T) {
	h := newHarness(t, testToken, worlds(stuckWorld(testOwner)))

	h.run("--owner", testOwner)

	requests := h.github.Requests()
	if len(requests) == 0 {
		t.Fatal("no requests were made")
	}
	for i, r := range requests {
		if want := "Bearer " + testToken; r.authorization != want {
			t.Errorf("request %d (%s) Authorization = %q, want %q", i, r.path, r.authorization, want)
		}
	}
	if strings.Contains(h.stdout.String(), testToken) || strings.Contains(h.stderr.String(), testToken) {
		t.Errorf("output leaks the token: stdout %q, stderr %q", h.stdout, h.stderr)
	}
}

func TestRunGitHubFailuresExitTwoNamingThePermissionAndPrintNothingOnStdout(t *testing.T) {
	prefix := "/repos/" + testOwner + "/" + testRepo
	cases := []struct {
		name       string
		path       string
		permission string
		status     int
	}{
		{"runs refused", prefix + "/actions/runs", "(Actions: read)", http.StatusForbidden},
		{"runs not found", prefix + "/actions/runs", "(Actions: read)", http.StatusNotFound},
		{"open pull requests refused", prefix + "/pulls", "(Pull requests: read)", http.StatusForbidden},
		{"open pull requests not found", prefix + "/pulls", "(Pull requests: read)", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := worlds(stuckWorld(testOwner))
			routes[tc.path] = respondWith(tc.status, nil, `{"message":"Resource not accessible by personal access token"}`)
			h := newHarness(t, testToken, routes)

			code := h.run("--owner", testOwner)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if h.stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty", h.stdout)
			}
			stderr := h.stderr.String()
			if !strings.HasPrefix(stderr, "blocked-pipelines: ") || !strings.Contains(stderr, tc.permission) {
				t.Errorf("stderr = %q, want a blocked-pipelines message naming %s", stderr, tc.permission)
			}
			if strings.Contains(stderr, testToken) {
				t.Errorf("stderr = %q leaks the token", stderr)
			}
		})
	}
}

func TestRunDoesNotBlameAPermissionForASpentRateLimit(t *testing.T) {
	routes := worlds(stuckWorld(testOwner))
	routes["/repos/"+testOwner+"/"+testRepo+"/actions/runs"] = respondWith(
		http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"API rate limit exceeded"}`)
	h := newHarness(t, testToken, routes)

	code := h.run("--owner", testOwner)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stderr := h.stderr.String(); strings.Contains(stderr, ": read)") || !strings.Contains(stderr, "403") {
		t.Errorf("stderr = %q, want the 403 without permission wording", stderr)
	}
}

func TestRunWithUnreachableGitHubExitsTwoWithoutLeakingTheToken(t *testing.T) {
	h := newHarness(t, testToken, nil)
	h.env.endpoint = "http://127.0.0.1:1"

	code := h.run("--owner", testOwner)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if h.stdout.Len() != 0 || strings.Contains(h.stderr.String(), testToken) {
		t.Errorf("stdout = %q, stderr = %q; want empty stdout and no token", h.stdout, h.stderr)
	}
}

func TestRunWithCancelledContextExitsTwo(t *testing.T) {
	h := newHarness(t, testToken, quietWorld())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	code := run(ctx, []string{"--owner", testOwner}, h.env)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if h.stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", h.stdout)
	}
}

func TestRunExitsTwoWhenTheReportCannotBeWritten(t *testing.T) {
	for name, routes := range map[string]map[string]handler{
		"nothing blocked":   quietWorld(),
		"something blocked": worlds(stuckWorld(testOwner)),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, testToken, routes)
			h.env.stdout = refusingWriter{}

			code := h.run("--owner", testOwner)

			if code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if !strings.Contains(h.stderr.String(), "writing the report") {
				t.Errorf("stderr = %q, want it to report the failed write", h.stderr)
			}
		})
	}
}

func TestRunExitsTwoWhenTheSummaryCannotBeWritten(t *testing.T) {
	for name, routes := range map[string]map[string]handler{
		"nothing blocked":   quietWorld(),
		"something blocked": worlds(stuckWorld(testOwner)),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, testToken, routes)
			h.env.stderr = refusingWriter{}

			if code := h.run("--owner", testOwner); code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
		})
	}
}
