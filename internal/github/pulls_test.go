//go:build unit

package github_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	pullsPath = "/repos/" + testOwner + "/" + testRepo + "/pulls"
	pullURL   = pullsPath + "/12"
)

func pullJSON(number int, overrides map[string]any) map[string]any {
	pull := map[string]any{
		"number":     number,
		"html_url":   "https://github.com/" + testOwner + "/" + testRepo + "/pull/" + strconv.Itoa(number),
		"draft":      false,
		"updated_at": "2026-02-03T04:05:06Z",
		"merged_at":  nil,
		"user":       account("author", "User"),
		"head":       map[string]any{"ref": "feature", "sha": "head-sha"},
		"base":       map[string]any{"ref": testBranch, "sha": "base-sha"},
	}
	maps.Copy(pull, overrides)
	return pull
}

func closedPages(t *testing.T, client *github.Client, base string) ([][]github.PullRequest, []error) {
	t.Helper()
	var pages [][]github.PullRequest
	var errs []error
	for page, err := range client.ClosedPulls(t.Context(), testOwner, testRepo, base) {
		pages = append(pages, page)
		errs = append(errs, err)
	}
	return pages, errs
}

func requireDecodedDraft(t *testing.T, pull *github.PullRequest) {
	t.Helper()
	if pull.Number != 1 || !pull.Draft || pull.User.Login != "author" || pull.Head.SHA != "head-sha" || pull.Head.Ref != "feature" ||
		pull.Base.Ref != testBranch || pull.MergedAt != nil || !strings.HasSuffix(pull.HTMLURL, "/pull/1") {
		t.Errorf("pull = %+v, want the decoded fields of an unmerged draft", pull)
	}
}

func TestOpenPullsDecodesAndFollowsPages(t *testing.T) {
	routes := map[string]handler{pullsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+pullsPath+`?page=2>; rel="next"`)
			writeJSON(w, []map[string]any{pullJSON(1, map[string]any{"draft": true})})
			return
		}
		writeJSON(w, []map[string]any{pullJSON(2, map[string]any{"merged_at": "2026-02-03T04:05:06Z"})})
	}}
	client, fake := newFakeGitHub(t, routes)

	pulls, err := client.OpenPulls(t.Context(), testOwner, testRepo)

	if err != nil || len(pulls) != 2 {
		t.Fatalf("OpenPulls = %+v, %v; want two pull requests", pulls, err)
	}
	requireDecodedDraft(t, &pulls[0])
	second := &pulls[1]
	if second.Number != 2 || second.MergedAt == nil || second.MergeableState != "" {
		t.Errorf("second pull = %+v, want it merged and without a mergeable state", second)
	} else if !second.MergedAt.Equal(mustTime(t, "2026-02-03T04:05:06Z")) {
		t.Errorf("merged_at = %s, want 2026-02-03T04:05:06Z", second.MergedAt)
	}
	requirePaths(t, fake, pullsPath, pullsPath)
	if query := fake.Requests()[0].Query; query.Encode() != (url.Values{"state": {"open"}, "per_page": {"100"}}).Encode() {
		t.Errorf("query = %q, want state=open and per_page=100", query.Encode())
	}
	requireAuthorisedGets(t, fake.Requests())
}

func TestOpenPullsFailureNamesTheRepository(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{pullsPath: respond(http.StatusInternalServerError, "boom")})

	pulls, err := client.OpenPulls(t.Context(), testOwner, testRepo)

	requireFailure(t, err, github.ErrStatus)
	if pulls != nil {
		t.Errorf("OpenPulls = %+v, want none alongside an error", pulls)
	}
	if want := "listing the open pull requests of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestOpenPullsAsksForThePullRequestsPermission(t *testing.T) {
	routes := map[string]handler{pullsPath: respondJSON([]map[string]any{})}
	requireRefusalsNamePermission(t, routes, pullsPath, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		_, err := client.OpenPulls(t.Context(), testOwner, testRepo)
		return err
	})
}

