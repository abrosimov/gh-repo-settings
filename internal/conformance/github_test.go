//go:build unit

package conformance_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	testToken = "test-token-value"

	defaultBranch = "main"
	dotGitHubSHA  = "sha-dotgithub"
	docsSHA       = "sha-docs"

	headSHA = "sha-head"
	pullSHA = "sha-pull"

	usersPath            = "/users/" + testOwner
	tokenAccountPath     = "/user"
	userReposPath        = "/user/repos"
	orgReposPath         = "/orgs/" + testOwner + "/repos"
	projectRootPath      = "/repos/" + testOwner + "/project/git/trees/" + defaultBranch
	projectDotGitHubPath = "/repos/" + testOwner + "/project/git/trees/" + dotGitHubSHA
)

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
	paths := make([]string, 0, len(f.Requests()))
	for _, request := range f.Requests() {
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

func newFakeGitHub(t *testing.T, routes map[string]handler) (*conformance.GitHubClient, *fakeGitHub) {
	t.Helper()
	fake, server := startFakeGitHub(t, routes)
	return conformance.NewGitHubClient(server.Client(), server.URL, testToken, fake.Backoff), fake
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

func failThenServe(failures, status int, next handler) handler {
	return func(attempt int, w http.ResponseWriter, r *http.Request) {
		if attempt <= failures {
			respond(status, "bad gateway")(attempt, w, r)
			return
		}
		next(attempt-failures, w, r)
	}
}

type treeEntryJSON struct {
	Path string `json:"path"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

func blobEntry(path string) treeEntryJSON {
	return treeEntryJSON{Path: path, Type: "blob", SHA: "sha-" + path}
}

func treeEntry(path, sha string) treeEntryJSON {
	return treeEntryJSON{Path: path, Type: "tree", SHA: sha}
}

func commitEntry(path string) treeEntryJSON {
	return treeEntryJSON{Path: path, Type: "commit", SHA: "sha-" + path}
}

func treeJSON(entries ...treeEntryJSON) map[string]any {
	if entries == nil {
		entries = []treeEntryJSON{}
	}
	return map[string]any{"tree": entries}
}

func account(login, accountType string) map[string]any {
	return map[string]any{"login": login, "type": accountType}
}

func repoJSON(name string, overrides map[string]any) map[string]any {
	repo := map[string]any{
		"name":           name,
		"owner":          account(testOwner, "Organization"),
		"fork":           false,
		"archived":       false,
		"license":        map[string]any{"spdx_id": conformance.RequiredLicence},
		"default_branch": defaultBranch,
	}
	maps.Copy(repo, overrides)
	return repo
}

func treeAt(repo, ref string) string {
	return "/repos/" + testOwner + "/" + repo + "/git/trees/" + ref
}

func rootTreeOf(repo string) string {
	return treeAt(repo, defaultBranch)
}

func repoPath(repo string) string {
	return "/repos/" + testOwner + "/" + repo
}

func rulesPathOf(repo string) string { return repoPath(repo) + "/rules/branches/" + defaultBranch }

func refPathOf(repo string) string { return repoPath(repo) + "/git/ref/heads/" + defaultBranch }

func runsPathOf(repo string) string { return repoPath(repo) + "/actions/runs" }

func pullsPathOf(repo string) string { return repoPath(repo) + "/pulls" }

func jobsPathOf(repo string, runID int) string {
	return runsPathOf(repo) + "/" + strconv.Itoa(runID) + "/jobs"
}

type commitJobs struct {
	sha   string
	names []string
}

func jobsOf(sha string, names ...string) commitJobs {
	return commitJobs{sha: sha, names: names}
}

// gate is what GitHub answers about a repository's default branch gate. A commit of commits has the workflow
// run whose ID is its position plus one; a nil pulls handler leaves the closed pull requests unrouted, so
// a request for them fails the test.
type gate struct {
	pulls   handler
	head    string
	rules   []map[string]any
	commits []commitJobs
}

func passingGate() gate {
	return gate{head: headSHA, rules: []map[string]any{}, commits: []commitJobs{jobsOf(headSHA, "required")}}
}

func statusRule(contexts ...string) map[string]any {
	checks := make([]map[string]string, 0, len(contexts))
	for _, name := range contexts {
		checks = append(checks, map[string]string{"context": name})
	}
	return map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}
}

func jobsPage(runID int, names []string) map[string]any {
	jobs := make([]map[string]any, 0, len(names))
	for i, name := range names {
		jobs = append(jobs, map[string]any{"id": runID*100 + i, "name": name, "status": "completed", "conclusion": "success"})
	}
	return map[string]any{"jobs": jobs}
}

func runsHandler(commits []commitJobs) handler {
	return func(_ int, w http.ResponseWriter, r *http.Request) {
		runs := []map[string]any{}
		wanted := r.URL.Query().Get("head_sha")
		for i, commit := range commits {
			if commit.sha == wanted {
				runs = append(runs, map[string]any{"id": i + 1, "name": "ci", "head_sha": commit.sha})
			}
		}
		writeJSON(w, map[string]any{"workflow_runs": runs})
	}
}

func withGate(routes map[string]handler, repo string, g gate) {
	routes[rulesPathOf(repo)] = respondJSON(g.rules)
	routes[refPathOf(repo)] = respondJSON(map[string]any{"object": map[string]any{"sha": g.head}})
	routes[runsPathOf(repo)] = runsHandler(g.commits)
	for i, commit := range g.commits {
		routes[jobsPathOf(repo, i+1)] = respondJSON(jobsPage(i+1, commit.names))
	}
	if g.pulls != nil {
		routes[pullsPathOf(repo)] = g.pulls
	}
}

func closedPull(number int, sha, updatedAt, mergedAt string) map[string]any {
	pull := map[string]any{
		"number":     number,
		"updated_at": updatedAt,
		"merged_at":  nil,
		"head":       map[string]any{"ref": "feature-" + strconv.Itoa(number), "sha": sha},
	}
	if mergedAt != "" {
		pull["merged_at"] = mergedAt
	}
	return pull
}

func pagedPulls(pages ...[]map[string]any) handler {
	return func(_ int, w http.ResponseWriter, r *http.Request) {
		index := 0
		if page := r.URL.Query().Get("page"); page != "" {
			number, err := strconv.Atoi(page)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			index = number - 1
		}
		if index+1 < len(pages) {
			w.Header().Set("Link", "<"+serverURL(r)+r.URL.Path+"?page="+strconv.Itoa(index+2)+`>; rel="next"`)
		}
		writeJSON(w, pages[index])
	}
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

func withRootTrees(routes map[string]handler, names ...string) {
	for _, name := range names {
		routes[rootTreeOf(name)] = respondJSON(treeJSON(blobEntry("README.md")))
		withGate(routes, name, passingGate())
	}
}

func withProjectTrees(routes map[string]handler) {
	routes[projectRootPath] = respondJSON(treeJSON(blobEntry("README.md"), treeEntry(".github", dotGitHubSHA)))
	routes[projectDotGitHubPath] = respondJSON(treeJSON(blobEntry("FUNDING.yml")))
	withGate(routes, "project", passingGate())
}

func projectRoutes() map[string]handler {
	routes := userRoutes(testOwner, repoJSON("project", nil))
	withProjectTrees(routes)
	return routes
}

func headGatePaths(repo string) []string {
	return []string{rulesPathOf(repo), refPathOf(repo), runsPathOf(repo), jobsPathOf(repo, 1)}
}

func projectPaths() []string {
	return append([]string{usersPath, tokenAccountPath, userReposPath, projectRootPath, projectDotGitHubPath}, headGatePaths("project")...)
}

func listRepositories(t *testing.T, client *conformance.GitHubClient) ([]conformance.Repository, error) {
	t.Helper()
	return client.Repositories(t.Context(), testOwner)
}

func repoNames(repositories []conformance.Repository) []string {
	names := make([]string, 0, len(repositories))
	for i := range repositories {
		names = append(names, repositories[i].Name)
	}
	return names
}

func sameRepository(got, want conformance.Repository) bool {
	return got.Owner == want.Owner && got.Name == want.Name && got.Licence == want.Licence && got.DefaultBranch == want.DefaultBranch &&
		got.Fork == want.Fork && got.Archived == want.Archived && got.Empty == want.Empty &&
		slices.Equal(got.Root, want.Root) && slices.Equal(got.DotGitHub, want.DotGitHub) && slices.Equal(got.Docs, want.Docs) &&
		slices.Equal(got.RequiredChecks, want.RequiredChecks) && slices.Equal(got.ReportedChecks, want.ReportedChecks)
}

func requireProject(t *testing.T, repositories []conformance.Repository) {
	t.Helper()
	want := conformance.Repository{
		Owner:          testOwner,
		Name:           "project",
		DefaultBranch:  defaultBranch,
		Licence:        conformance.RequiredLicence,
		Root:           []conformance.Entry{file("README.md"), directory(".github")},
		DotGitHub:      []conformance.Entry{file("FUNDING.yml")},
		RequiredChecks: []string{"required"},
		ReportedChecks: []string{"required"},
	}
	if len(repositories) != 1 || !sameRepository(repositories[0], want) {
		t.Fatalf("repositories = %+v, want [%+v]", repositories, want)
	}
}

func requireFailure(t *testing.T, repositories []conformance.Repository, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if repositories != nil {
		t.Errorf("repositories = %+v, want none alongside an error", repositories)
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

func isSyntaxError(err error) bool {
	_, ok := errors.AsType[*json.SyntaxError](err)
	return ok
}

func isTypeError(err error) bool {
	_, ok := errors.AsType[*json.UnmarshalTypeError](err)
	return ok
}

func TestRepositoriesAreListedWithTheirTreesAndTheirGate(t *testing.T) {
	routes := organisationRoutes(repoJSON("alpha", nil), repoJSON("beta", nil))
	withRootTrees(routes, "alpha", "beta")
	client, fake := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if got := repoNames(repositories); !slices.Equal(got, []string{"alpha", "beta"}) {
		t.Errorf("repositories = %v, want [alpha beta]", got)
	}
	want := append([]string{usersPath, orgReposPath, rootTreeOf("alpha")}, headGatePaths("alpha")...)
	want = append(append(want, rootTreeOf("beta")), headGatePaths("beta")...)
	requirePaths(t, fake, want...)
}

func TestRepositoriesTakeTheRequestedOwnerWhateverTheListingSaysOfIt(t *testing.T) {
	routes := userRoutes("Abrosimov", repoJSON("Cased", map[string]any{"owner": account("ABROSIMOV", "User")}))
	withRootTrees(routes, "Cased")
	client, _ := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil || len(repositories) != 1 {
		t.Fatalf("Repositories = %+v, %v; want one repository", repositories, err)
	}
	if repositories[0].Owner != testOwner {
		t.Errorf("Owner = %q, want the requested %q", repositories[0].Owner, testOwner)
	}
}

func TestRepositoriesMapsTheLicenceOfEachRepository(t *testing.T) {
	routes := organisationRoutes(
		repoJSON("mit", map[string]any{"license": map[string]any{"spdx_id": "MIT"}}),
		repoJSON("unlicensed", map[string]any{"license": nil}),
		repoJSON("null-spdx", map[string]any{"license": map[string]any{"spdx_id": nil}}),
	)
	withRootTrees(routes, "mit", "unlicensed", "null-spdx")
	client, _ := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if len(repositories) != 3 {
		t.Fatalf("got %d repositories, want 3: %+v", len(repositories), repositories)
	}
	for i, want := range []string{"MIT", "", ""} {
		if repositories[i].Licence != want {
			t.Errorf("%s licence = %q, want %q", repositories[i].Name, repositories[i].Licence, want)
		}
	}
}

func TestRepositoriesMakeNoTreeOrChecksRequestsForForksAndArchivedRepositories(t *testing.T) {
	cases := map[string]map[string]any{
		"fork":               {"fork": true},
		"archived":           {"archived": true},
		"archived fork":      {"fork": true, "archived": true},
		"licence still read": {"fork": true, "license": map[string]any{"spdx_id": "MIT"}},
	}
	for name, overrides := range cases {
		t.Run(name, func(t *testing.T) {
			client, fake := newFakeGitHub(t, organisationRoutes(repoJSON("skipped", overrides)))

			repositories, err := listRepositories(t, client)

			if err != nil {
				t.Fatalf("Repositories: %v", err)
			}
			if len(repositories) != 1 || !repositories[0].Skipped() || repositories[0].Name != "skipped" {
				t.Fatalf("repositories = %+v, want the one skipped repository", repositories)
			}
			if got, want := repositories[0].Fork, overrides["fork"] == true; got != want {
				t.Errorf("Fork = %t, want %t", got, want)
			}
			if got, want := repositories[0].Archived, overrides["archived"] == true; got != want {
				t.Errorf("Archived = %t, want %t", got, want)
			}
			if repositories[0].Root != nil || repositories[0].DotGitHub != nil || repositories[0].Docs != nil {
				t.Errorf("a skipped repository carries trees: %+v", repositories[0])
			}
			if repositories[0].RequiredChecks != nil || repositories[0].ReportedChecks != nil {
				t.Errorf("a skipped repository carries checks: %+v", repositories[0])
			}
			requirePaths(t, fake, usersPath, orgReposPath)
		})
	}
}

func TestRepositoriesTakesAnEmptyRepositoryAsEmptyAndGoesOn(t *testing.T) {
	routes := organisationRoutes(repoJSON("empty", nil), repoJSON("full", nil))
	routes[rootTreeOf("empty")] = respond(http.StatusConflict, `{"message":"Git Repository is empty."}`)
	withRootTrees(routes, "full")
	client, fake := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	if got := repoNames(repositories); !slices.Equal(got, []string{"empty", "full"}) {
		t.Fatalf("repositories = %v, want [empty full]", got)
	}
	empty := repositories[0]
	if !empty.Empty || !empty.Skipped() {
		t.Errorf("empty repository = %+v, want Empty and skipped", empty)
	}
	if empty.Root != nil || empty.DotGitHub != nil || empty.Docs != nil || empty.RequiredChecks != nil || empty.ReportedChecks != nil {
		t.Errorf("empty repository carries trees or checks: %+v", empty)
	}
	if want := []conformance.Entry{file("README.md")}; !slices.Equal(repositories[1].Root, want) {
		t.Errorf("full repository Root = %+v, want %+v", repositories[1].Root, want)
	}
	want := append([]string{usersPath, orgReposPath, rootTreeOf("empty"), rootTreeOf("full")}, headGatePaths("full")...)
	requirePaths(t, fake, want...)
}

func TestRepositoriesReportsAnUnreadableTreeWhereverItIsRefused(t *testing.T) {
	trees := []struct {
		name string
		path string
	}{
		{"root tree", rootTreeOf("hidden")},
		{".github tree", treeAt("hidden", dotGitHubSHA)},
		{"docs tree", treeAt("hidden", docsSHA)},
	}
	for _, tree := range trees {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(tree.name+" "+strconv.Itoa(status), func(t *testing.T) {
				routes := organisationRoutes(repoJSON("first", nil), repoJSON("hidden", nil))
				withRootTrees(routes, "first")
				routes[rootTreeOf("hidden")] = respondJSON(treeJSON(treeEntry(".github", dotGitHubSHA), treeEntry("docs", docsSHA)))
				routes[treeAt("hidden", dotGitHubSHA)] = respondJSON(treeJSON())
				routes[treeAt("hidden", docsSHA)] = respondJSON(treeJSON())
				routes[tree.path] = respond(status, `{"message":"refused"}`)
				client, fake := newFakeGitHub(t, routes)

				repositories, err := listRepositories(t, client)

				requireFailure(t, repositories, err, conformance.ErrContentsUnreadable)
				if want := testOwner + "/hidden: " + conformance.ErrContentsUnreadable.Error(); err.Error() != want {
					t.Errorf("err = %q, want %q", err, want)
				}
				if errors.Is(err, github.ErrStatus) {
					t.Errorf("err = %v, want it not to be reported as an unexpected status", err)
				}
				if got := fake.Count(tree.path); got != 1 {
					t.Errorf("%s requested %d times, want 1", tree.path, got)
				}
				if got := fake.Count(rulesPathOf("hidden")); got != 0 {
					t.Errorf("the gate of the unreadable repository was read %d times, want 0", got)
				}
				requireBackoffs(t, fake)
			})
		}
	}
}

func TestRepositoriesReadsTheGitHubAndDocsTreesBySHAAndMapsEntries(t *testing.T) {
	routes := organisationRoutes(repoJSON("project", nil))
	routes[rootTreeOf("project")] = respondJSON(treeJSON(
		blobEntry("CONTRIBUTING.md"),
		treeEntry("src", "sha-src"),
		commitEntry("vendored"),
		treeEntryJSON{Path: "mystery", Type: "tag", SHA: "sha-mystery"},
		blobEntry("zeta.txt"),
		treeEntry(".github", dotGitHubSHA),
		treeEntry("docs", docsSHA),
	))
	routes[treeAt("project", dotGitHubSHA)] = respondJSON(treeJSON(
		treeEntry("ISSUE_TEMPLATE", "sha-issue-template"), blobEntry("FUNDING.yml"), commitEntry("nested-submodule"),
	))
	routes[treeAt("project", docsSHA)] = respondJSON(treeJSON(blobEntry("SECURITY.md")))
	withGate(routes, "project", passingGate())
	client, fake := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	want := conformance.Repository{
		Owner:         testOwner,
		Name:          "project",
		DefaultBranch: defaultBranch,
		Licence:       conformance.RequiredLicence,
		Root: []conformance.Entry{
			file("CONTRIBUTING.md"), directory("src"), file("zeta.txt"), directory(".github"), directory("docs"),
		},
		DotGitHub:      []conformance.Entry{directory("ISSUE_TEMPLATE"), file("FUNDING.yml")},
		Docs:           []conformance.Entry{file("SECURITY.md")},
		RequiredChecks: []string{"required"},
		ReportedChecks: []string{"required"},
	}
	if len(repositories) != 1 || !sameRepository(repositories[0], want) {
		t.Errorf("repositories = %+v, want [%+v]: submodules and unknown types ignored, order kept", repositories, want)
	}
	requirePaths(t, fake, append([]string{usersPath, orgReposPath, rootTreeOf("project"), treeAt("project", dotGitHubSHA),
		treeAt("project", docsSHA)}, headGatePaths("project")...)...)
}

func TestRepositoriesDoesNotReadSubtreesThatAreAbsentOrNotTrees(t *testing.T) {
	cases := []struct {
		root          map[string]any
		name          string
		wantDotGitHub bool
	}{
		{name: "neither exists", root: treeJSON(blobEntry("README.md"))},
		{name: "both are files", root: treeJSON(blobEntry(".github"), blobEntry("docs"))},
		{name: "both are submodules", root: treeJSON(commitEntry(".github"), commitEntry("docs"))},
		{name: "only .github exists", root: treeJSON(treeEntry(".github", dotGitHubSHA)), wantDotGitHub: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := organisationRoutes(repoJSON("project", nil))
			routes[rootTreeOf("project")] = respondJSON(tc.root)
			routes[treeAt("project", dotGitHubSHA)] = respondJSON(treeJSON(blobEntry("FUNDING.yml")))
			withGate(routes, "project", passingGate())
			client, fake := newFakeGitHub(t, routes)

			repositories, err := listRepositories(t, client)

			if err != nil {
				t.Fatalf("Repositories: %v", err)
			}
			if len(repositories) != 1 {
				t.Fatalf("got %d repositories, want 1", len(repositories))
			}
			if repositories[0].Docs != nil {
				t.Errorf("Docs = %+v, want nil", repositories[0].Docs)
			}
			if tc.wantDotGitHub != (repositories[0].DotGitHub != nil) {
				t.Errorf("DotGitHub = %+v, want it read: %t", repositories[0].DotGitHub, tc.wantDotGitHub)
			}
			wantPaths := []string{usersPath, orgReposPath, rootTreeOf("project")}
			if tc.wantDotGitHub {
				wantPaths = append(wantPaths, treeAt("project", dotGitHubSHA))
			}
			requirePaths(t, fake, append(wantPaths, headGatePaths("project")...)...)
		})
	}
}

func TestRepositoriesEscapesEachSegmentOfADefaultBranchInEveryPath(t *testing.T) {
	escaped := "release/1.0%20beta/q%3Fx%23y%25"
	repo := repoPath("project")
	routes := organisationRoutes(repoJSON("project", map[string]any{"default_branch": "release/1.0 beta/q?x#y%"}))
	routes[treeAt("project", escaped)] = respondJSON(treeJSON())
	routes[repo+"/rules/branches/"+escaped] = respondJSON([]map[string]any{})
	routes[repo+"/git/ref/heads/"+escaped] = respondJSON(map[string]any{"object": map[string]any{"sha": headSHA}})
	routes[runsPathOf("project")] = runsHandler([]commitJobs{jobsOf(headSHA, "required")})
	routes[jobsPathOf("project", 1)] = respondJSON(jobsPage(1, []string{"required"}))
	client, fake := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil || len(repositories) != 1 {
		t.Fatalf("Repositories = %+v, %v; want one repository and no error", repositories, err)
	}
	requirePaths(t, fake, usersPath, orgReposPath, treeAt("project", escaped), repo+"/rules/branches/"+escaped,
		repo+"/git/ref/heads/"+escaped, runsPathOf("project"), jobsPathOf("project", 1))
}

func TestRepositoriesSendsEveryRequestAsAnAuthorisedGet(t *testing.T) {
	t.Run("user owner", func(t *testing.T) {
		client, fake := newFakeGitHub(t, projectRoutes())

		repositories, err := listRepositories(t, client)

		if err != nil {
			t.Fatalf("Repositories: %v", err)
		}
		requireProject(t, repositories)
		requirePaths(t, fake, projectPaths()...)
		requireAuthorisedGets(t, fake.Requests())
	})

	t.Run("organisation owner with a merged pull request to read", func(t *testing.T) {
		routes := organisationRoutes(repoJSON("project", nil))
		routes[rootTreeOf("project")] = respondJSON(treeJSON())
		withGate(routes, "project", fullGate())
		client, fake := newFakeGitHub(t, routes)

		if _, err := listRepositories(t, client); err != nil {
			t.Fatalf("Repositories: %v", err)
		}

		want := append([]string{usersPath, orgReposPath, rootTreeOf("project")}, headGatePaths("project")...)
		want = append(want, pullsPathOf("project"), runsPathOf("project"), jobsPathOf("project", 2))
		requirePaths(t, fake, want...)
		requireAuthorisedGets(t, fake.Requests())
	})
}

func requireGate(t *testing.T, repositories []conformance.Repository, wantRequired, wantReported []string) {
	t.Helper()
	if len(repositories) != 1 {
		t.Fatalf("got %d repositories, want 1: %+v", len(repositories), repositories)
	}
	if got := repositories[0].RequiredChecks; !slices.Equal(got, wantRequired) {
		t.Errorf("RequiredChecks = %q, want %q", got, wantRequired)
	}
	if got := repositories[0].ReportedChecks; !slices.Equal(got, wantReported) {
		t.Errorf("ReportedChecks = %q, want %q", got, wantReported)
	}
}

func projectWithGate(t *testing.T, g gate) (*fakeGitHub, []conformance.Repository, error) {
	t.Helper()
	routes := organisationRoutes(repoJSON("project", nil))
	routes[rootTreeOf("project")] = respondJSON(treeJSON())
	withGate(routes, "project", g)
	client, fake := newFakeGitHub(t, routes)
	repositories, err := listRepositories(t, client)
	return fake, repositories, err
}

func unreportedChecks(repositories []conformance.Repository) []conformance.Violation {
	var found []conformance.Violation
	for _, violation := range conformance.Check(repositories).Violations {
		if violation.Rule == conformance.RuleUnreportedChecks {
			found = append(found, violation)
		}
	}
	return found
}

func fullGate() gate {
	return gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint")},
		commits: []commitJobs{jobsOf(headSHA, "required"), jobsOf(pullSHA, "lint")},
		pulls:   pagedPulls([]map[string]any{closedPull(7, pullSHA, "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z")}),
	}
}

func TestRepositoriesReadsNoPullRequestWhenTheHeadReportsEveryRequiredCheck(t *testing.T) {
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint", "required")},
		commits: []commitJobs{jobsOf(headSHA, "required", "lint", "lint", "build")},
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"lint", "required"}, []string{"build", "lint", "required"})
	if got := fake.Count(pullsPathOf("project")); got != 0 {
		t.Errorf("closed pull requests requested %d times, want 0", got)
	}
	if found := unreportedChecks(repositories); len(found) != 0 {
		t.Errorf("violations = %+v, want none", found)
	}
}

func TestRepositoriesFallBackToTheLastMergedPullRequestWhenTheHeadLacksACheck(t *testing.T) {
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint")},
		commits: []commitJobs{jobsOf(headSHA, "required", "build"), jobsOf(pullSHA, "lint", "build")},
		pulls:   pagedPulls([]map[string]any{closedPull(7, pullSHA, "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z")}),
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"lint", "required"}, []string{"build", "lint", "required"})
	if found := unreportedChecks(repositories); len(found) != 0 {
		t.Errorf("violations = %+v, want none: the merged pull request ran lint", found)
	}
	requests := fake.Requests()
	if got := requests[len(requests)-3].Path; got != pullsPathOf("project") {
		t.Errorf("paths = %v, want the closed pull requests read after the head's jobs", fake.Paths())
	}
	if got := requests[len(requests)-2].Query.Get("head_sha"); got != pullSHA {
		t.Errorf("runs of the pull request requested for %q, want %q", got, pullSHA)
	}
}

func TestRepositoriesNamesTheRequiredCheckThatNeitherCommitReports(t *testing.T) {
	merged := closedPull(7, pullSHA, "2026-01-02T00:00:00Z", "2026-01-02T00:00:00Z")
	unmerged := []map[string]any{
		closedPull(7, pullSHA, "2026-01-02T00:00:00Z", ""),
		closedPull(6, "sha-six", "2026-01-01T00:00:00Z", ""),
	}
	cases := []struct {
		name    string
		pulls   handler
		commits []commitJobs
	}{
		{
			name:    "the merged pull request lacks it too",
			commits: []commitJobs{jobsOf(headSHA, "lint"), jobsOf(pullSHA, "test")},
			pulls:   pagedPulls([]map[string]any{merged}),
		},
		{
			name:    "no pull request was ever merged",
			commits: []commitJobs{jobsOf(headSHA, "lint")},
			pulls:   pagedPulls([]map[string]any{}),
		},
		{
			name:    "every closed pull request was closed unmerged",
			commits: []commitJobs{jobsOf(headSHA, "lint")},
			pulls:   pagedPulls(unmerged),
		},
		{
			name:    "the head has no workflow run at all",
			commits: []commitJobs{jobsOf("sha-elsewhere", "required")},
			pulls:   pagedPulls([]map[string]any{}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := gate{head: headSHA, rules: []map[string]any{}, commits: tc.commits, pulls: tc.pulls}

			_, repositories, err := projectWithGate(t, g)

			if err != nil {
				t.Fatalf("Repositories: %v", err)
			}
			found := unreportedChecks(repositories)
			if len(found) != 1 || !strings.HasPrefix(found[0].Detail, "required reported by no GitHub Actions job on the head of main") {
				t.Errorf("violations = %+v, want one naming required", found)
			}
		})
	}
}

func TestRepositoriesAddsTheContextsOfEveryStatusRuleToTheBaselineSortedWithoutDuplicates(t *testing.T) {
	g := gate{
		head: headSHA,
		rules: []map[string]any{
			{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}},
			statusRule("test", "lint", "required"),
			{"type": "deletion", "parameters": map[string]any{"required_status_checks": []map[string]string{{"context": "decoy"}}}},
			statusRule("lint", "Zeta"),
		},
		commits: []commitJobs{jobsOf(headSHA, "Zeta", "lint", "required", "test")},
	}

	_, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"Zeta", "lint", "required", "test"}, []string{"Zeta", "lint", "required", "test"})
}

func TestRepositoriesRequireTheGateCheckWhateverTheRulesetsList(t *testing.T) {
	cases := []struct {
		name  string
		rules []map[string]any
		want  []string
	}{
		{"the rules list nothing", []map[string]any{}, []string{"required"}},
		{"the rules list another check", []map[string]any{statusRule("lint")}, []string{"lint", "required"}},
		{"the rules list the gate check themselves", []map[string]any{statusRule("required")}, []string{"required"}},
		{"the rules list both, twice over", []map[string]any{statusRule("required", "lint"), statusRule("lint")}, []string{"lint", "required"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := gate{head: headSHA, rules: tc.rules, commits: []commitJobs{jobsOf(headSHA, "lint", "required")}}

			_, repositories, err := projectWithGate(t, g)

			if err != nil {
				t.Fatalf("Repositories: %v", err)
			}
			requireGate(t, repositories, tc.want, []string{"lint", "required"})
		})
	}
}

func TestRepositoriesPicksTheLastMergedPullRequestByMergeTimeNotByUpdateOrder(t *testing.T) {
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint")},
		commits: []commitJobs{jobsOf(headSHA, "required"), jobsOf("sha-merged-last", "lint")},
		pulls: pagedPulls([]map[string]any{
			closedPull(9, "sha-closed-unmerged", "2026-01-05T13:00:00Z", ""),
			closedPull(8, "sha-merged-early-updated-late", "2026-01-05T12:00:00Z", "2026-01-05T08:00:00Z"),
			closedPull(7, "sha-merged-last", "2026-01-05T11:00:00Z", "2026-01-05T11:00:00Z"),
			closedPull(6, "sha-ancient", "2026-01-05T07:00:00Z", "2026-01-05T07:00:00Z"),
		}),
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"lint", "required"}, []string{"lint", "required"})
	var asked []string
	for _, request := range fake.Requests() {
		if request.Path == runsPathOf("project") {
			asked = append(asked, request.Query.Get("head_sha"))
		}
	}
	if !slices.Equal(asked, []string{headSHA, "sha-merged-last"}) {
		t.Errorf("runs requested for %q, want the head and then the pull request merged last", asked)
	}
}

func TestRepositoriesStopsPagingOnceAPullRequestWasUpdatedBeforeTheLatestMerge(t *testing.T) {
	pageOne := []map[string]any{
		closedPull(8, "sha-eight", "2026-01-05T12:00:00Z", "2026-01-05T08:00:00Z"),
		closedPull(7, pullSHA, "2026-01-05T11:00:00Z", "2026-01-05T11:00:00Z"),
		closedPull(6, "sha-six", "2026-01-05T07:00:00Z", "2026-01-05T07:00:00Z"),
	}
	pageTwo := []map[string]any{closedPull(5, "sha-five", "2026-01-05T06:00:00Z", "2026-01-05T06:00:00Z")}
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint")},
		commits: []commitJobs{jobsOf(headSHA, "required"), jobsOf(pullSHA, "lint")},
		pulls:   pagedPulls(pageOne, pageTwo),
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"lint", "required"}, []string{"lint", "required"})
	if got := fake.Count(pullsPathOf("project")); got != 1 {
		t.Errorf("closed pull requests requested %d times, want 1: the second page cannot hold a later merge", got)
	}
}

func TestRepositoriesPagesOnWhileEveryPullRequestWasUpdatedAfterTheLatestMerge(t *testing.T) {
	pageOne := []map[string]any{
		closedPull(9, "sha-nine", "2026-01-05T13:00:00Z", ""),
		closedPull(8, "sha-eight", "2026-01-05T12:00:00Z", "2026-01-05T08:00:00Z"),
	}
	pageTwo := []map[string]any{
		closedPull(7, pullSHA, "2026-01-05T11:00:00Z", "2026-01-05T11:00:00Z"),
		closedPull(6, "sha-six", "2026-01-05T07:00:00Z", "2026-01-05T07:00:00Z"),
	}
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{statusRule("lint")},
		commits: []commitJobs{jobsOf(headSHA, "required"), jobsOf(pullSHA, "lint")},
		pulls:   pagedPulls(pageOne, pageTwo),
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"lint", "required"}, []string{"lint", "required"})
	if got := fake.Count(pullsPathOf("project")); got != 2 {
		t.Errorf("closed pull requests requested %d times, want 2", got)
	}
}

func TestRepositoriesReadsEveryClosedPageWhenNoPullRequestWasMerged(t *testing.T) {
	g := gate{
		head:    headSHA,
		rules:   []map[string]any{},
		commits: []commitJobs{jobsOf(headSHA, "lint")},
		pulls: pagedPulls(
			[]map[string]any{closedPull(3, "sha-three", "2026-01-03T00:00:00Z", "")},
			[]map[string]any{closedPull(2, "sha-two", "2026-01-02T00:00:00Z", "")},
			[]map[string]any{closedPull(1, "sha-one", "2026-01-01T00:00:00Z", "")},
		),
	}

	fake, repositories, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireGate(t, repositories, []string{"required"}, []string{"lint"})
	if got := fake.Count(pullsPathOf("project")); got != 3 {
		t.Errorf("closed pull requests requested %d times, want 3", got)
	}
}

func TestRepositoriesAsksForTheClosedPullRequestsIntoTheDefaultBranch(t *testing.T) {
	g := gate{head: headSHA, rules: []map[string]any{}, commits: []commitJobs{jobsOf(headSHA, "lint")}, pulls: pagedPulls([]map[string]any{})}

	fake, _, err := projectWithGate(t, g)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	var query url.Values
	for _, request := range fake.Requests() {
		if request.Path == pullsPathOf("project") {
			query = request.Query
		}
	}
	if query.Get("state") != "closed" || query.Get("base") != defaultBranch {
		t.Errorf("query = %q, want the closed pull requests into %s", query.Encode(), defaultBranch)
	}
}

func TestRepositoriesGatesEachRepositoryOnItsOwn(t *testing.T) {
	routes := organisationRoutes(repoJSON("good", nil), repoJSON("bad", nil))
	routes[rootTreeOf("good")] = respondJSON(treeJSON())
	routes[rootTreeOf("bad")] = respondJSON(treeJSON())
	withGate(routes, "good", passingGate())
	withGate(routes, "bad", gate{
		head: headSHA, rules: []map[string]any{}, commits: []commitJobs{jobsOf(headSHA, "lint")}, pulls: pagedPulls([]map[string]any{}),
	})
	client, _ := newFakeGitHub(t, routes)

	repositories, err := listRepositories(t, client)

	if err != nil || len(repositories) != 2 {
		t.Fatalf("Repositories = %+v, %v; want two repositories", repositories, err)
	}
	found := unreportedChecks(repositories)
	if len(found) != 1 || found[0].Repository != testOwner+"/bad" {
		t.Errorf("violations = %+v, want one, for the repository whose gate is unreported", found)
	}
}

type refusalTarget struct {
	name       string
	permission string
	path       string
	onlySHA    string
}

func refusalTargets() []refusalTarget {
	return []refusalTarget{
		{name: "rules", permission: "Metadata", path: rulesPathOf("project")},
		{name: "git ref", permission: "Contents", path: refPathOf("project")},
		{name: "runs of the head", permission: "Actions", path: runsPathOf("project"), onlySHA: headSHA},
		{name: "jobs of the head", permission: "Actions", path: jobsPathOf("project", 1)},
		{name: "closed pull requests", permission: "Pull requests", path: pullsPathOf("project")},
		{name: "runs of the pull request", permission: "Actions", path: runsPathOf("project"), onlySHA: pullSHA},
		{name: "jobs of the pull request", permission: "Actions", path: jobsPathOf("project", 2)},
	}
}

func refusingForSHA(sha string, refusal, normal handler) handler {
	return func(attempt int, w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("head_sha") == sha {
			refusal(attempt, w, r)
			return
		}
		normal(attempt, w, r)
	}
}

func refuseAt(t *testing.T, target refusalTarget, refusal handler) (*conformance.GitHubClient, *fakeGitHub) {
	t.Helper()
	routes := organisationRoutes(repoJSON("project", nil))
	routes[rootTreeOf("project")] = respondJSON(treeJSON())
	withGate(routes, "project", fullGate())
	if target.onlySHA != "" {
		refusal = refusingForSHA(target.onlySHA, refusal, routes[target.path])
	}
	routes[target.path] = refusal
	return newFakeGitHub(t, routes)
}

func TestRepositoriesNamesThePermissionAMissingOneRefusesAt(t *testing.T) {
	for _, target := range refusalTargets() {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(target.name+" "+strconv.Itoa(status), func(t *testing.T) {
				client, fake := refuseAt(t, target, respond(status, `{"message":"Resource not accessible by personal access token"}`))

				repositories, err := listRepositories(t, client)

				requireFailure(t, repositories, err, github.ErrPermission)
				if want := "(" + target.permission + ": read)"; !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to name %s", err, want)
				}
				if got := github.StatusOf(err); got != status {
					t.Errorf("StatusOf(err) = %d, want %d", got, status)
				}
				requireBackoffs(t, fake)
			})
		}
	}
}

func TestRepositoriesDoesNotBlameAPermissionForARateLimit(t *testing.T) {
	limited := respondWithHeaders(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"rate limit"}`)
	for _, target := range refusalTargets() {
		t.Run(target.name, func(t *testing.T) {
			client, _ := refuseAt(t, target, limited)

			repositories, err := listRepositories(t, client)

			requireFailure(t, repositories, err, github.ErrStatus)
			if errors.Is(err, github.ErrPermission) || strings.Contains(err.Error(), ": read)") {
				t.Errorf("err = %q, want no permission wording for a spent rate limit", err)
			}
		})
	}
}

func TestNewGitHubClientTrimsATrailingSlashFromTheBaseURL(t *testing.T) {
	fake, server := startFakeGitHub(t, projectRoutes())
	client := conformance.NewGitHubClient(server.Client(), server.URL+"/", testToken, fake.Backoff)

	repositories, err := listRepositories(t, client)

	if err != nil {
		t.Fatalf("Repositories: %v", err)
	}
	requireProject(t, repositories)
	requirePaths(t, fake, projectPaths()...)
}

func TestRepositoriesRetriesATransientStatusOnEveryRequestOfARepository(t *testing.T) {
	statuses := []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}
	for _, path := range projectPaths() {
		for _, status := range statuses {
			t.Run(strconv.Itoa(status)+" on "+path, func(t *testing.T) {
				routes := projectRoutes()
				routes[path] = failThenServe(1, status, routes[path])
				client, fake := newFakeGitHub(t, routes)

				repositories, err := listRepositories(t, client)

				if err != nil {
					t.Fatalf("Repositories: %v", err)
				}
				requireProject(t, repositories)
				if got := fake.Count(path); got != 2 {
					t.Errorf("%s requested %d times, want 2", path, got)
				}
				requireBackoffs(t, fake, 1)
			})
		}
	}
}

