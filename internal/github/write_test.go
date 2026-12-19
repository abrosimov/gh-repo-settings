//go:build unit

package github_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	graphQLPath    = "/graphql"
	createThing    = "creating a thing"
	gizmoBody      = `{"name":"gizmo"}`
	graphQLQuery   = "mutation($input: ThingInput!) { makeThing(input: $input) { id } }"
	graphQLRequest = `{"query":"mutation($input: ThingInput!) { makeThing(input: $input) { id } }","variables":{"name":"gizmo"}}`
)

type exchange struct {
	Header http.Header
	Method string
	Body   string
	Length int64
}

type recorder struct {
	t         *testing.T
	exchanges []exchange
	mu        sync.Mutex
}

func (r *recorder) wrap(next handler) handler {
	return func(attempt int, w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			r.t.Errorf("reading the request body: %v", err)
		}
		r.mu.Lock()
		r.exchanges = append(r.exchanges, exchange{Header: req.Header.Clone(), Method: req.Method, Body: string(body), Length: req.ContentLength})
		r.mu.Unlock()
		next(attempt, w, req)
	}
}

func (r *recorder) All() []exchange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]exchange(nil), r.exchanges...)
}

func (r *recorder) Bodies() []string {
	bodies := make([]string, 0, len(r.All()))
	for _, e := range r.All() {
		bodies = append(bodies, e.Body)
	}
	return bodies
}

func respondWithJSON(status int, value any) handler {
	return func(_ int, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		writeJSON(w, value)
	}
}

func sameJSON(t *testing.T, got, want string) bool {
	t.Helper()
	var decodedGot, decodedWant any
	if err := json.Unmarshal([]byte(got), &decodedGot); err != nil {
		return false
	}
	if err := json.Unmarshal([]byte(want), &decodedWant); err != nil {
		t.Fatalf("the expected body %q is not JSON: %v", want, err)
	}
	return reflect.DeepEqual(decodedGot, decodedWant)
}

func requireEveryBody(t *testing.T, recorded *recorder, attempts int, want string) {
	t.Helper()
	bodies := recorded.Bodies()
	if len(bodies) != attempts {
		t.Fatalf("got %d requests, want %d", len(bodies), attempts)
	}
	for i, body := range bodies {
		if !sameJSON(t, body, want) {
			t.Errorf("body of attempt %d = %q, want %q", i+1, body, want)
		}
	}
	for i, e := range recorded.All() {
		if e.Length != int64(len(want)) {
			t.Errorf("Content-Length of attempt %d = %d, want %d", i+1, e.Length, len(want))
		}
	}
}