func TestPullCarriesTheMergeableState(t *testing.T) {
	routes := map[string]handler{pullURL: respondJSON(pullJSON(12, map[string]any{"mergeable_state": github.MergeableStateBlocked}))}
	client, fake := newFakeGitHub(t, routes)

	pull, err := client.Pull(t.Context(), testOwner, testRepo, 12)

	if err != nil || pull.Number != 12 || pull.MergeableState != "blocked" {
		t.Errorf("Pull = %+v, %v; want pull request 12 in the blocked state", pull, err)
	}
	requirePaths(t, fake, pullURL)
}

func TestPullFailureNamesThePullRequest(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{pullURL: respond(http.StatusInternalServerError, "boom")})

	pull, err := client.Pull(t.Context(), testOwner, testRepo, 12)

	requireFailure(t, err, github.ErrStatus)
	if pull.Number != 0 {
		t.Errorf("Pull = %+v, want the zero value alongside an error", pull)
	}
	if want := "reading pull request #12 of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestPullAsksForThePullRequestsPermission(t *testing.T) {
	routes := map[string]handler{pullURL: respondJSON(pullJSON(12, nil))}
	requireRefusalsNamePermission(t, routes, pullURL, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		_, err := client.Pull(t.Context(), testOwner, testRepo, 12)
		return err
	})
}

func TestClosedPullsYieldsEveryPageWithTheQueryForTheBase(t *testing.T) {
	routes := map[string]handler{pullsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+pullsPath+`?page=2>; rel="next"`)
			writeJSON(w, []map[string]any{pullJSON(3, nil), pullJSON(2, nil)})
			return
		}
		writeJSON(w, []map[string]any{pullJSON(1, nil)})
	}}
	client, fake := newFakeGitHub(t, routes)

	pages, errs := closedPages(t, client, "release/1.0 x")

	if len(pages) != 2 || len(pages[0]) != 2 || len(pages[1]) != 1 || pages[0][0].Number != 3 || pages[1][0].Number != 1 {
		t.Fatalf("pages = %+v, want [[3 2] [1]]", pages)
	}
	if errs[0] != nil || errs[1] != nil {
		t.Errorf("errors = %v, want none", errs)
	}
	wantQuery := url.Values{"state": {"closed"}, "base": {"release/1.0 x"}, "sort": {"updated"}, "direction": {"desc"}, "per_page": {"100"}}
	if got := fake.Requests()[0].Query; got.Encode() != wantQuery.Encode() {
		t.Errorf("query = %q, want %q", got.Encode(), wantQuery.Encode())
	}
}

func TestClosedPullsStopsRequestingWhenTheCallerStops(t *testing.T) {
	routes := map[string]handler{pullsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", "<"+serverURL(r)+pullsPath+`?page=2>; rel="next"`)
		writeJSON(w, []map[string]any{pullJSON(3, nil)})
	}}
	client, fake := newFakeGitHub(t, routes)

	for page, err := range client.ClosedPulls(t.Context(), testOwner, testRepo, testBranch) {
		if err != nil || len(page) != 1 {
			t.Fatalf("page = %+v, %v; want the first page", page, err)
		}
		break
	}

	requirePaths(t, fake, pullsPath)
}

func TestClosedPullsYieldsAFailureOnceAndEnds(t *testing.T) {
	routes := map[string]handler{pullsPath: respond(http.StatusInternalServerError, "boom")}
	client, fake := newFakeGitHub(t, routes)

	_, errs := closedPages(t, client, testBranch)

	if len(errs) != 1 || !errors.Is(errs[0], github.ErrStatus) {
		t.Fatalf("errors = %v, want the one status error", errs)
	}
	if want := "listing the closed pull requests into main of abrosimov/project: "; !strings.HasPrefix(errs[0].Error(), want) {
		t.Errorf("err = %q, want it to start with %q", errs[0], want)
	}
	requirePaths(t, fake, pullsPath)
}