func TestRepositoriesGivesUpAfterThreeAttemptsAndNamesTheFailedRequest(t *testing.T) {
	project := testOwner + "/project"
	cases := []struct {
		name   string
		path   string
		prefix string
		status int
	}{
		{"root tree", projectRootPath, "reading the tree main of " + project, http.StatusBadGateway},
		{"subtree", projectDotGitHubPath, "reading the tree " + dotGitHubSHA + " of " + project, http.StatusServiceUnavailable},
		{"rules", rulesPathOf("project"), "listing the rules of main in " + project, http.StatusGatewayTimeout},
		{"git ref", refPathOf("project"), "reading the head of main in " + project, http.StatusBadGateway},
		{"runs", runsPathOf("project"), "listing workflow runs of " + project, http.StatusServiceUnavailable},
		{"jobs", jobsPathOf("project", 1), "listing the jobs of run 1 of " + project, http.StatusGatewayTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := projectRoutes()
			routes[tc.path] = respond(tc.status, "  upstream timed out\n")
			client, fake := newFakeGitHub(t, routes)

			repositories, err := listRepositories(t, client)

			requireFailure(t, repositories, err, github.ErrStatus)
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

func TestRepositoriesAttemptsOtherFailuresOnce(t *testing.T) {
	cases := []struct {
		want   error
		path   string
		status int
	}{
		{github.ErrStatus, projectRootPath, http.StatusInternalServerError},
		{conformance.ErrContentsUnreadable, projectRootPath, http.StatusForbidden},
		{conformance.ErrContentsUnreadable, projectRootPath, http.StatusNotFound},
		{github.ErrStatus, projectDotGitHubPath, http.StatusInternalServerError},
		{conformance.ErrContentsUnreadable, projectDotGitHubPath, http.StatusNotFound},
		{github.ErrStatus, rulesPathOf("project"), http.StatusInternalServerError},
		{github.ErrStatus, refPathOf("project"), http.StatusUnauthorized},
		{github.ErrStatus, runsPathOf("project"), http.StatusInternalServerError},
		{github.ErrStatus, jobsPathOf("project", 1), http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status)+" on "+tc.path, func(t *testing.T) {
			routes := projectRoutes()
			routes[tc.path] = respond(tc.status, `{"message":"no"}`)
			client, fake := newFakeGitHub(t, routes)

			repositories, err := listRepositories(t, client)

			requireFailure(t, repositories, err, tc.want)
			if got := fake.Count(tc.path); got != 1 {
				t.Errorf("%s requested %d times, want 1", tc.path, got)
			}
			requireBackoffs(t, fake)
		})
	}
}

func TestRepositoriesWithACancelledContextMakeNoRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, projectRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	repositories, err := client.Repositories(ctx, testOwner)

	requireFailure(t, repositories, err, context.Canceled)
	requirePaths(t, fake)
	requireBackoffs(t, fake)
}

func TestRepositoriesRejectsMalformedJSONWithoutRetrying(t *testing.T) {
	project := testOwner + "/project"
	cases := []struct {
		is     func(error) bool
		name   string
		path   string
		body   string
		prefix string
	}{
		{isSyntaxError, "root tree", projectRootPath, "{", "decoding the response to reading the tree main of " + project},
		{
			isTypeError, "subtree", projectDotGitHubPath, `{"tree":"x"}`,
			"decoding the response to reading the tree " + dotGitHubSHA + " of " + project,
		},
		{isTypeError, "rules", rulesPathOf("project"), `{}`, "decoding the rules of main in " + project},
		{isSyntaxError, "git ref", refPathOf("project"), "<html>", "decoding the response to reading the head of main in " + project},
		{isTypeError, "runs", runsPathOf("project"), `{"workflow_runs":{}}`, "decoding workflow runs of " + project},
		{isSyntaxError, "jobs", jobsPathOf("project", 1), `{"jobs":`, "decoding the jobs of run 1 of " + project},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			routes := projectRoutes()
			routes[tc.path] = respond(http.StatusOK, tc.body)
			client, fake := newFakeGitHub(t, routes)

			repositories, err := listRepositories(t, client)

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
