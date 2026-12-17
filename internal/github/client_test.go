//go:build unit

package github_test

import (
	"context"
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
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	testToken = "test-token-value"

	maxResponseBytes = 32 << 20
	maxExcerptBytes  = 512

	thingPath      = "/things/1"
	otherThingPath = "/things/2"
	thingsPath     = "/things"

	thingOperation = "reading thing 1"
	thingsListing  = "listing things"

	unreachableBaseURL = "https://api.example.test"
)

var (
	errTransport = errors.New("transport broke")
	errBodyRead  = errors.New("body read broke")
	errBodyClose = errors.New("body close broke")
)

type thing struct {
	Name string `json:"name"`
}

type recordedRequest struct {
	Header http.Header
	Query  url.Values
	Method string
	Path   string
}

type handler func(attempt int, w http.ResponseWriter, r *http.Request)

type fakeGitHub struct {
	t        *testing.T
	routes   map[string]handler
	attempts map[string]int
	requests []recordedRequest
	backoffs []int
	mu       sync.Mutex
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.EscapedPath()
	f.mu.Lock()
	f.requests = append(f.requests, recordedRequest{Header: r.Header.Clone(), Query: r.URL.Query(), Method: r.Method, Path: path})
	f.attempts[path]++
	attempt := f.attempts[path]
	route := f.routes[path]
	f.mu.Unlock()
	if route == nil {
		f.t.Errorf("unexpected request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusTeapot)
		return
	}
	route(attempt, w, r)
}

func (f *fakeGitHub) Requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.requests)
}

func (f *fakeGitHub) Paths() []string {
	requests := f.Requests()
	paths := make([]string, 0, len(requests))
	for _, request := range requests {
		paths = append(paths, request.Path)
	}
	return paths
}

func (f *fakeGitHub) Count(path string) int {
	count := 0
	for _, requested := range f.Paths() {
		if requested == path {
			count++
		}
	}
	return count
}

func (f *fakeGitHub) Backoffs() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.backoffs)
}

func (f *fakeGitHub) Backoff(retry int) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.backoffs = append(f.backoffs, retry)
	return 0
}

func startFakeGitHub(t *testing.T, routes map[string]handler) (*fakeGitHub, *httptest.Server) {
	t.Helper()
	fake := &fakeGitHub{t: t, routes: routes, attempts: map[string]int{}}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return fake, server
}

func newFakeGitHub(t *testing.T, routes map[string]handler) (*github.Client, *fakeGitHub) {
	t.Helper()
	fake, server := startFakeGitHub(t, routes)
	return github.NewClient(server.Client(), server.URL, testToken, fake.Backoff), fake
}

func serverURL(r *http.Request) string {
	return "http://" + r.Host
}

func writeJSON(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		return
	}
}

func respond(status int, body string) handler {
	return func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		if _, err := io.WriteString(w, body); err != nil {
			return
		}
	}
}

func respondWithHeaders(status int, headers map[string]string, body string) handler {
	return func(_ int, w http.ResponseWriter, _ *http.Request) {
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
	return func(_ int, w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, value)
	}
}

func sequence(handlers ...handler) handler {
	return func(attempt int, w http.ResponseWriter, r *http.Request) {
		handlers[min(attempt, len(handlers))-1](attempt, w, r)
	}
}

func failThenServe(failures, status int, next handler) handler {
	return func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt <= failures {
			respond(status, "bad gateway")(attempt, w, r)
			return
		}
		next(attempt-failures, w, r)
	}
}

func dropConnection(_ int, w http.ResponseWriter, _ *http.Request) {
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	if err := conn.Close(); err != nil {
		return
	}
}

func blockUntilAbandoned(_ int, _ http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
}

func requireFailure(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("err = %q leaks the token", err)
	}
}

func requirePaths(t *testing.T, fake *fakeGitHub, want ...string) {
	t.Helper()
	if got := fake.Paths(); !slices.Equal(got, want) {
		t.Errorf("requested paths = %v, want %v", got, want)
	}
}

func requireBackoffs(t *testing.T, fake *fakeGitHub, want ...int) {
	t.Helper()
	if got := fake.Backoffs(); !slices.Equal(got, want) {
		t.Errorf("Backoff called with %v, want %v", got, want)
	}
}