func TestOpenPullsFromAsksForTheBranchOfTheOwnerIntoTheBaseAndFollowsPages(t *testing.T) {
	routes := map[string]handler{pullsPath: func(_ int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", "<"+serverURL(r)+pullsPath+`?page=2>; rel="next"`)
			writeJSON(w, []map[string]any{pullJSON(4, nil)})
			return
		}
		writeJSON(w, []map[string]any{pullJSON(5, nil)})
	}}
	client, fake := newFakeGitHub(t, routes)

	pulls, err := client.OpenPullsFrom(t.Context(), testOwner, testRepo, "fleet-baseline-sync", "release/1.0")

	if err != nil || len(pulls) != 2 || pulls[0].Number != 4 || pulls[1].Number != 5 {
		t.Fatalf("OpenPullsFrom = %+v, %v; want pull requests 4 and 5", pulls, err)
	}
	wantQuery := url.Values{"state": {"open"}, "head": {testOwner + ":fleet-baseline-sync"}, "base": {"release/1.0"}, "per_page": {"100"}}
	if got := fake.Requests()[0].Query; got.Encode() != wantQuery.Encode() {
		t.Errorf("query = %q, want %q", got.Encode(), wantQuery.Encode())
	}
	requirePaths(t, fake, pullsPath, pullsPath)
	requireAuthorisedGets(t, fake.Requests())
}

func TestOpenPullsFromWithNoneOpenReturnsNoPullRequests(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{pullsPath: respondJSON([]map[string]any{})})

	pulls, err := client.OpenPullsFrom(t.Context(), testOwner, testRepo, "fleet-baseline-sync", testBranch)

	if err != nil || len(pulls) != 0 {
		t.Errorf("OpenPullsFrom = %+v, %v; want none", pulls, err)
	}
}

func TestOpenPullsFromFailureNamesTheBranchesAndTheRepository(t *testing.T) {
	client, _ := newFakeGitHub(t, map[string]handler{pullsPath: respond(http.StatusInternalServerError, "boom")})

	pulls, err := client.OpenPullsFrom(t.Context(), testOwner, testRepo, "fleet-baseline-sync", testBranch)

	requireFailure(t, err, github.ErrStatus)
	if pulls != nil {
		t.Errorf("OpenPullsFrom = %+v, want none alongside an error", pulls)
	}
	want := "listing the open pull requests from fleet-baseline-sync into main of abrosimov/project: "
	if !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestOpenPullsFromAsksForThePullRequestsPermission(t *testing.T) {
	routes := map[string]handler{pullsPath: respondJSON([]map[string]any{})}
	requireRefusalsNamePermission(t, routes, pullsPath, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		_, err := client.OpenPullsFrom(t.Context(), testOwner, testRepo, "fleet-baseline-sync", testBranch)
		return err
	})
}

func TestAPullRequestCarriesItsNodeIDAndItsAutoMergeMethod(t *testing.T) {
	routes := map[string]handler{pullsPath: respondJSON([]map[string]any{
		pullJSON(1, map[string]any{
			"node_id":    "PR_kwDO1",
			"auto_merge": map[string]any{"merge_method": "merge", "enabled_by": account("bot", "Bot")},
		}),
		pullJSON(2, map[string]any{"node_id": "PR_kwDO2", "auto_merge": nil}),
		pullJSON(3, nil),
	})}
	client, _ := newFakeGitHub(t, routes)

	pulls, err := client.OpenPullsFrom(t.Context(), testOwner, testRepo, "b", testBranch)

	if err != nil || len(pulls) != 3 {
		t.Fatalf("OpenPullsFrom = %+v, %v; want three pull requests", pulls, err)
	}
	if pulls[0].NodeID != "PR_kwDO1" || pulls[0].AutoMerge == nil || pulls[0].AutoMerge.MergeMethod != "merge" {
		t.Errorf("first pull = %+v, want its node ID and auto-merge by merge commit", pulls[0])
	}
	if pulls[1].NodeID != "PR_kwDO2" || pulls[1].AutoMerge != nil || pulls[2].AutoMerge != nil {
		t.Errorf("pulls = %+v, want auto-merge nil where GitHub reports null or nothing", pulls[1:])
	}
}

