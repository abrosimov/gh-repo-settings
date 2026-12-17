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

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	testOwner = "abrosimov"

	usersPath        = "/users/" + testOwner
	tokenAccountPath = "/user"
	userReposPath    = "/user/repos"
	orgReposPath     = "/orgs/" + testOwner + "/repos"
)

func account(login, accountType string) map[string]any {
	return map[string]any{"login": login, "type": accountType}
}

func repoJSON(name string, overrides map[string]any) map[string]any {
	repo := map[string]any{
		"name":           name,
		"owner":          account(testOwner, "Organization"),
		"fork":           false,
		"archived":       false,
		"license":        map[string]any{"spdx_id": "Apache-2.0"},
		"default_branch": "main",
	}
	maps.Copy(repo, overrides)
	return repo
}

func organisationRoutes(repos ...map[string]any) map[string]handler {
	if repos == nil {
		repos = []map[string]any{}
	}
	return map[string]handler{
		usersPath:    respondJSON(account(testOwner, "Organization")),
		orgReposPath: respondJSON(repos),
	}
}

func userRoutes(tokenLogin string, repos ...map[string]any) map[string]handler {
	if repos == nil {
		repos = []map[string]any{}
	}
	return map[string]handler{
		usersPath:        respondJSON(account(testOwner, "User")),
		tokenAccountPath: respondJSON(account(tokenLogin, "User")),
		userReposPath:    respondJSON(repos),
	}
}

func repoNames(repositories []github.Repository) []string {
	names := make([]string, 0, len(repositories))
	for i := range repositories {
		names = append(names, repositories[i].Name)
	}
	return names
}

func TestRepositoriesOfAnOrganisationAreListedWithoutAskingForTheTokensAccount(t *testing.T) {
	client, fake := newFakeGitHub(t, organisationRoutes(repoJSON("alpha", nil), repoJSON("beta", nil)))

	repositories, err := client.Repositories(t.Context(), testOwner)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if got := repoNames(repositories); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("repositories = %v, want [alpha beta]", got)
	}
	requirePaths(t, fake, usersPath, orgReposPath)
	wantQuery := url.Values{"type": {"all"}, "per_page": {"100"}, "sort": {"full_name"}}
	if got := fake.Requests()[1].Query; got.Encode() != wantQuery.Encode() {
		t.Errorf("listing query = %q, want %q", got.Encode(), wantQuery.Encode())
	}
	requireAuthorisedGets(t, fake.Requests())
}

func TestRepositoriesDecodesWhatTheCommandsRead(t *testing.T) {
	routes := organisationRoutes(
		repoJSON("mit", map[string]any{"license": map[string]any{"spdx_id": "MIT"}, "default_branch": "trunk", "fork": true}),
		repoJSON("unlicensed", map[string]any{"license": nil, "archived": true}),
		repoJSON("null-spdx", map[string]any{"license": map[string]any{"spdx_id": nil}}),
	)
	client, _ := newFakeGitHub(t, routes)

	repositories, err := client.Repositories(t.Context(), testOwner)

	if err != nil || len(repositories) != 3 {
		t.Fatalf("Repositories = %+v, %v; want three repositories", repositories, err)
	}
	mit, unlicensed, nullSPDX := &repositories[0], &repositories[1], &repositories[2]
	if mit.License == nil || mit.License.SPDXID != "MIT" || mit.DefaultBranch != "trunk" || !mit.Fork || mit.Archived {
		t.Errorf("mit = %+v, want MIT, trunk, a fork, not archived", mit)
	}
	if unlicensed.License != nil || !unlicensed.Archived || unlicensed.Fork {
		t.Errorf("unlicensed = %+v, want no licence, archived, not a fork", unlicensed)
	}
	if nullSPDX.License == nil || nullSPDX.License.SPDXID != "" {
		t.Errorf("null-spdx licence = %+v, want a licence with an empty SPDX id", nullSPDX.License)
	}
	if got := mit.FullName(); got != testOwner+"/mit" {
		t.Errorf("FullName() = %q, want %q", got, testOwner+"/mit")
	}
}

func TestRepositoriesOfTheTokensOwnAccountKeepOnlyThoseItOwns(t *testing.T) {
	routes := userRoutes("Abrosimov",
		repoJSON("mine", map[string]any{"owner": account(testOwner, "User")}),
		repoJSON("shared", map[string]any{"owner": account("someone-else", "User")}),
		repoJSON("Cased", map[string]any{"owner": account("ABROSIMOV", "User")}),
	)
	client, fake := newFakeGitHub(t, routes)

	repositories, err := client.Repositories(t.Context(), testOwner)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if got := repoNames(repositories); !slices.Equal(got, []string{"mine", "Cased"}) {
		t.Errorf("repositories = %v, want [mine Cased]: the foreign-owned one dropped, the case difference kept", got)
	}
	requirePaths(t, fake, usersPath, tokenAccountPath, userReposPath)
	wantQuery := url.Values{"affiliation": {"owner"}, "visibility": {"all"}, "per_page": {"100"}, "sort": {"full_name"}}
	if got := fake.Requests()[2].Query; got.Encode() != wantQuery.Encode() {
		t.Errorf("listing query = %q, want %q", got.Encode(), wantQuery.Encode())
	}
}