func requireAuthorisedGets(t *testing.T, requests []recordedRequest) {
	t.Helper()
	want := map[string]string{
		"Authorization":        "Bearer " + testToken,
		"Accept":               "application/vnd.github+json",
		"X-GitHub-Api-Version": "2022-11-28",
	}
	for i, request := range requests {
		if request.Method != http.MethodGet {
			t.Errorf("request %d (%s) method = %s, want GET", i, request.Path, request.Method)
		}
		for name, value := range want {
			if got := request.Header.Get(name); got != value {
				t.Errorf("request %d (%s) %s = %q, want %q", i, request.Path, name, got, value)
			}
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type faultyBody struct {
	reader   io.Reader
	closeErr error
}

func (b *faultyBody) Read(p []byte) (int, error) { return b.reader.Read(p) }

func (b *faultyBody) Close() error { return b.closeErr }

func staticResponse(r *http.Request, status int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: body, Request: r}
}

type transportFault struct {
	do   func(r *http.Request) (*http.Response, error)
	want error
	name string
}

func transportFaults() []transportFault {
	return []transportFault{
		{
			name: "the request fails",
			want: errTransport,
			do:   func(*http.Request) (*http.Response, error) { return nil, errTransport },
		},
		{
			name: "the body cannot be read",
			want: errBodyRead,
			do: func(r *http.Request) (*http.Response, error) {
				body := &faultyBody{reader: io.MultiReader(strings.NewReader(`{"name":`), iotest.ErrReader(errBodyRead))}
				return staticResponse(r, http.StatusOK, body), nil
			},
		},
		{
			name: "the body cannot be closed",
			want: errBodyClose,
			do: func(r *http.Request) (*http.Response, error) {
				body := &faultyBody{reader: strings.NewReader(`{"name":"gizmo"}`), closeErr: errBodyClose}
				return staticResponse(r, http.StatusOK, body), nil
			},
		},
	}
}

func newFaultyClient(server *httptest.Server, fault transportFault, failures int) (*http.Client, *atomic.Int32) {
	var calls atomic.Int32
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if int(calls.Add(1)) <= failures {
			return fault.do(r)
		}
		return server.Client().Transport.RoundTrip(r)
	})
	return &http.Client{Transport: transport}, &calls
}

func newFreshConnectionClient() *http.Client {
	return &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
}

func isSyntaxError(err error) bool {
	_, ok := errors.AsType[*json.SyntaxError](err)
	return ok
}

func isTypeError(err error) bool {
	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

func getThing(t *testing.T, client *github.Client) (thing, error) {
	t.Helper()
	return github.Get[thing](t.Context(), client, thingPath, thingOperation)
}

func listThings(t *testing.T, client *github.Client) ([]thing, error) {
	t.Helper()
	return github.List[thing](t.Context(), client, thingsPath, "things")
}

func thingRoutes() map[string]handler {
	return map[string]handler{thingPath: respondJSON(thing{Name: "gizmo"})}
}

func requireGizmo(t *testing.T, got thing, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Name != "gizmo" {
		t.Errorf("thing = %+v, want gizmo", got)
	}
}

func TestGetDecodesA200AndSendsAnAuthorisedGet(t *testing.T) {
	client, fake := newFakeGitHub(t, thingRoutes())

	got, err := getThing(t, client)

	requireGizmo(t, got, err)
	requirePaths(t, fake, thingPath)
	requireAuthorisedGets(t, fake.Requests())
}

func TestNewClientTrimsATrailingSlashFromTheBaseURL(t *testing.T) {
	fake, server := startFakeGitHub(t, thingRoutes())
	client := github.NewClient(server.Client(), server.URL+"/", testToken, fake.Backoff)

	got, err := getThing(t, client)

	requireGizmo(t, got, err)
	requirePaths(t, fake, thingPath)
}

func TestGetReportsEveryStatusOtherThan200AsAStatusError(t *testing.T) {
	statuses := []int{
		http.StatusCreated, http.StatusAccepted, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusInternalServerError,
	}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			routes := map[string]handler{thingPath: respond(status, `{"name":"gizmo"}`)}
			client, fake := newFakeGitHub(t, routes)

			got, err := getThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			statusErr, ok := errors.AsType[*github.StatusError](err)
			if !ok || statusErr.Status != status {
				t.Fatalf("err = %v, want a *StatusError with status %d", err, status)
			}
			if got != (thing{}) {
				t.Errorf("thing = %+v, want the zero value alongside an error", got)
			}
			want := thingOperation + ": " + github.ErrStatus.Error() + ": " + strconv.Itoa(status) + ` {"name":"gizmo"}`
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			if github.StatusOf(err) != status {
				t.Errorf("StatusOf = %d, want %d", github.StatusOf(err), status)
			}
			requireBackoffs(t, fake)
		})
	}
}

