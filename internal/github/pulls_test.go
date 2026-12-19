//go:build unit

package github_test

import (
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