func TestRepositoriesOfAnotherUserFailWithoutListingAnything(t *testing.T) {
	client, fake := newFakeGitHub(t, userRoutes("token-owner", repoJSON("private", nil)))

	repositories, err := client.Repositories(t.Context(), testOwner)

	requireFailure(t, err, github.ErrUserNotAuthenticated)
	if repositories != nil {
		t.Errorf("repositories = %+v, want none alongside an error", repositories)
	}
	want := "listing repositories of " + testOwner + ": " + github.ErrUserNotAuthenticated.Error() + " (the token belongs to token-owner)"
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	requirePaths(t, fake, usersPath, tokenAccountPath)
}

func TestRepositoriesOfAnUnknownOwnerFailWithOwnerNotFound(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{usersPath: respond(http.StatusNotFound, `{"message":"Not Found"}`)})

	repositories, err := client.Repositories(t.Context(), testOwner)

	requireFailure(t, err, github.ErrOwnerNotFound)
	if repositories != nil {
		t.Errorf("repositories = %+v, want none alongside an error", repositories)
	}
	if want := github.ErrOwnerNotFound.Error() + ": " + testOwner; err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
	if errors.Is(err, github.ErrStatus) {
		t.Errorf("err = %v, want it not to be reported as an unexpected status", err)
	}
	requirePaths(t, fake, usersPath)
}

func TestRepositoriesTakesOnlyA404OfTheOwnerLookupForAMissingOwner(t *testing.T) {
	cases := []struct {
		replace map[string]handler
		name    string
		prefix  string
	}{
		{map[string]handler{usersPath: respond(http.StatusUnauthorized, "bad")}, "401 on the owner lookup", "looking up " + testOwner},
		{map[string]handler{usersPath: respond(http.StatusForbidden, "no")}, "403 on the owner lookup", "looking up " + testOwner},
		{map[string]handler{tokenAccountPath: respond(http.StatusNotFound, "gone")}, "404 on the account", "looking up the token's account"},
		{map[string]handler{tokenAccountPath: respond(http.StatusForbidden, "no")}, "403 on the account", "looking up the token's account"},
		{map[string]handler{userReposPath: respond(http.StatusNotFound, "gone")}, "404 on the listing", "listing repositories of " + testOwner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := userRoutes(testOwner)
			maps.Copy(routes, tc.replace)
			client, _ := newFakeGitHub(t, routes)

			_, err := client.Repositories(t.Context(), testOwner)

			requireFailure(t, err, github.ErrStatus)
			if errors.Is(err, github.ErrOwnerNotFound) {
				t.Errorf("err = %v, want it not to be reported as a missing owner", err)
			}
			if !strings.HasPrefix(err.Error(), tc.prefix+": "+github.ErrStatus.Error()+": ") {
				t.Errorf("err = %q, want it to start with %q", err, tc.prefix+": "+github.ErrStatus.Error()+": ")
			}
		})
	}
}

func TestRepositoriesOfAnOwnerWithoutRepositoriesIsEmpty(t *testing.T) {
	client, fake := newFakeGitHub(t, organisationRoutes())

	repositories, err := client.Repositories(t.Context(), testOwner)

	if err != nil || len(repositories) != 0 {
		t.Errorf("Repositories = %+v, %v; want no repositories and no error", repositories, err)
	}
	requirePaths(t, fake, usersPath, orgReposPath)
}

func TestRepositoriesFollowsNextLinksThroughEveryPageInOrder(t *testing.T) {
	routes := organisationRoutes()
	routes[orgReposPath] = func(_ int, w http.ResponseWriter, r *http.Request) {
		next := func(page string) string {
			return "<" + serverURL(r) + orgReposPath + "?per_page=100&sort=full_name&type=all&page=" + page + `>; rel="next"`
		}
		switch r.URL.Query().Get("page") {
		case "":
			w.Header().Set("Link", next("2"))
			writeJSON(w, []map[string]any{repoJSON("first", nil)})
		case "2":
			w.Header().Set("Link", next("3"))
			writeJSON(w, []map[string]any{repoJSON("second", nil)})
		default:
			writeJSON(w, []map[string]any{repoJSON("third", nil)})
		}
	}
	client, fake := newFakeGitHub(t, routes)

	repositories, err := client.Repositories(t.Context(), testOwner)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if got := repoNames(repositories); !slices.Equal(got, []string{"first", "second", "third"}) {
		t.Errorf("repositories = %v, want [first second third]", got)
	}
	requirePaths(t, fake, usersPath, orgReposPath, orgReposPath, orgReposPath)
}