func TestStatusErrorKeepsTheResponseHeaders(t *testing.T) {
	routes := map[string]handler{thingPath: respondWithHeaders(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, "limit")}
	client, _ := newFakeGitHub(t, routes)

	_, err := getThing(t, client)

	statusErr, ok := errors.AsType[*github.StatusError](err)
	if !ok {
		t.Fatalf("err = %v, want a *StatusError", err)
	}
	if got := statusErr.Header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Errorf("X-RateLimit-Remaining = %q, want 0", got)
	}
	if statusErr.Body != "limit" {
		t.Errorf("Body = %q, want limit", statusErr.Body)
	}
}

func TestStatusErrorPermissionDenied(t *testing.T) {
	cases := []struct {
		header http.Header
		name   string
		status int
		want   bool
	}{
		{name: "not found", status: http.StatusNotFound, want: true},
		{name: "forbidden", status: http.StatusForbidden, header: http.Header{}, want: true},
		{name: "forbidden with no header map", status: http.StatusForbidden, want: true},
		{name: "forbidden with quota left", status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"4999"}}, want: true},
		{name: "forbidden with the rate limit spent", status: http.StatusForbidden, header: http.Header{"X-Ratelimit-Remaining": {"0"}}},
		{name: "forbidden with Retry-After", status: http.StatusForbidden, header: http.Header{"Retry-After": {"60"}}},
		{name: "not found with the limit spent", status: http.StatusNotFound, header: http.Header{"X-Ratelimit-Remaining": {"0"}}, want: true},
		{name: "unauthorised", status: http.StatusUnauthorized},
		{name: "too many requests", status: http.StatusTooManyRequests},
		{name: "server error", status: http.StatusInternalServerError},
		{name: "conflict", status: http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			statusErr := &github.StatusError{Status: tc.status, Header: tc.header}

			if got := statusErr.PermissionDenied(); got != tc.want {
				t.Errorf("PermissionDenied() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestRequirePermission(t *testing.T) {
	denied := &github.StatusError{Status: http.StatusNotFound, Body: "Not Found"}
	rateLimited := &github.StatusError{Status: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}}
	unrelated := errors.New("disk on fire")

	t.Run("nil stays nil", func(t *testing.T) {
		if err := github.RequirePermission(nil, github.PermissionActions); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})

	t.Run("a refusal names the permission and stays a status error", func(t *testing.T) {
		wrapped := errors.Join(errors.New("context"), denied)

		err := github.RequirePermission(wrapped, github.PermissionActions)

		requireFailure(t, err, github.ErrPermission)
		if !errors.Is(err, github.ErrStatus) || github.StatusOf(err) != http.StatusNotFound {
			t.Errorf("err = %v, want the status error kept in the chain", err)
		}
		if !strings.Contains(err.Error(), "(Actions: read)") {
			t.Errorf("err = %q, want it to name the permission as (Actions: read)", err)
		}
	})

	t.Run("a spent rate limit is not a missing permission", func(t *testing.T) {
		err := github.RequirePermission(rateLimited, github.PermissionContents)

		if errors.Is(err, github.ErrPermission) || !errors.Is(err, error(rateLimited)) {
			t.Errorf("err = %v, want the rate-limit error returned unchanged", err)
		}
	})

	t.Run("an error that is not a status is returned unchanged", func(t *testing.T) {
		err := github.RequirePermission(unrelated, github.PermissionMetadata)

		if !errors.Is(err, unrelated) || errors.Is(err, github.ErrPermission) {
			t.Errorf("err = %v, want %v unchanged", err, unrelated)
		}
	})

	t.Run("a status that is not a refusal is returned unchanged", func(t *testing.T) {
		serverError := &github.StatusError{Status: http.StatusInternalServerError}

		err := github.RequirePermission(serverError, github.PermissionMetadata)

		if errors.Is(err, github.ErrPermission) {
			t.Errorf("err = %v, want no permission wording for a 500", err)
		}
	})
}

func TestStatusOf(t *testing.T) {
	teapot := &github.StatusError{Status: http.StatusTeapot}
	cases := []struct {
		err  error
		name string
		want int
	}{
		{name: "nil", want: 0},
		{name: "not a status error", err: errors.New("plain"), want: 0},
		{name: "a status error", err: teapot, want: http.StatusTeapot},
		{name: "a wrapped status error", err: errors.Join(errors.New("context"), teapot), want: http.StatusTeapot},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := github.StatusOf(tc.err); got != tc.want {
				t.Errorf("StatusOf = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRepositoryPathEscapesTheOwnerAndTheName(t *testing.T) {
	cases := []struct{ owner, name, want string }{
		{"abrosimov", "project", "/repos/abrosimov/project"},
		{"a b", "c/d", "/repos/a%20b/c%2Fd"},
		{"a?b", "c#d", "/repos/a%3Fb/c%23d"},
	}
	for _, tc := range cases {
		if got := github.RepositoryPath(tc.owner, tc.name); got != tc.want {
			t.Errorf("RepositoryPath(%q, %q) = %q, want %q", tc.owner, tc.name, got, tc.want)
		}
	}
}

func TestEscapeRefEscapesEachSegmentAndKeepsTheSlashes(t *testing.T) {
	cases := []struct{ ref, want string }{
		{"main", "main"},
		{"release/1.0", "release/1.0"},
		{"release/1.0 beta/q?x#y%", "release/1.0%20beta/q%3Fx%23y%25"},
		{"a//b", "a//b"},
		{"feature/ü", "feature/%C3%BC"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := github.EscapeRef(tc.ref); got != tc.want {
			t.Errorf("EscapeRef(%q) = %q, want %q", tc.ref, got, tc.want)
		}
	}
}

func TestGetRetriesATransientStatus(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			routes := map[string]handler{thingPath: failThenServe(1, status, respondJSON(thing{Name: "gizmo"}))}
			client, fake := newFakeGitHub(t, routes)

			got, err := getThing(t, client)

			requireGizmo(t, got, err)
			if count := fake.Count(thingPath); count != 2 {
				t.Errorf("%s requested %d times, want 2", thingPath, count)
			}
			requireBackoffs(t, fake, 1)
		})
	}
}

func TestGetGivesEveryRequestItsOwnRetryBudget(t *testing.T) {
	routes := map[string]handler{
		thingPath:      failThenServe(2, http.StatusBadGateway, respondJSON(thing{Name: "gizmo"})),
		otherThingPath: failThenServe(2, http.StatusServiceUnavailable, respondJSON(thing{Name: "gadget"})),
	}
	client, fake := newFakeGitHub(t, routes)

	first, firstErr := getThing(t, client)
	second, secondErr := github.Get[thing](t.Context(), client, otherThingPath, "reading thing 2")

	requireGizmo(t, first, firstErr)
	if secondErr != nil || second.Name != "gadget" {
		t.Errorf("Get = %+v, %v; want gadget", second, secondErr)
	}
	requireBackoffs(t, fake, 1, 2, 1, 2)
}

func TestGetGivesUpAfterThreeAttemptsAndReportsTheLastStatus(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			routes := map[string]handler{thingPath: respond(status, "  upstream timed out\n")}
			client, fake := newFakeGitHub(t, routes)

			_, err := getThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			want := thingOperation + ": " + github.ErrStatus.Error() + ": " + strconv.Itoa(status) + " upstream timed out"
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			if count := fake.Count(thingPath); count != 3 {
				t.Errorf("%s requested %d times, want 3", thingPath, count)
			}
			requireBackoffs(t, fake, 1, 2)
		})
	}
}