// requireWriteRefusalsNamePermission serves each refusal GitHub gives at path and checks which of them the
// call reports as a missing token permission to write.
func requireWriteRefusalsNamePermission(t *testing.T, path, permission string, call func(*testing.T, *github.Client) error) {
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
		{
			respondWithHeaders(http.StatusTooManyRequests, map[string]string{"Retry-After": "60"}, "secondary rate limit"),
			"429 with Retry-After", http.StatusTooManyRequests, false,
		},
		{respond(http.StatusUnauthorized, "bad credentials"), "401", http.StatusUnauthorized, false},
		{respond(http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`), "422", http.StatusUnprocessableEntity, false},
		{respond(http.StatusInternalServerError, "boom"), "500", http.StatusInternalServerError, false},
	}
	for _, refusal := range refusals {
		t.Run(refusal.name, func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{path: refusal.respond})

			err := call(t, client)

			if !errors.Is(err, github.ErrStatus) || github.StatusOf(err) != refusal.status {
				t.Fatalf("err = %v, want the status error %d kept in the chain", err, refusal.status)
			}
			wording := "(" + permission + ": write)"
			if got := errors.Is(err, github.ErrPermission); got != refusal.permission {
				t.Errorf("errors.Is(err, ErrPermission) = %t, want %t", got, refusal.permission)
			}
			if got := strings.Contains(err.Error(), wording); got != refusal.permission {
				t.Errorf("err = %q mentions %s: %t, want %t", err, wording, got, refusal.permission)
			}
			if strings.Contains(err.Error(), ": read)") {
				t.Errorf("err = %q names a read permission for a write", err)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("err = %q leaks the token", err)
			}
			if count := fake.Count(path); count != 1 {
				t.Errorf("%s requested %d times, want 1", path, count)
			}
			requireBackoffs(t, fake)
		})
	}
}

func sendThing(t *testing.T, client *github.Client) (thing, error) {
	t.Helper()
	return github.Send[thing, thing](t.Context(), client, http.MethodPost, thingsPath, createThing, &thing{Name: "gizmo"})
}

func TestSendPostsTheBodyAsJSONWithTheTokenAndDecodesTheAnswer(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			recorded := &recorder{t: t}
			client, fake := newFakeGitHub(t, map[string]handler{thingsPath: recorded.wrap(respondWithJSON(status, thing{Name: "made"}))})

			got, err := sendThing(t, client)

			if err != nil || got.Name != "made" {
				t.Fatalf("Send = %+v, %v; want the thing the server made", got, err)
			}
			requirePaths(t, fake, thingsPath)
			requireEveryBody(t, recorded, 1, gizmoBody)
			sent := recorded.All()[0]
			wantHeaders := map[string]string{
				"Authorization":        "Bearer " + testToken,
				"Accept":               "application/vnd.github+json",
				"X-GitHub-Api-Version": "2022-11-28",
				"Content-Type":         "application/json",
			}
			for name, value := range wantHeaders {
				if got := sent.Header.Get(name); got != value {
					t.Errorf("%s = %q, want %q", name, got, value)
				}
			}
			if sent.Method != http.MethodPost {
				t.Errorf("method = %s, want POST", sent.Method)
			}
		})
	}
}

func TestSendUsesTheMethodItIsGiven(t *testing.T) {
	recorded := &recorder{t: t}
	client, _ := newFakeGitHub(t, map[string]handler{thingsPath: recorded.wrap(respondJSON(thing{Name: "moved"}))})

	got, err := github.Send[thing, thing](t.Context(), client, http.MethodPatch, thingsPath, "moving a thing", &thing{Name: "gizmo"})

	if err != nil || got.Name != "moved" {
		t.Fatalf("Send = %+v, %v; want the moved thing", got, err)
	}
	if method := recorded.All()[0].Method; method != http.MethodPatch {
		t.Errorf("method = %s, want PATCH", method)
	}
}

func TestSendTurnsEveryOtherStatusIntoAStatusErrorNamingTheOperation(t *testing.T) {
	statuses := []int{
		http.StatusAccepted, http.StatusNoContent, http.StatusMovedPermanently, http.StatusBadRequest,
		http.StatusConflict, http.StatusUnprocessableEntity, http.StatusInternalServerError,
	}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{thingsPath: respond(status, `{"message":"no"}`)})

			got, err := sendThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			if github.StatusOf(err) != status {
				t.Errorf("StatusOf(err) = %d, want %d", github.StatusOf(err), status)
			}
			if want := createThing + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("err = %q, want it to start with %q", err, want)
			}
			if got != (thing{}) {
				t.Errorf("Send = %+v, want the zero value alongside an error", got)
			}
			requirePaths(t, fake, thingsPath)
		})
	}
}

func TestSendRetriesAGatewayFailureWithTheWholeBodyEachTime(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			recorded := &recorder{t: t}
			route := recorded.wrap(failThenServe(2, status, respondWithJSON(http.StatusCreated, thing{Name: "made"})))
			client, fake := newFakeGitHub(t, map[string]handler{thingsPath: route})

			got, err := sendThing(t, client)

			if err != nil || got.Name != "made" {
				t.Fatalf("Send = %+v, %v; want the thing made on the third attempt", got, err)
			}
			requireEveryBody(t, recorded, 3, gizmoBody)
			requireBackoffs(t, fake, 1, 2)
		})
	}
}

func TestSendGivesUpAfterThreeGatewayFailures(t *testing.T) {
	recorded := &recorder{t: t}
	client, fake := newFakeGitHub(t, map[string]handler{thingsPath: recorded.wrap(respond(http.StatusBadGateway, "<html>bad gateway</html>"))})

	_, err := sendThing(t, client)

	requireFailure(t, err, github.ErrStatus)
	if github.StatusOf(err) != http.StatusBadGateway || !strings.Contains(err.Error(), "<html>bad gateway</html>") {
		t.Errorf("err = %q, want the 502 and its body", err)
	}
	requireEveryBody(t, recorded, 3, gizmoBody)
	requireBackoffs(t, fake, 1, 2)
}

func TestSendRetriesADroppedConnectionWithTheWholeBody(t *testing.T) {
	recorded := &recorder{t: t}
	route := recorded.wrap(sequence(dropConnection, respondWithJSON(http.StatusCreated, thing{Name: "made"})))
	client, fake := newFakeGitHub(t, map[string]handler{thingsPath: route})

	got, err := sendThing(t, client)

	if err != nil || got.Name != "made" {
		t.Fatalf("Send = %+v, %v; want the thing made on the second attempt", got, err)
	}
	requireEveryBody(t, recorded, 2, gizmoBody)
	requireBackoffs(t, fake, 1)
}

func TestSendDoesNotRetryAnAnswerThatIsNotAGatewayFailure(t *testing.T) {
	for _, status := range []int{http.StatusConflict, http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusForbidden} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			recorded := &recorder{t: t}
			client, fake := newFakeGitHub(t, map[string]handler{thingsPath: recorded.wrap(respond(status, "no"))})

			_, err := sendThing(t, client)

			requireFailure(t, err, github.ErrStatus)
			requireEveryBody(t, recorded, 1, gizmoBody)
			requireBackoffs(t, fake)
		})
	}
}

func TestSendRejectsABodyThatCannotBeEncodedBeforeAnyRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{})
	var unencodable chan int

	_, err := github.Send[chan int, thing](t.Context(), client, http.MethodPost, thingsPath, createThing, &unencodable)

	if err == nil || !strings.Contains(err.Error(), "encoding the request for "+createThing) {
		t.Errorf("err = %v, want it to say the request for %q cannot be encoded", err, createThing)
	}
	requirePaths(t, fake)
}

func TestSendReportsAnAnswerThatIsNotJSON(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{thingsPath: respond(http.StatusCreated, "<html>")})

	_, err := sendThing(t, client)

	if err == nil || !strings.HasPrefix(err.Error(), "decoding the response to "+createThing) {
		t.Errorf("err = %v, want a decoding failure naming %q", err, createThing)
	}
	if errors.Is(err, github.ErrStatus) {
		t.Errorf("err = %v, want no status error for a 201", err)
	}
}

func TestSendWithACancelledContextSendsNothingMoreAndIsNotRetried(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{thingsPath: respondWithJSON(http.StatusCreated, thing{})})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := github.Send[thing, thing](ctx, client, http.MethodPost, thingsPath, createThing, &thing{Name: "gizmo"})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	requirePaths(t, fake)
	requireBackoffs(t, fake)
}

func TestDeleteSendsABodylessDELETEAndAcceptsOnlyNoContent(t *testing.T) {
	recorded := &recorder{t: t}
	client, fake := newFakeGitHub(t, map[string]handler{thingPath: recorded.wrap(respond(http.StatusNoContent, ""))})

	err := github.Delete(t.Context(), client, thingPath, "deleting thing 1")

	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	requirePaths(t, fake, thingPath)
	sent := recorded.All()[0]
	if sent.Method != http.MethodDelete || sent.Body != "" {
		t.Errorf("request = %s with body %q, want DELETE without a body", sent.Method, sent.Body)
	}
	if got := sent.Header.Get("Content-Type"); got != "" {
		t.Errorf("Content-Type = %q, want none without a body", got)
	}
	if got := sent.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization = %q, want the token", got)
	}
}

func TestDeleteTurnsAnyOtherStatusIntoAStatusErrorNamingTheOperation(t *testing.T) {
	statuses := []int{http.StatusOK, http.StatusAccepted, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusConflict}
	for _, status := range statuses {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{thingPath: respond(status, `{"message":"no"}`)})

			err := github.Delete(t.Context(), client, thingPath, "deleting thing 1")

			requireFailure(t, err, github.ErrStatus)
			if github.StatusOf(err) != status || !strings.HasPrefix(err.Error(), "deleting thing 1: ") {
				t.Errorf("err = %q, want the status %d after the operation", err, status)
			}
		})
	}
}

func TestDeleteRetriesAGatewayFailure(t *testing.T) {
	route := failThenServe(2, http.StatusServiceUnavailable, respond(http.StatusNoContent, ""))
	client, fake := newFakeGitHub(t, map[string]handler{thingPath: route})

	err := github.Delete(t.Context(), client, thingPath, "deleting thing 1")

	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	requirePaths(t, fake, thingPath, thingPath, thingPath)
	requireBackoffs(t, fake, 1, 2)
}

type thingInput struct {
	Name string `json:"name"`
}

type madeThing struct {
	MakeThing struct {
		ID string `json:"id"`
	} `json:"makeThing"`
}

func makeThing(t *testing.T, client *github.Client) (madeThing, error) {
	t.Helper()
	return github.GraphQL[thingInput, madeThing](t.Context(), client, graphQLQuery, &thingInput{Name: "gizmo"}, "making a thing")
}

func TestGraphQLPostsTheQueryAndVariablesAndDecodesTheData(t *testing.T) {
	recorded := &recorder{t: t}
	answer := map[string]any{"data": map[string]any{"makeThing": map[string]any{"id": "T_1"}}}
	client, fake := newFakeGitHub(t, map[string]handler{graphQLPath: recorded.wrap(respondJSON(answer))})

	got, err := makeThing(t, client)

	if err != nil || got.MakeThing.ID != "T_1" {
		t.Fatalf("GraphQL = %+v, %v; want the made thing", got, err)
	}
	requirePaths(t, fake, graphQLPath)
	requireEveryBody(t, recorded, 1, graphQLRequest)
	if sent := recorded.All()[0]; sent.Method != http.MethodPost || sent.Header.Get("Content-Type") != "application/json" {
		t.Errorf("request = %s as %q, want a JSON POST", sent.Method, sent.Header.Get("Content-Type"))
	}
}

func TestGraphQLFailsOnErrorsInAnAnswerWithStatusOK(t *testing.T) {
	tests := []struct {
		name   string
		answer map[string]any
		want   []string
	}{
		{
			"an error with a type",
			map[string]any{"data": nil, "errors": []map[string]any{{"type": "FORBIDDEN", "message": "Resource not accessible"}}},
			[]string{"FORBIDDEN: Resource not accessible"},
		},
		{
			"an error without a type",
			map[string]any{"errors": []map[string]any{{"message": "Expected head is stale"}}},
			[]string{"Expected head is stale"},
		},
		{
			"several errors",
			map[string]any{"errors": []map[string]any{{"type": "A", "message": "first"}, {"message": "second"}}},
			[]string{"A: first; second"},
		},
		{
			"errors beside data",
			map[string]any{
				"data":   map[string]any{"makeThing": map[string]any{"id": "T_1"}},
				"errors": []map[string]any{{"message": "partial failure"}},
			},
			[]string{"partial failure"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respondJSON(tt.answer)})

			got, err := makeThing(t, client)

			requireFailure(t, err, github.ErrGraphQL)
			if errors.Is(err, github.ErrStatus) {
				t.Errorf("err = %v, want no status error for a 200", err)
			}
			if !strings.HasPrefix(err.Error(), "making a thing: ") || !strings.Contains(err.Error(), tt.want[0]) {
				t.Errorf("err = %q, want the operation and %q", err, tt.want[0])
			}
			if got.MakeThing.ID != "" {
				t.Errorf("GraphQL = %+v, want the zero value alongside an error", got)
			}
		})
	}
}

func TestGraphQLFailsOnAnAnswerWithNoData(t *testing.T) {
	for name, body := range map[string]string{"null data": `{"data":null}`, "no data field": `{}`} {
		t.Run(name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respond(http.StatusOK, body)})

			_, err := makeThing(t, client)

			requireFailure(t, err, github.ErrGraphQL)
			if !strings.Contains(err.Error(), "carries no data") {
				t.Errorf("err = %q, want it to say the answer carries no data", err)
			}
		})
	}
}

func TestGraphQLTurnsAnHTTPFailureIntoAStatusErrorNotAGraphQLOne(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respond(http.StatusUnauthorized, `{"message":"Bad credentials"}`)})

	_, err := makeThing(t, client)

	requireFailure(t, err, github.ErrStatus)
	if errors.Is(err, github.ErrGraphQL) || github.StatusOf(err) != http.StatusUnauthorized {
		t.Errorf("err = %v, want a 401 status error", err)
	}
}

func TestGraphQLRetriesAGatewayFailureWithTheWholeRequest(t *testing.T) {
	recorded := &recorder{t: t}
	answer := map[string]any{"data": map[string]any{"makeThing": map[string]any{"id": "T_2"}}}
	route := recorded.wrap(failThenServe(1, http.StatusBadGateway, respondJSON(answer)))
	client, fake := newFakeGitHub(t, map[string]handler{graphQLPath: route})

	got, err := makeThing(t, client)

	if err != nil || got.MakeThing.ID != "T_2" {
		t.Fatalf("GraphQL = %+v, %v; want the thing made on the second attempt", got, err)
	}
	requireEveryBody(t, recorded, 2, graphQLRequest)
	requireBackoffs(t, fake, 1)
}

func TestRequireWritePermissionNamesTheWritePermissionOfARefusal(t *testing.T) {
	forbidden := &github.StatusError{Status: http.StatusForbidden, Header: http.Header{}}
	notFound := &github.StatusError{Status: http.StatusNotFound, Header: http.Header{}}
	rateLimited := &github.StatusError{Status: http.StatusForbidden, Header: http.Header{"X-Ratelimit-Remaining": {"0"}}}
	failed := &github.StatusError{Status: http.StatusInternalServerError, Header: http.Header{}}
	other := errors.New("unrelated")

	for _, refusal := range []*github.StatusError{forbidden, notFound} {
		got := github.RequireWritePermission(refusal, github.PermissionContents)

		if !errors.Is(got, github.ErrPermission) || !errors.Is(got, github.ErrStatus) || !errors.Is(got, refusal) {
			t.Errorf("RequireWritePermission(%d) = %v, want ErrPermission around the status error", refusal.Status, got)
		}
		if !strings.Contains(got.Error(), "(Contents: write)") {
			t.Errorf("RequireWritePermission(%d) = %q, want it to name (Contents: write)", refusal.Status, got)
		}
	}
	for _, unchanged := range []error{rateLimited, failed, other, nil} {
		if got := github.RequireWritePermission(unchanged, github.PermissionContents); !errors.Is(got, unchanged) {
			t.Errorf("RequireWritePermission(%v) = %v, want the error unchanged", unchanged, got)
		}
		if got := github.RequireWritePermission(unchanged, github.PermissionContents); errors.Is(got, github.ErrPermission) {
			t.Errorf("RequireWritePermission(%v) = %v, want no permission wording", unchanged, got)
		}
	}
	if got := github.RequirePermission(forbidden, github.PermissionContents); !strings.Contains(got.Error(), "(Contents: read)") {
		t.Errorf("RequirePermission = %q, want it to keep naming the read permission", got)
	}
}