func TestCreatePullPostsTheTitleHeadBaseAndBodyAndDecodesTheNewPull(t *testing.T) {
	recorded := &recorder{t: t}
	created := pullJSON(9, map[string]any{"node_id": "PR_kwDO9"})
	client, fake := newFakeGitHub(t, map[string]handler{pullsPath: recorded.wrap(respondWithJSON(http.StatusCreated, created))})

	pull, err := client.CreatePull(t.Context(), testOwner, testRepo, &github.NewPull{
		Title: "Sync the fleet baseline workflow", Head: "fleet-baseline-sync", Base: "release/1.0", Body: "Managed.\n",
	})

	if err != nil || pull.Number != 9 || pull.NodeID != "PR_kwDO9" || !strings.HasSuffix(pull.HTMLURL, "/pull/9") || pull.AutoMerge != nil {
		t.Fatalf("CreatePull = %+v, %v; want the new pull request 9 without auto-merge", pull, err)
	}
	requirePaths(t, fake, pullsPath)
	requireEveryBody(t, recorded, 1,
		`{"title":"Sync the fleet baseline workflow","head":"fleet-baseline-sync","base":"release/1.0","body":"Managed.\n"}`)
	if method := recorded.All()[0].Method; method != http.MethodPost {
		t.Errorf("method = %s, want POST", method)
	}
}

func TestCreatePullRetriesAGatewayFailureWithTheWholeBody(t *testing.T) {
	recorded := &recorder{t: t}
	route := recorded.wrap(failThenServe(1, http.StatusBadGateway, respondWithJSON(http.StatusCreated, pullJSON(9, nil))))
	client, _ := newFakeGitHub(t, map[string]handler{pullsPath: route})

	pull, err := client.CreatePull(t.Context(), testOwner, testRepo, &github.NewPull{Title: "t", Head: "h", Base: "b", Body: "x"})

	if err != nil || pull.Number != 9 {
		t.Fatalf("CreatePull = %+v, %v; want pull request 9 on the second attempt", pull, err)
	}
	requireEveryBody(t, recorded, 2, `{"title":"t","head":"h","base":"b","body":"x"}`)
}

func TestCreatePullFailureNamesTheBranchesAndKeepsGitHubsReason(t *testing.T) {
	answer := `{"message":"Validation Failed","errors":[{"message":"A pull request already exists"}]}`
	client, _ := newFakeGitHub(t, map[string]handler{pullsPath: respond(http.StatusUnprocessableEntity, answer)})

	pull, err := client.CreatePull(t.Context(), testOwner, testRepo, &github.NewPull{Title: "t", Head: "h", Base: "b"})

	requireFailure(t, err, github.ErrStatus)
	if pull.Number != 0 {
		t.Errorf("CreatePull = %+v, want the zero value alongside an error", pull)
	}
	if want := "opening a pull request from h into b of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	if github.StatusOf(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "A pull request already exists") {
		t.Errorf("err = %q, want the 422 and GitHub's reason", err)
	}
}

func TestCreatePullAsksForThePullRequestsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, pullsPath, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		_, err := client.CreatePull(t.Context(), testOwner, testRepo, &github.NewPull{Title: "t", Head: "h", Base: "b"})
		return err
	})
}

func TestEnableAutoMergeSendsTheNodeIDAndTheMergeMethod(t *testing.T) {
	recorded := &recorder{t: t}
	answer := map[string]any{"data": map[string]any{"enablePullRequestAutoMerge": map[string]any{"clientMutationId": nil}}}
	client, fake := newFakeGitHub(t, map[string]handler{graphQLPath: recorded.wrap(respondJSON(answer))})

	err := client.EnableAutoMerge(t.Context(), testOwner, testRepo, &github.PullRequest{Number: 9, NodeID: "PR_kwDO9"}, "MERGE")

	if err != nil {
		t.Fatalf("EnableAutoMerge: %v", err)
	}
	requirePaths(t, fake, graphQLPath)
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Input struct {
				PullRequestID string `json:"pullRequestId"`
				MergeMethod   string `json:"mergeMethod"`
			} `json:"input"`
		} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(recorded.Bodies()[0]), &request); err != nil {
		t.Fatalf("the request is not JSON: %v", err)
	}
	if !strings.Contains(request.Query, "enablePullRequestAutoMerge") || !strings.Contains(request.Query, "EnablePullRequestAutoMergeInput") {
		t.Errorf("query = %q, want the enablePullRequestAutoMerge mutation", request.Query)
	}
	if got := request.Variables.Input; got.PullRequestID != "PR_kwDO9" || got.MergeMethod != "MERGE" {
		t.Errorf("input = %+v, want pull request PR_kwDO9 merged by MERGE", got)
	}
}