func TestGetAttemptsOtherStatusesOnce(t *testing.T) {
	statuses := []int{
		http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
		http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusNotImplemented,
	}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{thingPath: respond(status, `{"message":"no"}`)})

			_, err := getThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			if count := fake.Count(thingPath); count != 1 {
				t.Errorf("%s requested %d times, want 1", thingPath, count)
			}
			requireBackoffs(t, fake)
		})
	}
}

func TestGetRetriesAConnectionDroppedByTheServer(t *testing.T) {
	routes := map[string]handler{thingPath: sequence(dropConnection, respondJSON(thing{Name: "gizmo"}))}
	fake, server := startFakeGitHub(t, routes)
	client := github.NewClient(newFreshConnectionClient(), server.URL, testToken, fake.Backoff)

	got, err := getThing(t, client)

	requireGizmo(t, got, err)
	if count := fake.Count(thingPath); count != 2 {
		t.Errorf("%s requested %d times, want 2", thingPath, count)
	}
	requireBackoffs(t, fake, 1)
}

func TestGetGivesUpOnAServerThatKeepsDroppingTheConnection(t *testing.T) {
	fake, server := startFakeGitHub(t, map[string]handler{thingPath: dropConnection})
	client := github.NewClient(newFreshConnectionClient(), server.URL, testToken, fake.Backoff)

	_, err := getThing(t, client)

	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Fatalf("err = %v, want a *url.Error", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("err = %q leaks the token", err)
	}
	if count := fake.Count(thingPath); count != 3 {
		t.Errorf("%s requested %d times, want 3", thingPath, count)
	}
	requireBackoffs(t, fake, 1, 2)
}