func TestRepositoriesFailureOnALaterPageDiscardsEarlierPages(t *testing.T) {
	routes := organisationRoutes()
	routes[orgReposPath] = func(attempt int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "" {
			respond(http.StatusInternalServerError, "boom")(attempt, w, r)
			return
		}
		w.Header().Set("Link", "<"+serverURL(r)+orgReposPath+`?page=2>; rel="next"`)
		writeJSON(w, []map[string]any{repoJSON("first", nil)})
	}
	client, _ := newFakeGitHub(t, routes)

	repositories, err := client.Repositories(t.Context(), testOwner)

	requireFailure(t, err, github.ErrStatus)
	if repositories != nil {
		t.Errorf("repositories = %+v, want none alongside an error", repositories)
	}
	want := "listing repositories of " + testOwner + ": " + github.ErrStatus.Error() + ": 500 boom"
	if err.Error() != want {
		t.Errorf("err = %q, want %q", err, want)
	}
}

func TestRepositoriesEscapesTheOwnerInEveryPath(t *testing.T) {
	owner := "a b/c"
	routes := map[string]handler{
		"/users/a%20b%2Fc":      respondJSON(account(owner, "Organization")),
		"/orgs/a%20b%2Fc/repos": respondJSON([]map[string]any{}),
	}
	client, fake := newFakeGitHub(t, routes)

	repositories, err := client.Repositories(t.Context(), owner)

	if err != nil || len(repositories) != 0 {
		t.Fatalf("Repositories = %+v, %v; want no repositories and no error", repositories, err)
	}
	requirePaths(t, fake, "/users/a%20b%2Fc", "/orgs/a%20b%2Fc/repos")
}

func TestRepositoriesRetriesATransientStatusOnEveryKindOfRequest(t *testing.T) {
	for _, path := range []string{usersPath, tokenAccountPath, userReposPath} {
		for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
			t.Run(strconv.Itoa(status)+" on "+path, func(t *testing.T) {
				routes := userRoutes(testOwner, repoJSON("project", map[string]any{"owner": account(testOwner, "User")}))
				routes[path] = failThenServe(1, status, routes[path])
				client, fake := newFakeGitHub(t, routes)

				repositories, err := client.Repositories(t.Context(), testOwner)

				if err != nil || len(repositories) != 1 {
					t.Fatalf("Repositories = %+v, %v; want the one repository", repositories, err)
				}
				if got := fake.Count(path); got != 2 {
					t.Errorf("%s requested %d times, want 2", path, got)
				}
				requireBackoffs(t, fake, 1)
			})
		}
	}
}

func TestRepositoriesGivesUpAfterThreeAttemptsAndNamesTheFailedRequest(t *testing.T) {
	cases := []struct {
		name   string
		path   string
		prefix string
		status int
	}{
		{"owner lookup", usersPath, "looking up " + testOwner, http.StatusBadGateway},
		{"token account lookup", tokenAccountPath, "looking up the token's account", http.StatusServiceUnavailable},
		{"listing page", userReposPath, "listing repositories of " + testOwner, http.StatusGatewayTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := userRoutes(testOwner)
			routes[tc.path] = respond(tc.status, "  upstream timed out\n")
			client, fake := newFakeGitHub(t, routes)

			repositories, err := client.Repositories(t.Context(), testOwner)

			requireFailure(t, err, github.ErrStatus)
			if repositories != nil {
				t.Errorf("repositories = %+v, want none alongside an error", repositories)
			}
			want := tc.prefix + ": " + github.ErrStatus.Error() + ": " + strconv.Itoa(tc.status) + " upstream timed out"
			if err.Error() != want {
				t.Errorf("err = %q, want %q", err, want)
			}
			if got := fake.Count(tc.path); got != 3 {
				t.Errorf("%s requested %d times, want 3", tc.path, got)
			}
			requireBackoffs(t, fake, 1, 2)
		})
	}
}

func TestRepositoriesRejectsMalformedJSONWithoutRetrying(t *testing.T) {
	cases := []struct {
		is     func(error) bool
		name   string
		path   string
		body   string
		prefix string
	}{
		{isSyntaxError, "owner lookup", usersPath, "this is not json", "decoding the response to looking up " + testOwner},
		{isSyntaxError, "token account lookup", tokenAccountPath, `{"login":`, "decoding the response to looking up the token's account"},
		{isTypeError, "listing page", userReposPath, `{}`, "decoding repositories of " + testOwner},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := userRoutes(testOwner)
			routes[tc.path] = respond(http.StatusOK, tc.body)
			client, fake := newFakeGitHub(t, routes)

			repositories, err := client.Repositories(t.Context(), testOwner)

			if err == nil || !tc.is(err) {
				t.Fatalf("err = %v, want the JSON decoding error", err)
			}
			if !strings.HasPrefix(err.Error(), tc.prefix+": ") {
				t.Errorf("err = %q, want it to start with %q", err, tc.prefix+": ")
			}
			if repositories != nil {
				t.Errorf("repositories = %+v, want none alongside an error", repositories)
			}
			if got := fake.Count(tc.path); got != 1 {
				t.Errorf("%s requested %d times, want 1", tc.path, got)
			}
		})
	}
}

func TestRepositoriesWithACancelledContextMakeNoRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, organisationRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	repositories, err := client.Repositories(ctx, testOwner)

	requireFailure(t, err, context.Canceled)
	if repositories != nil {
		t.Errorf("repositories = %+v, want none alongside an error", repositories)
	}
	requirePaths(t, fake)
}