func TestEnableAutoMergeFailsOnGraphQLErrorsNamingThePullRequest(t *testing.T) {
	answer := map[string]any{"errors": []map[string]any{{"type": "UNPROCESSABLE", "message": "Pull request is in clean status"}}}
	client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respondJSON(answer)})

	err := client.EnableAutoMerge(t.Context(), testOwner, testRepo, &github.PullRequest{Number: 9, NodeID: "PR_kwDO9"}, "MERGE")

	requireFailure(t, err, github.ErrGraphQL)
	if want := "enabling auto-merge of pull request #9 of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	if !strings.Contains(err.Error(), "UNPROCESSABLE: Pull request is in clean status") {
		t.Errorf("err = %q, want GitHub's reason", err)
	}
}

func TestEnableAutoMergeAsksForThePullRequestsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, graphQLPath, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		return client.EnableAutoMerge(t.Context(), testOwner, testRepo, &github.PullRequest{Number: 9, NodeID: "PR_kwDO9"}, "MERGE")
	})
}

func TestClosedPullsAsksForThePullRequestsPermission(t *testing.T) {
	routes := map[string]handler{pullsPath: respondJSON([]map[string]any{})}
	requireRefusalsNamePermission(t, routes, pullsPath, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		_, errs := closedPages(t, client, testBranch)
		if len(errs) != 1 {
			t.Errorf("errors = %v, want exactly one yield for a refused first page", errs)
		}
		return errors.Join(errs...)
	})
}

func TestClosePullPatchesTheStateOfThePullRequestWithThatNumber(t *testing.T) {
	recorded := &recorder{t: t}
	closedPull := pullJSON(7, map[string]any{"state": "closed"})
	client, fake := newFakeGitHub(t, map[string]handler{pullsPath + "/7": recorded.wrap(respondJSON(closedPull))})

	err := client.ClosePull(t.Context(), testOwner, testRepo, 7)

	if err != nil {
		t.Fatalf("ClosePull: %v", err)
	}
	requirePaths(t, fake, pullsPath+"/7")
	requireEveryBody(t, recorded, 1, `{"state":"closed"}`)
	exchange := recorded.All()[0]
	if exchange.Method != http.MethodPatch {
		t.Errorf("method = %s, want PATCH", exchange.Method)
	}
	if got := exchange.Header.Get("Authorization"); got != "Bearer "+testToken {
		t.Errorf("Authorization = %q, want the bearer token", got)
	}
}

func TestClosePullRetriesAGatewayFailureWithTheWholeBody(t *testing.T) {
	recorded := &recorder{t: t}
	route := recorded.wrap(failThenServe(1, http.StatusBadGateway, respondJSON(pullJSON(12, nil))))
	client, _ := newFakeGitHub(t, map[string]handler{pullURL: route})

	err := client.ClosePull(t.Context(), testOwner, testRepo, 12)

	if err != nil {
		t.Fatalf("ClosePull: %v, want the second attempt to close it", err)
	}
	requireEveryBody(t, recorded, 2, `{"state":"closed"}`)
}

func TestClosePullFailureNamesThePullRequestAndKeepsGitHubsReason(t *testing.T) {
	answer := `{"message":"Validation Failed"}`
	client, _ := newFakeGitHub(t, map[string]handler{pullURL: respond(http.StatusUnprocessableEntity, answer)})

	err := client.ClosePull(t.Context(), testOwner, testRepo, 12)

	requireFailure(t, err, github.ErrStatus)
	if want := "closing pull request #12 of abrosimov/project: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	if github.StatusOf(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "Validation Failed") {
		t.Errorf("err = %q, want the 422 and GitHub's reason", err)
	}
}

func TestClosePullAsksForThePullRequestsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, pullURL, github.PermissionPullRequests, func(t *testing.T, client *github.Client) error {
		return client.ClosePull(t.Context(), testOwner, testRepo, 12)
	})
}