func TestGetRetriesARequestThatTimesOut(t *testing.T) {
	routes := map[string]handler{thingPath: sequence(blockUntilAbandoned, respondJSON(thing{Name: "gizmo"}))}
	fake, server := startFakeGitHub(t, routes)
	httpClient := &http.Client{Transport: server.Client().Transport, Timeout: 250 * time.Millisecond}
	client := github.NewClient(httpClient, server.URL, testToken, fake.Backoff)

	got, err := getThing(t, client)

	requireGizmo(t, got, err)
	requireBackoffs(t, fake, 1)
}

func TestGetRetriesATransportFailureOfAnyKind(t *testing.T) {
	for _, fault := range transportFaults() {
		t.Run(fault.name, func(t *testing.T) {
			fake, server := startFakeGitHub(t, thingRoutes())
			httpClient, _ := newFaultyClient(server, fault, 1)
			client := github.NewClient(httpClient, server.URL, testToken, fake.Backoff)

			got, err := getThing(t, client)

			requireGizmo(t, got, err)
			requireBackoffs(t, fake, 1)
		})
	}
}

func TestGetGivesUpAfterThreeTransportFailures(t *testing.T) {
	for _, fault := range transportFaults() {
		t.Run(fault.name, func(t *testing.T) {
			fake, server := startFakeGitHub(t, nil)
			httpClient, calls := newFaultyClient(server, fault, 3)
			client := github.NewClient(httpClient, server.URL, testToken, fake.Backoff)

			_, err := getThing(t, client)

			requireFailure(t, err, fault.want)
			if prefix := thingOperation + ": "; !strings.HasPrefix(err.Error(), prefix) {
				t.Errorf("err = %q, want it to start with %q", err, prefix)
			}
			if got := calls.Load(); got != 3 {
				t.Errorf("transport called %d times, want 3", got)
			}
			requireBackoffs(t, fake, 1, 2)
		})
	}
}

func TestGetRetriesAnUnreachableServerThreeTimes(t *testing.T) {
	fake, server := startFakeGitHub(t, nil)
	client := github.NewClient(server.Client(), server.URL, testToken, fake.Backoff)
	server.Close()

	_, err := getThing(t, client)

	if _, ok := errors.AsType[*url.Error](err); !ok {
		t.Fatalf("err = %v, want a *url.Error", err)
	}
	if strings.Contains(err.Error(), testToken) {
		t.Errorf("err = %q leaks the token", err)
	}
	requireBackoffs(t, fake, 1, 2)
}

func TestGetDoesNotRetryARequestThatCannotBeBuilt(t *testing.T) {
	var retries []int
	backoff := func(retry int) time.Duration {
		retries = append(retries, retry)
		return 0
	}
	client := github.NewClient(http.DefaultClient, "http://bad host", testToken, backoff)

	_, err := getThing(t, client)

	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Fatalf("err = %v, want an error without the token", err)
	}
	if len(retries) != 0 {
		t.Errorf("Backoff called with %v, want no retries: a malformed base URL does not heal", retries)
	}
}

func TestGetStopsWaitingToRetryWhenTheContextIsCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return staticResponse(r, http.StatusBadGateway, io.NopCloser(strings.NewReader("bad gateway"))), nil
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var retries []int
		backoff := func(retry int) time.Duration {
			retries = append(retries, retry)
			cancel()
			return time.Hour
		}
		client := github.NewClient(&http.Client{Transport: transport}, unreachableBaseURL, testToken, backoff)

		_, err := github.Get[thing](ctx, client, thingPath, thingOperation)

		requireFailure(t, err, context.Canceled)
		if want := thingOperation + ": waiting to retry the GitHub API: context canceled"; err.Error() != want {
			t.Errorf("err = %q, want %q", err, want)
		}
		if calls != 1 || !slices.Equal(retries, []int{1}) {
			t.Errorf("requests = %d, backoffs = %v; want 1 request and a single backoff for retry 1", calls, retries)
		}
	})
}

func TestGetDoesNotRetryOnceTheContextIsDone(t *testing.T) {
	fake, server := startFakeGitHub(t, thingRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		cancel()
		return nil, errTransport
	})
	client := github.NewClient(&http.Client{Transport: transport}, server.URL, testToken, fake.Backoff)

	_, err := github.Get[thing](ctx, client, thingPath, thingOperation)

	requireFailure(t, err, errTransport)
	if got := calls.Load(); got != 1 {
		t.Errorf("transport called %d times, want 1", got)
	}
	requireBackoffs(t, fake)
}

func TestGetWithACancelledContextMakesNoRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, thingRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := github.Get[thing](ctx, client, thingPath, thingOperation)

	requireFailure(t, err, context.Canceled)
	requirePaths(t, fake)
	requireBackoffs(t, fake)
}

func TestDefaultBackoffWaitsOneSecondPerRetry(t *testing.T) {
	for retry, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 5: 5 * time.Second} {
		if got := github.DefaultBackoff(retry); got != want {
			t.Errorf("DefaultBackoff(%d) = %s, want %s", retry, got, want)
		}
	}
}

func TestNewClientWithoutABackoffWaitsOneSecondThenTwo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return staticResponse(r, http.StatusBadGateway, io.NopCloser(strings.NewReader("bad gateway"))), nil
		})
		client := github.NewClient(&http.Client{Transport: transport}, unreachableBaseURL, testToken, nil)
		start := time.Now()

		_, err := getThing(t, client)

		if !errors.Is(err, github.ErrStatus) {
			t.Fatalf("err = %v, want %v", err, github.ErrStatus)
		}
		if got := time.Since(start); got != 3*time.Second {
			t.Errorf("waited %s over three attempts, want 3s (1s, then 2s)", got)
		}
	})
}

func TestGetBoundsTheResponseSize(t *testing.T) {
	padded := func(body string, size int) string { return body + strings.Repeat(" ", size-len(body)) }

	t.Run("exactly at the limit is accepted", func(t *testing.T) {
		client, _ := newFakeGitHub(t, map[string]handler{thingPath: respond(http.StatusOK, padded(`{"name":"gizmo"}`, maxResponseBytes))})

		got, err := getThing(t, client)

		requireGizmo(t, got, err)
	})

	cases := map[string]struct {
		body   string
		status int
	}{
		"one byte over the limit":                 {padded(`{"name":"gizmo"}`, maxResponseBytes+1), http.StatusOK},
		"an oversized body of a retryable status": {strings.Repeat("x", maxResponseBytes+1), http.StatusBadGateway},
	}
	for name, tc := range cases {
		t.Run(name+" is rejected without a retry", func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{thingPath: respond(tc.status, tc.body)})

			_, err := getThing(t, client)

			requireFailure(t, err, github.ErrResponseTooLarge)
			if want := thingOperation + ": " + github.ErrResponseTooLarge.Error(); err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			if count := fake.Count(thingPath); count != 1 {
				t.Errorf("%s requested %d times, want 1", thingPath, count)
			}
			requireBackoffs(t, fake)
		})
	}
}

func TestGetQuotesOnlyTheStartOfAnErrorBody(t *testing.T) {
	longBody := strings.Repeat("x", maxExcerptBytes)
	cases := []struct {
		name string
		body string
		want string
	}{
		{"a body of exactly the limit is whole", longBody, longBody},
		{"one byte over the limit is cut", longBody + "x", longBody + "…"},
		{"a far longer body is cut", strings.Repeat("x", 5000), longBody + "…"},
		{"surrounding whitespace is trimmed", "  \n gone wrong\n", "gone wrong"},
		{"an empty body leaves nothing to quote", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{thingPath: respond(http.StatusInternalServerError, tc.body)})

			_, err := getThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			want := thingOperation + ": " + github.ErrStatus.Error() + ": 500 " + tc.want
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
		})
	}
}

func TestGetRejectsMalformedJSONWithoutRetrying(t *testing.T) {
	cases := []struct {
		is   func(error) bool
		name string
		body string
	}{
		{isSyntaxError, "not JSON", "this is not json"},
		{isSyntaxError, "truncated", `{"name":`},
		{isTypeError, "a wrong type", `{"name":7}`},
		{isSyntaxError, "empty", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{thingPath: respond(http.StatusOK, tc.body)})

			got, err := getThing(t, client)

			if err == nil || !tc.is(err) {
				t.Fatalf("err = %v, want the JSON decoding error", err)
			}
			if want := "decoding the response to " + thingOperation + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("err = %q, want it to start with %q", err, want)
			}
			if got != (thing{}) {
				t.Errorf("thing = %+v, want the zero value alongside an error", got)
			}
			if count := fake.Count(thingPath); count != 1 {
				t.Errorf("%s requested %d times, want 1", thingPath, count)
			}
		})
	}
}

func pageLink(r *http.Request, page, relation string) string {
	return "<" + serverURL(r) + thingsPath + "?per_page=100&page=" + page + `>; rel="` + relation + `"`
}

func TestListFollowsNextLinksThroughEveryPageInOrder(t *testing.T) {
	routes := map[string]handler{thingsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "":
			w.Header().Set("Link", pageLink(r, "2", "next")+", "+pageLink(r, "3", "last"))
			writeJSON(w, []thing{{Name: "first"}})
		case "2":
			links := []string{pageLink(r, "1", "prev"), pageLink(r, "3", "next"), pageLink(r, "1", "first"), pageLink(r, "3", "last")}
			w.Header().Set("Link", strings.Join(links, ", "))
			writeJSON(w, []thing{{Name: "second"}})
		default:
			w.Header().Set("Link", pageLink(r, "2", "prev")+", "+pageLink(r, "1", "first"))
			writeJSON(w, []thing{{Name: "third"}})
		}
	}}
	client, fake := newFakeGitHub(t, routes)

	things, err := listThings(t, client)

	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if want := []thing{{"first"}, {"second"}, {"third"}}; !slices.Equal(things, want) {
		t.Errorf("things = %v, want %v", things, want)
	}
	requests := fake.Requests()
	pages := make([]string, 0, len(requests))
	for _, request := range requests {
		pages = append(pages, request.Query.Get("page"))
	}
	if !slices.Equal(pages, []string{"", "2", "3"}) {
		t.Errorf("pages requested = %q, want the first page and then the links to 2 and 3", pages)
	}
	requireAuthorisedGets(t, fake.Requests())
}

func TestListStopsWhenNoLinkPointsToANextPage(t *testing.T) {
	cases := []struct {
		name string
		link func(r *http.Request) string
	}{
		{"no Link header", func(*http.Request) string { return "" }},
		{"only prev and last", func(r *http.Request) string { return pageLink(r, "1", "prev") + ", " + pageLink(r, "9", "last") }},
		{"a link without relation parameters", func(r *http.Request) string { return "<" + serverURL(r) + thingsPath + "?page=2>" }},
		{"a next relation that merely contains the word", func(r *http.Request) string { return pageLink(r, "2", "nextish") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := map[string]handler{thingsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
				if link := tc.link(r); link != "" {
					w.Header().Set("Link", link)
				}
				writeJSON(w, []thing{{Name: "only"}})
			}}
			client, fake := newFakeGitHub(t, routes)

			things, err := listThings(t, client)

			if err != nil || !slices.Equal(things, []thing{{"only"}}) {
				t.Errorf("List = %v, %v; want the single page", things, err)
			}
			requirePaths(t, fake, thingsPath)
		})
	}
}

func TestListReadsTheNextRelationWhereverItSitsAmongTheParameters(t *testing.T) {
	routes := map[string]handler{thingsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+thingsPath+`?page=2>; title="more"; rel="next"`)
			writeJSON(w, []thing{{Name: "first"}})
			return
		}
		writeJSON(w, []thing{{Name: "second"}})
	}}
	client, _ := newFakeGitHub(t, routes)

	things, err := listThings(t, client)

	if err != nil || !slices.Equal(things, []thing{{"first"}, {"second"}}) {
		t.Errorf("List = %v, %v; want both pages", things, err)
	}
}

func TestListRejectsANextLinkItCannotFollow(t *testing.T) {
	var foreignRequests atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { foreignRequests.Add(1) }))
	t.Cleanup(foreign.Close)
	cases := []struct {
		target func(r *http.Request) string
		name   string
	}{
		{name: "another host", target: func(*http.Request) string { return foreign.URL + thingsPath + "?page=2" }},
		{name: "another port", target: func(*http.Request) string { return "http://127.0.0.1:1" + thingsPath + "?page=2" }},
		{name: "another scheme", target: func(r *http.Request) string { return "https://" + r.Host + thingsPath + "?page=2" }},
		{name: "a relative target", target: func(*http.Request) string { return thingsPath + "?page=2" }},
		{name: "unparseable target", target: func(*http.Request) string { return "%zz" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := map[string]handler{thingsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Link", "<"+tc.target(r)+`>; rel="next"`)
				writeJSON(w, []thing{{Name: "ok"}})
			}}
			client, fake := newFakeGitHub(t, routes)

			things, err := listThings(t, client)

			requireFailure(t, err, github.ErrBrokenPagination)
			if things != nil {
				t.Errorf("things = %v, want none alongside an error", things)
			}
			if !strings.HasPrefix(err.Error(), thingsListing+": ") {
				t.Errorf("err = %q, want it to start with %q", err, thingsListing+": ")
			}
			requirePaths(t, fake, thingsPath)
			if got := foreignRequests.Load(); got != 0 {
				t.Errorf("the other host received %d requests carrying the token, want 0", got)
			}
		})
	}
}

func TestListFailureOnALaterPageDiscardsEarlierPages(t *testing.T) {
	routes := map[string]handler{thingsPath: func(attempt int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "" {
			respond(http.StatusInternalServerError, "boom")(attempt, w, r)
			return
		}
		w.Header().Set("Link", pageLink(r, "2", "next"))
		writeJSON(w, []thing{{Name: "first"}})
	}}
	client, fake := newFakeGitHub(t, routes)

	things, err := listThings(t, client)

	requireFailure(t, err, github.ErrStatus)
	if things != nil {
		t.Errorf("things = %v, want none alongside an error", things)
	}
	if want := thingsListing + ": " + github.ErrStatus.Error() + ": 500 boom"; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	requirePaths(t, fake, thingsPath, thingsPath)
}

func TestListGivesALaterPageItsOwnRetryBudget(t *testing.T) {
	routes := map[string]handler{thingsPath: func(attempt int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", pageLink(r, "2", "next"))
			writeJSON(w, []thing{{Name: "first"}})
			return
		}
		failThenServe(2, http.StatusBadGateway, respondJSON([]thing{{Name: "second"}}))(attempt-1, w, r)
	}}
	client, fake := newFakeGitHub(t, routes)

	things, err := listThings(t, client)

	if err != nil || !slices.Equal(things, []thing{{"first"}, {"second"}}) {
		t.Errorf("List = %v, %v; want both pages", things, err)
	}
	requireBackoffs(t, fake, 1, 2)
}

func TestListRejectsAPageThatIsNotAnArray(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{thingsPath: respond(http.StatusOK, `{}`)})

	things, err := listThings(t, client)

	if err == nil || !isTypeError(err) || things != nil {
		t.Fatalf("List = %v, %v; want a type error and no things", things, err)
	}
	if want := "decoding things: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	requirePaths(t, fake, thingsPath)
}

func TestListOfNothingIsEmpty(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{thingsPath: respondJSON([]thing{})})

	things, err := listThings(t, client)

	if err != nil || len(things) != 0 {
		t.Errorf("List = %v, %v; want no things and no error", things, err)
	}
}

func TestPagesStopsRequestingWhenTheCallerStops(t *testing.T) {
	routes := map[string]handler{thingsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", pageLink(r, "2", "next"))
		writeJSON(w, []thing{{Name: "first"}})
	}}
	client, fake := newFakeGitHub(t, routes)

	yielded := 0
	for page, err := range github.Pages[[]thing](t.Context(), client, thingsPath, "things") {
		if err != nil || len(page) != 1 {
			t.Fatalf("page = %v, %v; want the first page", page, err)
		}
		yielded++
		break
	}

	if yielded != 1 {
		t.Errorf("yielded %d pages, want 1", yielded)
	}
	requirePaths(t, fake, thingsPath)
}

func TestPagesYieldsTheErrorOnceAndEnds(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{thingsPath: respond(http.StatusInternalServerError, "boom")})

	var errs []error
	for _, err := range github.Pages[[]thing](t.Context(), client, thingsPath, "things") {
		errs = append(errs, err)
	}

	if len(errs) != 1 || !errors.Is(errs[0], github.ErrStatus) {
		t.Errorf("errors = %v, want the one status error", errs)
	}
	requirePaths(t, fake, thingsPath)
}
