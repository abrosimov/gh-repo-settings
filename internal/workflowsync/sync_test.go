//go:build unit

package workflowsync_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

	"github.com/abrosimov/gh-repo-settings/fleet"
	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/fleetpolicy"
	"github.com/abrosimov/gh-repo-settings/internal/github"
	"github.com/abrosimov/gh-repo-settings/internal/workflowsync"
)

const (
	testOwner = "abrosimov"
	testRepo  = "project"
	testToken = "test-token-value"

	baselinePath  = ".github/workflows/baseline.yml"
	syncBranch    = "fleet-baseline-sync"
	scratchBranch = "fleet-baseline-sync-next"
	rendering     = "name: baseline\non: push\njobs: {}\n"
	initialHead   = "head-0"
	shortSHA      = "abcdef0"

	repoPrefix = "/repos/" + testOwner + "/" + testRepo
)

type commit struct {
	files   map[string]string
	parents []string
}

type pullState struct {
	head      string
	base      string
	title     string
	body      string
	autoMerge string
	number    int
	closed    bool
}

type logged struct {
	method string
	path   string
	query  string
	body   string
}

type hook func(f *fakeGitHub, request *logged, attempt int) (status int, body string, handled bool)

// fakeGitHub is one repository of the owner as GitHub serves it to the syncer: branches, commits with the
// files they carry, and pull requests. It records every request.
type fakeGitHub struct {
	t             *testing.T
	branches      map[string]string
	commits       map[string]*commit
	attempts      map[string]int
	hook          hook
	ownerLogin    string
	defaultBranch string
	log           []logged
	pulls         []*pullState
	pointedAtHead []string
	nextCommit    int
	mu            sync.Mutex
	archived      bool
	fork          bool
	empty         bool
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	return &fakeGitHub{
		t:             t,
		ownerLogin:    testOwner,
		defaultBranch: "main",
		branches:      map[string]string{"main": initialHead},
		commits:       map[string]*commit{initialHead: {files: map[string]string{"README.md": "readme"}}},
		attempts:      map[string]int{},
	}
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		f.t.Errorf("reading the request: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	entry := logged{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(body)}
	f.log = append(f.log, entry)
	key := r.Method + " " + r.URL.Path
	f.attempts[key]++
	if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
		f.t.Errorf("%s Authorization = %q, want the token", key, got)
	}
	if f.hook != nil {
		if status, text, handled := f.hook(f, &entry, f.attempts[key]); handled {
			w.WriteHeader(status)
			if _, err := io.WriteString(w, text); err != nil {
				f.t.Errorf("writing the response: %v", err)
			}
			return
		}
	}
	status, answer := f.route(&entry)
	w.WriteHeader(status)
	if answer != nil {
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			f.t.Errorf("encoding the response: %v", err)
		}
	}
}

func message(text string) map[string]string { return map[string]string{"message": text} }

func pullURL(number int) string {
	return "https://github.com/" + testOwner + "/" + testRepo + "/pull/" + strconv.Itoa(number)
}

// commitSHA names the n-th commit the fake makes; its first seven characters are shortSHA.
func commitSHA(n int) string { return shortSHA + "-commit-" + strconv.Itoa(n) }

func (f *fakeGitHub) route(r *logged) (status int, answer any) {
	switch r.method {
	case http.MethodGet:
		return f.routeRead(r)
	case http.MethodPost:
		switch r.path {
		case repoPrefix + "/pulls":
			return f.createPull(r.body)
		case repoPrefix + "/git/refs":
			return f.createRef(r.body)
		case "/graphql":
			return f.graphQL(r.body)
		default:
		}
	case http.MethodPatch:
		if number, ok := strings.CutPrefix(r.path, repoPrefix+"/pulls/"); ok {
			return f.closePull(number, r.body)
		}
		if branch, ok := strings.CutPrefix(r.path, repoPrefix+"/git/refs/heads/"); ok {
			return f.moveRef(branch, r.body)
		}
	case http.MethodDelete:
		if branch, ok := strings.CutPrefix(r.path, repoPrefix+"/git/refs/heads/"); ok {
			return f.deleteRef(branch)
		}
	default:
	}
	f.t.Errorf("unexpected request %s %s?%s", r.method, r.path, r.query)
	return http.StatusTeapot, message("unexpected")
}

func (f *fakeGitHub) routeRead(r *logged) (status int, answer any) {
	if r.path == repoPrefix {
		return http.StatusOK, map[string]any{
			"name": testRepo, "owner": map[string]string{"login": f.ownerLogin, "type": "Organization"},
			"fork": f.fork, "archived": f.archived, "default_branch": f.defaultBranch,
		}
	}
	if r.path == repoPrefix+"/pulls" {
		return http.StatusOK, f.listPulls(r.query)
	}
	if branch, ok := strings.CutPrefix(r.path, repoPrefix+"/git/ref/heads/"); ok {
		return f.readRef(branch)
	}
	if path, ok := strings.CutPrefix(r.path, repoPrefix+"/contents/"); ok {
		return f.readContents(path, r.query)
	}
	if sha, ok := strings.CutPrefix(r.path, repoPrefix+"/git/commits/"); ok {
		return f.readCommit(sha)
	}
	f.t.Errorf("unexpected request %s %s?%s", r.method, r.path, r.query)
	return http.StatusTeapot, message("unexpected")
}

func (f *fakeGitHub) readRef(branch string) (status int, answer any) {
	if f.empty {
		return http.StatusConflict, message("Git Repository is empty.")
	}
	sha, ok := f.branches[branch]
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	return http.StatusOK, map[string]any{"object": map[string]string{"sha": sha}}
}

func (f *fakeGitHub) readContents(path, query string) (status int, answer any) {
	ref := ""
	for pair := range strings.SplitSeq(query, "&") {
		if value, found := strings.CutPrefix(pair, "ref="); found {
			ref = value
		}
	}
	c, ok := f.commits[ref]
	if !ok {
		return http.StatusNotFound, message("No commit found for the ref " + ref)
	}
	content, ok := c.files[path]
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	return http.StatusOK, map[string]any{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
}

func (f *fakeGitHub) readCommit(sha string) (status int, answer any) {
	c, ok := f.commits[sha]
	if !ok {
		return http.StatusNotFound, message("Not Found")
	}
	parents := []map[string]string{}
	for _, parent := range c.parents {
		parents = append(parents, map[string]string{"sha": parent})
	}
	return http.StatusOK, map[string]any{"parents": parents}
}

func (f *fakeGitHub) pointAt(branch, sha string) {
	f.branches[branch] = sha
	if branch == syncBranch && sha == f.branches[f.defaultBranch] {
		f.pointedAtHead = append(f.pointedAtHead, sha)
	}
}

func (f *fakeGitHub) createRef(body string) (status int, answer any) {
	var request struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		return http.StatusBadRequest, message("bad body")
	}
	branch, ok := strings.CutPrefix(request.Ref, "refs/heads/")
	if !ok {
		return http.StatusUnprocessableEntity, message("Reference name is invalid")
	}
	if _, exists := f.branches[branch]; exists {
		return http.StatusUnprocessableEntity, message("Reference already exists")
	}
	if _, known := f.commits[request.SHA]; !known {
		return http.StatusUnprocessableEntity, message("Object does not exist")
	}
	f.pointAt(branch, request.SHA)
	return http.StatusCreated, map[string]any{"ref": request.Ref, "object": map[string]string{"sha": request.SHA}}
}

func (f *fakeGitHub) moveRef(branch, body string) (status int, answer any) {
	var request struct {
		SHA   string `json:"sha"`
		Force bool   `json:"force"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		return http.StatusBadRequest, message("bad body")
	}
	current, exists := f.branches[branch]
	if !exists {
		return http.StatusUnprocessableEntity, message("Reference does not exist")
	}
	if _, known := f.commits[request.SHA]; !known {
		return http.StatusUnprocessableEntity, message("Object does not exist")
	}
	if !request.Force && !slices.Contains(f.commits[request.SHA].parents, current) {
		return http.StatusUnprocessableEntity, message("Update is not a fast forward")
	}
	f.pointAt(branch, request.SHA)
	return http.StatusOK, map[string]any{"object": map[string]string{"sha": request.SHA}}
}

func (f *fakeGitHub) deleteRef(branch string) (status int, answer any) {
	if _, exists := f.branches[branch]; !exists {
		return http.StatusUnprocessableEntity, message("Reference does not exist")
	}
	delete(f.branches, branch)
	return http.StatusNoContent, nil
}

func pullJSON(p *pullState) map[string]any {
	pull := map[string]any{
		"number": p.number, "node_id": "PR_" + strconv.Itoa(p.number), "auto_merge": nil,
		"html_url": pullURL(p.number),
		"head":     map[string]string{"ref": p.head}, "base": map[string]string{"ref": p.base},
		"updated_at": "2026-01-01T00:00:00Z",
	}
	if p.autoMerge != "" {
		pull["auto_merge"] = map[string]string{"merge_method": p.autoMerge}
	}
	return pull
}

func (f *fakeGitHub) listPulls(query string) []map[string]any {
	listed := []map[string]any{}
	values, err := url.ParseQuery(query)
	if err != nil {
		f.t.Errorf("parsing the query %q: %v", query, err)
		return listed
	}
	for _, p := range f.pulls {
		if p.closed || values.Get("state") != "open" || values.Get("head") != testOwner+":"+p.head || values.Get("base") != p.base {
			continue
		}
		listed = append(listed, pullJSON(p))
	}
	return listed
}

func (f *fakeGitHub) closePull(number, body string) (status int, answer any) {
	var request struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil || request.State != "closed" {
		return http.StatusUnprocessableEntity, message("Validation Failed")
	}
	for _, p := range f.pulls {
		if strconv.Itoa(p.number) == number {
			p.closed = true
			return http.StatusOK, pullJSON(p)
		}
	}
	return http.StatusNotFound, message("Not Found")
}

func (f *fakeGitHub) createPull(body string) (status int, answer any) {
	var request github.NewPull
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		return http.StatusBadRequest, message("bad body")
	}
	for _, p := range f.pulls {
		if !p.closed && p.head == request.Head && p.base == request.Base {
			return http.StatusUnprocessableEntity, message("A pull request already exists for " + testOwner + ":" + request.Head)
		}
	}
	created := &pullState{number: len(f.pulls) + 1, head: request.Head, base: request.Base, title: request.Title, body: request.Body}
	f.pulls = append(f.pulls, created)
	return http.StatusCreated, pullJSON(created)
}

func (f *fakeGitHub) graphQL(body string) (status int, answer any) {
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Input json.RawMessage `json:"input"`
		} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		return http.StatusBadRequest, message("bad body")
	}
	switch {
	case strings.Contains(request.Query, "createCommitOnBranch"):
		return f.graphQLCommit(request.Variables.Input)
	case strings.Contains(request.Query, "enablePullRequestAutoMerge"):
		return f.graphQLAutoMerge(request.Variables.Input)
	default:
		f.t.Errorf("unexpected GraphQL query %q", request.Query)
		return http.StatusOK, map[string]any{"errors": []map[string]string{{"message": "unexpected query"}}}
	}
}

func graphQLError(kind, text string) map[string]any {
	return map[string]any{"data": nil, "errors": []map[string]string{{"type": kind, "message": text}}}
}

func (f *fakeGitHub) graphQLCommit(raw json.RawMessage) (status int, answer any) {
	var input struct {
		Branch struct {
			RepositoryNameWithOwner string `json:"repositoryNameWithOwner"`
			BranchName              string `json:"branchName"`
		} `json:"branch"`
		ExpectedHeadOid string `json:"expectedHeadOid"`
		FileChanges     struct {
			Additions []struct {
				Path     string `json:"path"`
				Contents string `json:"contents"`
			} `json:"additions"`
		} `json:"fileChanges"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return http.StatusOK, graphQLError("BAD_INPUT", err.Error())
	}
	if input.Branch.RepositoryNameWithOwner != testOwner+"/"+testRepo {
		return http.StatusOK, graphQLError("NOT_FOUND", "Could not resolve to a Repository "+input.Branch.RepositoryNameWithOwner)
	}
	head, exists := f.branches[input.Branch.BranchName]
	if !exists {
		return http.StatusOK, graphQLError("NOT_FOUND", "Branch "+input.Branch.BranchName+" not found")
	}
	if head != input.ExpectedHeadOid {
		return http.StatusOK, graphQLError("STALE_DATA", "Expected branch to point to "+input.ExpectedHeadOid+" but it did not")
	}
	files := maps.Clone(f.commits[head].files)
	for _, addition := range input.FileChanges.Additions {
		content, err := base64.StdEncoding.DecodeString(addition.Contents)
		if err != nil {
			return http.StatusOK, graphQLError("BAD_INPUT", "contents are not base64")
		}
		files[addition.Path] = string(content)
	}
	f.nextCommit++
	sha := commitSHA(f.nextCommit)
	f.commits[sha] = &commit{files: files, parents: []string{head}}
	f.branches[input.Branch.BranchName] = sha
	created := map[string]any{"commit": map[string]string{"oid": sha}}
	return http.StatusOK, map[string]any{"data": map[string]any{"createCommitOnBranch": created}}
}

func (f *fakeGitHub) graphQLAutoMerge(raw json.RawMessage) (status int, answer any) {
	var input struct {
		PullRequestID string `json:"pullRequestId"`
		MergeMethod   string `json:"mergeMethod"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return http.StatusOK, graphQLError("BAD_INPUT", err.Error())
	}
	for _, p := range f.pulls {
		if "PR_"+strconv.Itoa(p.number) == input.PullRequestID && !p.closed {
			p.autoMerge = strings.ToLower(input.MergeMethod)
			return http.StatusOK, map[string]any{"data": map[string]any{"enablePullRequestAutoMerge": map[string]any{"clientMutationId": nil}}}
		}
	}
	return http.StatusOK, graphQLError("NOT_FOUND", "Could not resolve to a PullRequest with the id "+input.PullRequestID)
}

func (f *fakeGitHub) advanceDefaultBranch() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.advanceLocked()
}

func (f *fakeGitHub) advanceLocked() string {
	f.nextCommit++
	sha := commitSHA(f.nextCommit)
	parent := f.branches[f.defaultBranch]
	files := maps.Clone(f.commits[parent].files)
	files["CHANGELOG.md"] = "change " + sha
	f.commits[sha] = &commit{files: files, parents: []string{parent}}
	f.branches[f.defaultBranch] = sha
	return sha
}

func (f *fakeGitHub) setBaselineAtHead(content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits[f.branches[f.defaultBranch]].files[baselinePath] = content
}

func (f *fakeGitHub) requests() []logged {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *fakeGitHub) resetLog() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = nil
}

// writes describes every request that is not a GET, in order.
func (f *fakeGitHub) writes() []string {
	var described []string
	for _, r := range f.requests() {
		if r.method != http.MethodGet {
			described = append(described, describe(&r))
		}
	}
	return described
}

func describe(r *logged) string {
	path := strings.TrimPrefix(r.path, repoPrefix)
	switch {
	case r.path == "/graphql":
		return describeGraphQL(r.body)
	case r.method == http.MethodPost && path == "/git/refs":
		var request struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		}
		_ = json.Unmarshal([]byte(r.body), &request)
		return "POST /git/refs " + request.Ref + "@" + request.SHA
	case r.method == http.MethodPatch && strings.HasPrefix(path, "/pulls/"):
		return "PATCH " + path + " " + r.body
	case r.method == http.MethodPatch:
		var request struct {
			SHA   string `json:"sha"`
			Force bool   `json:"force"`
		}
		_ = json.Unmarshal([]byte(r.body), &request)
		return "PATCH " + path + "@" + request.SHA + " force=" + strconv.FormatBool(request.Force)
	case r.method == http.MethodPost && path == "/pulls":
		var request github.NewPull
		_ = json.Unmarshal([]byte(r.body), &request)
		return "POST /pulls " + request.Head + "->" + request.Base + " " + strconv.Quote(request.Title)
	default:
		return r.method + " " + path
	}
}

func describeGraphQL(body string) string {
	var request struct {
		Query     string `json:"query"`
		Variables struct {
			Input struct {
				Branch struct {
					BranchName string `json:"branchName"`
				} `json:"branch"`
				ExpectedHeadOid string `json:"expectedHeadOid"`
				PullRequestID   string `json:"pullRequestId"`
				MergeMethod     string `json:"mergeMethod"`
			} `json:"input"`
		} `json:"variables"`
	}
	_ = json.Unmarshal([]byte(body), &request)
	input := request.Variables.Input
	if strings.Contains(request.Query, "createCommitOnBranch") {
		return "GraphQL createCommitOnBranch " + input.Branch.BranchName + " expected=" + input.ExpectedHeadOid
	}
	return "GraphQL enablePullRequestAutoMerge " + input.PullRequestID + " " + input.MergeMethod
}

func requireNoWrites(t *testing.T, f *fakeGitHub) {
	t.Helper()
	if writes := f.writes(); len(writes) != 0 {
		t.Errorf("writes = %v, want none", writes)
	}
}

func sha256Of(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func entryFor(content string) *cipolicy.Entry {
	return &cipolicy.Entry{
		Name:     testRepo,
		Baseline: &fleet.Workflow{Content: []byte(content), SHA256: sha256Of(content)},
		Setting:  cipolicy.Setting{Stage: fleetpolicy.StageSynced, Profile: "taskfile", Runner: "ubuntu-26.04"},
	}
}

type fixture struct {
	fake   *fakeGitHub
	syncer *workflowsync.Syncer
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	fake := newFakeGitHub(t)
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	client := github.NewClient(server.Client(), server.URL, testToken, func(int) time.Duration { return 0 })
	return &fixture{fake: fake, syncer: workflowsync.NewSyncer(client, testOwner)}
}

func (x *fixture) sync(t *testing.T) workflowsync.Report {
	t.Helper()
	return x.syncer.Sync(t.Context(), entryFor(rendering))
}

func (x *fixture) syncing(t *testing.T, content string) workflowsync.Report {
	t.Helper()
	return x.syncer.Sync(t.Context(), entryFor(content))
}

func requireOutcome(t *testing.T, report *workflowsync.Report, outcome workflowsync.Outcome) {
	t.Helper()
	if report.Repository != testOwner+"/"+testRepo {
		t.Errorf("Repository = %q, want %s/%s", report.Repository, testOwner, testRepo)
	}
	if report.Outcome != outcome {
		t.Fatalf("report = %s (error %v), want outcome %q", report.String(), report.Err, outcome)
	}
	if (outcome == workflowsync.OutcomeFailed) != (report.Err != nil) {
		t.Errorf("Err = %v with outcome %q, want an error exactly when the outcome is failed", report.Err, outcome)
	}
	if report.Err != nil && strings.Contains(report.Err.Error(), testToken) {
		t.Errorf("error %q leaks the token", report.Err)
	}
}

func firstSyncWrites() []string {
	return []string{
		"POST /git/refs refs/heads/" + scratchBranch + "@" + initialHead,
		"GraphQL createCommitOnBranch " + scratchBranch + " expected=" + initialHead,
		"POST /git/refs refs/heads/" + syncBranch + "@" + commitSHA(1),
		"DELETE /git/refs/heads/" + scratchBranch,
		"POST /pulls " + syncBranch + "->main " + strconv.Quote(workflowsync.PullTitle),
		"GraphQL enablePullRequestAutoMerge PR_1 MERGE",
	}
}

func TestSyncReportsARepositoryInSyncWithoutAnyWrite(t *testing.T) {
	x := newFixture(t)
	x.fake.setBaselineAtHead(rendering)

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	if report.String() != testOwner+"/"+testRepo+": in sync" || report.Detail != "" {
		t.Errorf("report = %q with detail %q, want a bare in-sync line", report.String(), report.Detail)
	}
	requireNoWrites(t, x.fake)
	if len(x.fake.pulls) != 0 {
		t.Errorf("pull requests = %v, want none", x.fake.pulls)
	}
}

func TestSyncComparesTheBaselineByteForByte(t *testing.T) {
	variants := map[string]string{
		"a trailing newline lost":  strings.TrimSuffix(rendering, "\n"),
		"a trailing newline added": rendering + "\n",
		"carriage returns":         strings.ReplaceAll(rendering, "\n", "\r\n"),
		"one character changed":    strings.Replace(rendering, "push", "pull", 1),
		"empty":                    "",
	}
	for name, content := range variants {
		t.Run(name, func(t *testing.T) {
			x := newFixture(t)
			x.fake.setBaselineAtHead(content)

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeProposed)
			if got := x.fake.writes(); !slices.Equal(got, firstSyncWrites()) {
				t.Errorf("writes = %v, want %v", got, firstSyncWrites())
			}
		})
	}
}

func TestSyncOfAFirstRunMakesTheCommitOnAScratchBranchBeforeTheSyncBranchExists(t *testing.T) {
	x := newFixture(t)

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	if got := x.fake.writes(); !slices.Equal(got, firstSyncWrites()) {
		t.Errorf("writes in order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(firstSyncWrites(), "\n"))
	}
	if len(x.fake.pointedAtHead) != 0 {
		t.Errorf("the sync branch was pointed at the head of the default branch %v: GitHub would close its pull request", x.fake.pointedAtHead)
	}
	wantDetail := "committed " + shortSHA + " on " + syncBranch + "; opened pull request #1 " + pullURL(1) + "; enabled auto-merge"
	if report.Detail != wantDetail {
		t.Errorf("Detail = %q, want %q", report.Detail, wantDetail)
	}
	if want := testOwner + "/" + testRepo + ": pull request: " + wantDetail; report.String() != want {
		t.Errorf("String() = %q, want %q", report.String(), want)
	}
}

func TestSyncOfAFirstRunLeavesTheRepositoryAsTheSyncedStateDescribes(t *testing.T) {
	x := newFixture(t)

	x.sync(t)

	f := x.fake
	if f.branches["main"] != initialHead {
		t.Errorf("the default branch moved to %s, want it left at %s", f.branches["main"], initialHead)
	}
	if _, exists := f.branches[scratchBranch]; exists {
		t.Errorf("the scratch branch %s remains", scratchBranch)
	}
	tip, ok := f.commits[f.branches[syncBranch]]
	if !ok || !slices.Equal(tip.parents, []string{initialHead}) {
		t.Fatalf("the sync branch carries %+v, want one commit on top of %s", tip, initialHead)
	}
	if tip.files[baselinePath] != rendering || tip.files["README.md"] != "readme" || len(tip.files) != 2 {
		t.Errorf("files of the sync commit = %v, want the rendering added to the head's files", tip.files)
	}
	if len(f.pulls) != 1 {
		t.Fatalf("pull requests = %d, want 1", len(f.pulls))
	}
	pull := f.pulls[0]
	if pull.title != "Sync the fleet baseline workflow" || pull.head != syncBranch || pull.base != "main" {
		t.Errorf("pull = %+v, want %q from %s into main", pull, "Sync the fleet baseline workflow", syncBranch)
	}
	if !strings.Contains(pull.body, baselinePath) || !strings.Contains(pull.body, "fleet/baseline.yml.tmpl") {
		t.Errorf("pull body = %q, want it to name the managed file and its template", pull.body)
	}
	if pull.autoMerge != "merge" {
		t.Errorf("auto-merge = %q, want a merge commit", pull.autoMerge)
	}
}

func TestSyncOfAFirstRunOnADefaultBranchWithASlashOpensThePullIntoIt(t *testing.T) {
	x := newFixture(t)
	f := x.fake
	f.defaultBranch = "release/1.0"
	f.branches = map[string]string{"release/1.0": initialHead}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	if len(f.pulls) != 1 || f.pulls[0].base != "release/1.0" {
		t.Errorf("pulls = %+v, want one into release/1.0", f.pulls)
	}
}

func TestSyncTwiceWithNothingChangedMakesNoWriteTheSecondTime(t *testing.T) {
	x := newFixture(t)
	first := x.sync(t)
	requireOutcome(t, &first, workflowsync.OutcomeProposed)
	x.fake.resetLog()

	second := x.sync(t)

	requireOutcome(t, &second, workflowsync.OutcomeProposed)
	requireNoWrites(t, x.fake)
	wantDetail := syncBranch + " already carries the rendering; pull request #1 already open " + pullURL(1) + "; auto-merge already on"
	if second.Detail != wantDetail {
		t.Errorf("Detail = %q, want %q", second.Detail, wantDetail)
	}
	if len(x.fake.pulls) != 1 {
		t.Errorf("pull requests = %d, want the one reused", len(x.fake.pulls))
	}
}

func TestSyncWhenTheDefaultBranchMovedRebuildsTheSyncBranchOnTheNewHeadAndKeepsThePull(t *testing.T) {
	x := newFixture(t)
	x.sync(t)
	oldTip := x.fake.branches[syncBranch]
	newHead := x.fake.advanceDefaultBranch()
	x.fake.resetLog()

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	wantWrites := []string{
		"POST /git/refs refs/heads/" + scratchBranch + "@" + newHead,
		"GraphQL createCommitOnBranch " + scratchBranch + " expected=" + newHead,
		"PATCH /git/refs/heads/" + syncBranch + "@" + commitSHA(3) + " force=true",
		"DELETE /git/refs/heads/" + scratchBranch,
	}
	if got := x.fake.writes(); !slices.Equal(got, wantWrites) {
		t.Errorf("writes in order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(wantWrites, "\n"))
	}
	f := x.fake
	if len(f.pointedAtHead) != 0 {
		t.Errorf("the sync branch was pointed at the head %v", f.pointedAtHead)
	}
	tip := f.commits[f.branches[syncBranch]]
	rebuilt := f.branches[syncBranch] != oldTip && slices.Equal(tip.parents, []string{newHead})
	if !rebuilt || tip.files[baselinePath] != rendering || tip.files["CHANGELOG.md"] == "" {
		t.Errorf("sync branch = %s (%+v), want a new commit on %s with the rendering and the head's changes",
			f.branches[syncBranch], tip, newHead)
	}
	if len(f.pulls) != 1 || f.pulls[0].autoMerge != "merge" {
		t.Errorf("pulls = %+v, want the one open pull request reused with auto-merge on", f.pulls)
	}
	if !strings.Contains(report.Detail, "pull request #1 already open") || !strings.Contains(report.Detail, "auto-merge already on") {
		t.Errorf("Detail = %q, want the open pull request and auto-merge reused", report.Detail)
	}
}

func TestSyncRebuildsASyncBranchWhoseCommitCarriesAnotherRendering(t *testing.T) {
	x := newFixture(t)
	first := x.syncing(t, rendering)
	requireOutcome(t, &first, workflowsync.OutcomeProposed)
	x.fake.resetLog()
	changed := strings.Replace(rendering, "push", "pull_request", 1)

	report := x.syncing(t, changed)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	f := x.fake
	if tip := f.commits[f.branches[syncBranch]]; tip.files[baselinePath] != changed || !slices.Equal(tip.parents, []string{initialHead}) {
		t.Errorf("sync commit = %+v, want the new rendering on %s", tip, initialHead)
	}
	wantMove := "PATCH /git/refs/heads/" + syncBranch + "@" + commitSHA(2) + " force=true"
	if !slices.Contains(f.writes(), wantMove) {
		t.Errorf("writes = %v, want %s", f.writes(), wantMove)
	}
	if len(f.pulls) != 1 {
		t.Errorf("pull requests = %d, want the one reused", len(f.pulls))
	}
}

func TestSyncRebuildsASyncBranchThatIsNotExactlyOneCommitAboveTheHead(t *testing.T) {
	cases := map[string]func(f *fakeGitHub) string{
		"two commits above the head": func(f *fakeGitHub) string {
			f.commits["extra"] = &commit{files: map[string]string{baselinePath: rendering}, parents: []string{initialHead}}
			f.commits["tip"] = &commit{files: map[string]string{baselinePath: rendering}, parents: []string{"extra"}}
			return "tip"
		},
		"a merge commit": func(f *fakeGitHub) string {
			f.commits["other"] = &commit{files: map[string]string{}, parents: nil}
			f.commits["tip"] = &commit{files: map[string]string{baselinePath: rendering}, parents: []string{initialHead, "other"}}
			return "tip"
		},
		"a root commit": func(f *fakeGitHub) string {
			f.commits["tip"] = &commit{files: map[string]string{baselinePath: rendering}}
			return "tip"
		},
		"the head itself": func(*fakeGitHub) string { return initialHead },
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			x := newFixture(t)
			x.fake.branches[syncBranch] = build(x.fake)
			x.fake.pulls = []*pullState{{number: 1, head: syncBranch, base: "main", autoMerge: "merge"}}

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeProposed)
			f := x.fake
			tip := f.commits[f.branches[syncBranch]]
			if !slices.Equal(tip.parents, []string{initialHead}) || tip.files[baselinePath] != rendering {
				t.Errorf("sync branch = %+v, want one new commit above %s with the rendering", tip, initialHead)
			}
			if len(f.pointedAtHead) != 0 {
				t.Errorf("the sync branch was pointed at the head %v", f.pointedAtHead)
			}
			if !slices.Contains(f.writes(), "PATCH /git/refs/heads/"+syncBranch+"@"+commitSHA(1)+" force=true") {
				t.Errorf("writes = %v, want a forced move of the sync branch onto the new commit", f.writes())
			}
		})
	}
}

func TestSyncReusesAStaleScratchBranchFromAnInterruptedRun(t *testing.T) {
	t.Run("at an older commit", func(t *testing.T) {
		x := newFixture(t)
		x.fake.commits["old"] = &commit{files: map[string]string{}}
		x.fake.branches[scratchBranch] = "old"

		report := x.sync(t)

		requireOutcome(t, &report, workflowsync.OutcomeProposed)
		wantFirst := "PATCH /git/refs/heads/" + scratchBranch + "@" + initialHead + " force=true"
		if writes := x.fake.writes(); writes[0] != wantFirst {
			t.Errorf("first write = %q, want %q", writes[0], wantFirst)
		}
		if _, exists := x.fake.branches[scratchBranch]; exists {
			t.Errorf("the scratch branch remains")
		}
	})

	t.Run("already at the head", func(t *testing.T) {
		x := newFixture(t)
		x.fake.branches[scratchBranch] = initialHead

		report := x.sync(t)

		requireOutcome(t, &report, workflowsync.OutcomeProposed)
		if writes := x.fake.writes(); writes[0] != "GraphQL createCommitOnBranch "+scratchBranch+" expected="+initialHead {
			t.Errorf("first write = %q, want the commit with no ref write before it", writes[0])
		}
	})
}

func TestSyncOpensNoSecondPullWhenOneIsOpenAndSkipsEnablingAutoMergeAlreadyOn(t *testing.T) {
	x := newFixture(t)
	x.fake.pulls = []*pullState{
		{number: 1, head: syncBranch, base: "main", autoMerge: "merge"},
		{number: 2, head: syncBranch, base: "main"},
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	if len(x.fake.pulls) != 2 {
		t.Errorf("pull requests = %d, want no new one", len(x.fake.pulls))
	}
	if !strings.Contains(report.Detail, "pull request #1 already open") {
		t.Errorf("Detail = %q, want the first open pull request reused", report.Detail)
	}
	for _, write := range x.fake.writes() {
		if strings.Contains(write, "enablePullRequestAutoMerge") || strings.HasPrefix(write, "POST /pulls") {
			t.Errorf("write %q, want neither a pull request nor auto-merge to be requested", write)
		}
	}
}

func TestSyncEnablesAutoMergeOnAnOpenPullRequestWithoutIt(t *testing.T) {
	for name, method := range map[string]string{"none": "", "squash": "squash", "rebase": "rebase"} {
		t.Run(name, func(t *testing.T) {
			x := newFixture(t)
			first := x.sync(t)
			requireOutcome(t, &first, workflowsync.OutcomeProposed)
			x.fake.pulls[0].autoMerge = method
			x.fake.resetLog()

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeProposed)
			if got, want := x.fake.writes(), []string{"GraphQL enablePullRequestAutoMerge PR_1 MERGE"}; !slices.Equal(got, want) {
				t.Errorf("writes = %v, want %v", got, want)
			}
			if !strings.HasSuffix(report.Detail, "enabled auto-merge") {
				t.Errorf("Detail = %q, want it to end with the auto-merge being enabled", report.Detail)
			}
		})
	}
}

func TestSyncAfterTheMergeFindsTheRepositoryInSync(t *testing.T) {
	x := newFixture(t)
	x.sync(t)
	f := x.fake
	f.commits[initialHead].files[baselinePath] = rendering
	f.pulls[0].closed = true
	delete(f.branches, syncBranch)
	f.resetLog()

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	requireNoWrites(t, f)
}

func TestSyncSkipsRepositoriesItMustNotTouch(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(f *fakeGitHub)
		detail string
	}{
		{"an archived repository", func(f *fakeGitHub) { f.archived = true }, "archived"},
		{"a fork", func(f *fakeGitHub) { f.fork = true }, "a fork"},
		{"an empty repository", func(f *fakeGitHub) { f.empty = true }, "empty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newFixture(t)
			tt.setup(x.fake)

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeSkipped)
			if report.Detail != tt.detail || report.String() != testOwner+"/"+testRepo+": skipped: "+tt.detail {
				t.Errorf("report = %q (detail %q), want it skipped as %q", report.String(), report.Detail, tt.detail)
			}
			requireNoWrites(t, x.fake)
			for _, r := range x.fake.requests() {
				if strings.Contains(r.path, "/contents/") || strings.Contains(r.path, "/pulls") {
					t.Errorf("request %s %s, want nothing read of a skipped repository beyond its head", r.method, r.path)
				}
			}
		})
	}
}

func TestSyncFailsWhenGitHubAnswersForAnotherOwner(t *testing.T) {
	x := newFixture(t)
	x.fake.ownerLogin = "someone-else"

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !strings.Contains(report.Err.Error(), "another owner") || !strings.Contains(report.Err.Error(), "someone-else/"+testRepo) {
		t.Errorf("Err = %q, want it to say the repository answers for someone-else/%s", report.Err, testRepo)
	}
	requireNoWrites(t, x.fake)
}

func TestSyncTakesTheOwnerOfTheRepositoryIgnoringCase(t *testing.T) {
	x := newFixture(t)
	x.fake.ownerLogin = "ABROSIMOV"
	x.fake.setBaselineAtHead(rendering)

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
}

func TestSyncReportsAFailureWithTheRepositoryAndTheReason(t *testing.T) {
	x := newFixture(t)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodGet && r.path == repoPrefix {
			return http.StatusInternalServerError, "boom", true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if want := testOwner + "/" + testRepo + ": failed: " + report.Err.Error(); report.String() != want {
		t.Errorf("String() = %q, want %q", report.String(), want)
	}
	if !errors.Is(report.Err, github.ErrStatus) || github.StatusOf(report.Err) != http.StatusInternalServerError {
		t.Errorf("Err = %v, want the 500 status error", report.Err)
	}
}

func TestSyncNamesThePermissionARefusedRequestNeeds(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		body   string
		want   string
	}{
		{"reading the repository", http.MethodGet, repoPrefix, "", "(Metadata: read)"},
		{"reading the head", http.MethodGet, repoPrefix + "/git/ref/heads/main", "", "(Contents: read)"},
		{"reading the baseline", http.MethodGet, repoPrefix + "/contents/" + baselinePath, "", "(Contents: read)"},
		{"creating the scratch branch", http.MethodPost, repoPrefix + "/git/refs", "", "(Contents: write)"},
		{"committing", http.MethodPost, "/graphql", "createCommitOnBranch", "(Contents: write)"},
		{"opening the pull request", http.MethodPost, repoPrefix + "/pulls", "", "(Pull requests: write)"},
		{"enabling auto-merge", http.MethodPost, "/graphql", "enablePullRequestAutoMerge", "(Pull requests: write)"},
		{"listing the pull requests", http.MethodGet, repoPrefix + "/pulls", "", "(Pull requests: read)"},
	}
	for _, tt := range tests {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			if status == http.StatusNotFound && strings.Contains(tt.path, "/contents/") {
				continue
			}
			t.Run(tt.name+" "+strconv.Itoa(status), func(t *testing.T) {
				x := newFixture(t)
				x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
					if r.method == tt.method && r.path == tt.path && strings.Contains(r.body, tt.body) {
						return status, `{"message":"Resource not accessible by personal access token"}`, true
					}
					return 0, "", false
				}

				report := x.sync(t)

				requireOutcome(t, &report, workflowsync.OutcomeFailed)
				if !errors.Is(report.Err, github.ErrPermission) || !strings.Contains(report.Err.Error(), tt.want) {
					t.Errorf("Err = %v, want ErrPermission naming %s", report.Err, tt.want)
				}
			})
		}
	}
}

func TestSyncFailsOnAGraphQLCommitErrorWithoutMovingTheSyncBranchOrOpeningAPull(t *testing.T) {
	x := newFixture(t)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.path == "/graphql" && strings.Contains(r.body, "createCommitOnBranch") {
			return http.StatusOK, `{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`, true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !errors.Is(report.Err, github.ErrGraphQL) || !strings.Contains(report.Err.Error(), "FORBIDDEN: Resource not accessible") {
		t.Errorf("Err = %v, want the GraphQL error with GitHub's reason", report.Err)
	}
	if want := "bringing " + syncBranch + " to main plus the rendering: "; !strings.Contains(report.Err.Error(), want) {
		t.Errorf("Err = %q, want it to say what was being done: %q", report.Err, want)
	}
	if _, exists := x.fake.branches[syncBranch]; exists || len(x.fake.pulls) != 0 {
		t.Errorf("sync branch exists: %t, pull requests: %d; want neither after a failed commit", exists, len(x.fake.pulls))
	}
}

func TestSyncWhenTheDefaultBranchMovesDuringARunBuildsOnTheHeadItReadAndTheNextRunRebuilds(t *testing.T) {
	x := newFixture(t)
	moved := false
	x.fake.hook = func(f *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodPost && r.path == repoPrefix+"/git/refs" && !moved {
			moved = true
			f.advanceLocked()
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	if tip := x.fake.commits[x.fake.branches[syncBranch]]; !slices.Equal(tip.parents, []string{initialHead}) {
		t.Errorf("the sync commit has parents %v, want the head %s the run read", tip.parents, initialHead)
	}
	x.fake.resetLog()

	again := x.sync(t)

	requireOutcome(t, &again, workflowsync.OutcomeProposed)
	newHead := x.fake.branches["main"]
	if tip := x.fake.commits[x.fake.branches[syncBranch]]; !slices.Equal(tip.parents, []string{newHead}) {
		t.Errorf("after the next run the sync commit has parents %v, want the new head %s", tip.parents, newHead)
	}
	if len(x.fake.pointedAtHead) != 0 {
		t.Errorf("the sync branch was pointed at the head %v", x.fake.pointedAtHead)
	}
}

func TestSyncRecoversOnTheNextRunWhenEnablingAutoMergeFailed(t *testing.T) {
	x := newFixture(t)
	failing := true
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if failing && r.path == "/graphql" && strings.Contains(r.body, "enablePullRequestAutoMerge") {
			return http.StatusOK, `{"errors":[{"type":"UNPROCESSABLE","message":"Auto merge is not allowed for this repository"}]}`, true
		}
		return 0, "", false
	}

	failed := x.sync(t)

	requireOutcome(t, &failed, workflowsync.OutcomeFailed)
	if !errors.Is(failed.Err, github.ErrGraphQL) || !strings.Contains(failed.Err.Error(), "Auto merge is not allowed") {
		t.Errorf("Err = %v, want GitHub's reason", failed.Err)
	}
	if len(x.fake.pulls) != 1 {
		t.Fatalf("pull requests = %d, want the one opened before the failure", len(x.fake.pulls))
	}
	failing = false
	x.fake.resetLog()

	recovered := x.sync(t)

	requireOutcome(t, &recovered, workflowsync.OutcomeProposed)
	if got, want := x.fake.writes(), []string{"GraphQL enablePullRequestAutoMerge PR_1 MERGE"}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want only the auto-merge request %v", got, want)
	}
	if len(x.fake.pulls) != 1 {
		t.Errorf("pull requests = %d, want no second one", len(x.fake.pulls))
	}
}

func TestSyncRetriesATransientGatewayFailureOnAWriteWithTheSameBody(t *testing.T) {
	x := newFixture(t)
	failures := map[string]int{}
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodGet {
			return 0, "", false
		}
		key := describe(r)
		failures[key]++
		if failures[key] == 1 {
			return http.StatusBadGateway, "<html>bad gateway</html>", true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	writes := x.fake.writes()
	want := firstSyncWrites()
	if len(writes) != 2*len(want) {
		t.Fatalf("got %d write attempts, want each of the %d writes twice:\n%s", len(writes), len(want), strings.Join(writes, "\n"))
	}
	for i, expected := range want {
		if writes[2*i] != expected || writes[2*i+1] != expected {
			t.Errorf("attempts %d and %d = %q and %q, want both %q: the body must survive the retry",
				2*i, 2*i+1, writes[2*i], writes[2*i+1], expected)
		}
	}
	if len(x.fake.pulls) != 1 || x.fake.pulls[0].autoMerge != "merge" {
		t.Errorf("pulls = %+v, want one pull request with auto-merge on", x.fake.pulls)
	}
}

func TestSyncGivesUpAfterThreeGatewayFailuresOnAWrite(t *testing.T) {
	x := newFixture(t)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodPost && r.path == repoPrefix+"/pulls" {
			return http.StatusBadGateway, "<html>bad gateway</html>", true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if github.StatusOf(report.Err) != http.StatusBadGateway {
		t.Errorf("Err = %v, want the 502", report.Err)
	}
	attempts := 0
	for _, r := range x.fake.requests() {
		if r.method == http.MethodPost && r.path == repoPrefix+"/pulls" {
			attempts++
		}
	}
	if attempts != 3 {
		t.Errorf("the pull request was requested %d times, want 3", attempts)
	}
}

func TestSyncFailsWhenAPathThatIsNotAFileStandsWhereTheBaselineShouldBe(t *testing.T) {
	x := newFixture(t)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodGet && strings.HasPrefix(r.path, repoPrefix+"/contents/") {
			return http.StatusOK, `[{"type":"file","name":"x"}]`, true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	requireNoWrites(t, x.fake)
}

func TestSyncFailsWhenTheBaselineAtTheHeadIsASymlinkOrASubmodule(t *testing.T) {
	for _, kind := range []string{"symlink", "submodule", "dir"} {
		t.Run(kind, func(t *testing.T) {
			x := newFixture(t)
			x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
				if r.method == http.MethodGet && strings.HasPrefix(r.path, repoPrefix+"/contents/") {
					return http.StatusOK, `{"type":"` + kind + `"}`, true
				}
				return 0, "", false
			}

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeFailed)
			if !errors.Is(report.Err, github.ErrNotAFile) {
				t.Errorf("Err = %v, want ErrNotAFile", report.Err)
			}
			requireNoWrites(t, x.fake)
		})
	}
}

func TestSyncFailsWhenAFollowingStepFailsAndSaysWhichStep(t *testing.T) {
	steps := []struct {
		name   string
		match  func(r *logged) bool
		status int
		want   string
	}{
		{
			name:   "creating the sync branch",
			match:  func(r *logged) bool { return strings.Contains(r.body, `"refs/heads/`+syncBranch+`"`) },
			status: http.StatusUnprocessableEntity,
			want:   "creating the branch " + syncBranch,
		},
		{
			name:   "deleting the scratch branch",
			match:  func(r *logged) bool { return r.method == http.MethodDelete },
			status: http.StatusUnprocessableEntity,
			want:   "deleting the branch " + scratchBranch,
		},
		{
			name:   "opening the pull request",
			match:  func(r *logged) bool { return r.path == repoPrefix+"/pulls" && r.method == http.MethodPost },
			status: http.StatusUnprocessableEntity,
			want:   "opening a pull request from " + syncBranch + " into main",
		},
		{
			name:   "listing the pull requests",
			match:  func(r *logged) bool { return r.path == repoPrefix+"/pulls" && r.method == http.MethodGet },
			status: http.StatusInternalServerError,
			want:   "listing the open pull requests from " + syncBranch + " into main",
		},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			x := newFixture(t)
			x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
				if step.match(r) {
					return step.status, `{"message":"refused"}`, true
				}
				return 0, "", false
			}

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeFailed)
			named := strings.Contains(report.Err.Error(), step.want)
			if !errors.Is(report.Err, github.ErrStatus) || github.StatusOf(report.Err) != step.status || !named {
				t.Errorf("Err = %v, want the %d status error naming %q", report.Err, step.status, step.want)
			}
		})
	}
}

func TestSyncWithACancelledContextFailsWithoutAnyRequest(t *testing.T) {
	x := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	report := x.syncer.Sync(ctx, entryFor(rendering))

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !errors.Is(report.Err, context.Canceled) {
		t.Errorf("Err = %v, want context.Canceled", report.Err)
	}
	if got := len(x.fake.requests()); got != 0 {
		t.Errorf("got %d requests, want none", got)
	}
}

func TestReportStringShowsTheErrorBeforeTheDetail(t *testing.T) {
	failure := errors.New("it broke")
	tests := []struct {
		name   string
		report workflowsync.Report
		want   string
	}{
		{"failed", workflowsync.Report{Repository: "o/r", Outcome: workflowsync.OutcomeFailed, Err: failure}, "o/r: failed: it broke"},
		{
			"an error beside a detail",
			workflowsync.Report{Repository: "o/r", Outcome: workflowsync.OutcomeFailed, Err: failure, Detail: "ignored"},
			"o/r: failed: it broke",
		},
		{
			"with a detail",
			workflowsync.Report{Repository: "o/r", Outcome: workflowsync.OutcomeSkipped, Detail: "archived"},
			"o/r: skipped: archived",
		},
		{"bare", workflowsync.Report{Repository: "o/r", Outcome: workflowsync.OutcomeInSync}, "o/r: in sync"},
		{"proposed", workflowsync.Report{Repository: "o/r", Outcome: workflowsync.OutcomeProposed, Detail: "x"}, "o/r: pull request: x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.report.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSyncDoesNotMutateTheEntry(t *testing.T) {
	x := newFixture(t)
	entry := entryFor(rendering)
	before := *entry
	content := slices.Clone(entry.Baseline.Content)

	x.syncer.Sync(t.Context(), entry)

	unchanged := entry.Name == before.Name && entry.Setting == before.Setting &&
		slices.Equal(entry.Baseline.Content, content) && entry.Baseline.SHA256 == before.Baseline.SHA256
	if !unchanged {
		t.Errorf("entry = %+v, want it unchanged", entry)
	}
}

// inSyncWithOpenSyncPulls leaves the default branch carrying the rendering and the sync branch behind
// open pull requests with the given numbers.
func (x *fixture) inSyncWithOpenSyncPulls(numbers ...int) {
	x.fake.setBaselineAtHead(rendering)
	x.fake.branches[syncBranch] = initialHead
	for _, number := range numbers {
		x.fake.pulls = append(x.fake.pulls, &pullState{number: number, head: syncBranch, base: "main", autoMerge: "merge"})
	}
}

func closeWrite(number int) string {
	return "PATCH /pulls/" + strconv.Itoa(number) + ` {"state":"closed"}`
}

func TestSyncOfARepositoryInSyncClosesTheStaleSyncPullRequestAndDeletesItsBranch(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	wantDetail := "closed stale pull request #7 " + pullURL(7) + "; deleted " + syncBranch
	if report.Detail != wantDetail || report.String() != testOwner+"/"+testRepo+": in sync: "+wantDetail {
		t.Errorf("report = %q with detail %q, want the in-sync line naming the pull request and the branch", report.String(), report.Detail)
	}
	if got, want := x.fake.writes(), []string{closeWrite(7), "DELETE /git/refs/heads/" + syncBranch}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if !x.fake.pulls[0].closed {
		t.Error("pull request #7 is still open")
	}
	if _, exists := x.fake.branches[syncBranch]; exists {
		t.Errorf("branches = %v, want %s deleted", x.fake.branches, syncBranch)
	}
}

func TestSyncOfARepositoryInSyncThatWasCleanedUpMakesNoWriteTheSecondTime(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	first := x.sync(t)
	requireOutcome(t, &first, workflowsync.OutcomeInSync)
	x.fake.resetLog()

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	if report.Detail != "" {
		t.Errorf("Detail = %q, want a bare in-sync line once the pull request is closed", report.Detail)
	}
	requireNoWrites(t, x.fake)
}

func TestSyncOfARepositoryInSyncClosesEveryOpenSyncPullRequestAndDeletesTheBranchOnce(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7, 9)

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	wantDetail := "closed stale pull request #7 " + pullURL(7) + "; closed stale pull request #9 " + pullURL(9) + "; deleted " + syncBranch
	if report.Detail != wantDetail {
		t.Errorf("Detail = %q, want %q", report.Detail, wantDetail)
	}
	if got, want := x.fake.writes(), []string{closeWrite(7), closeWrite(9), "DELETE /git/refs/heads/" + syncBranch}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
}

func TestSyncOfARepositoryInSyncWithNoOpenSyncPullRequestWritesNothing(t *testing.T) {
	tests := []struct {
		name  string
		setup func(x *fixture)
	}{
		{"no pull request at all", func(x *fixture) { x.fake.setBaselineAtHead(rendering) }},
		{"a leftover sync branch and no pull request", func(x *fixture) {
			x.fake.setBaselineAtHead(rendering)
			x.fake.branches[syncBranch] = initialHead
		}},
		{"only a closed sync pull request", func(x *fixture) {
			x.inSyncWithOpenSyncPulls()
			x.fake.pulls = []*pullState{{number: 7, head: syncBranch, base: "main", closed: true}}
		}},
		{"open pull requests from other branches and into other bases", func(x *fixture) {
			x.inSyncWithOpenSyncPulls()
			x.fake.pulls = []*pullState{
				{number: 3, head: "feature", base: "main"},
				{number: 4, head: syncBranch, base: "release"},
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newFixture(t)
			tt.setup(x)
			closedBefore := map[int]bool{}
			for _, p := range x.fake.pulls {
				closedBefore[p.number] = p.closed
			}

			report := x.sync(t)

			requireOutcome(t, &report, workflowsync.OutcomeInSync)
			if report.String() != testOwner+"/"+testRepo+": in sync" {
				t.Errorf("report = %q, want a bare in-sync line", report.String())
			}
			requireNoWrites(t, x.fake)
			for _, p := range x.fake.pulls {
				if p.closed != closedBefore[p.number] {
					t.Errorf("pull request #%d closed = %t, want it left as it was", p.number, p.closed)
				}
			}
		})
	}
}

func TestSyncOfARepositoryInSyncFailsNamingThePermissionAMissingOneRefusesAt(t *testing.T) {
	tests := []struct {
		name          string
		method        string
		path          string
		want          string
		wantWrites    []string
		branchStays   bool
		pullStaysOpen bool
	}{
		{"listing the pull requests", http.MethodGet, repoPrefix + "/pulls", "(Pull requests: read)", nil, true, true},
		{"closing the pull request", http.MethodPatch, repoPrefix + "/pulls/7", "(Pull requests: write)", []string{closeWrite(7)}, true, true},
		{
			"deleting the branch", http.MethodDelete, repoPrefix + "/git/refs/heads/" + syncBranch, "(Contents: write)",
			[]string{closeWrite(7), "DELETE /git/refs/heads/" + syncBranch}, true, false,
		},
	}
	for _, tt := range tests {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(tt.name+" "+strconv.Itoa(status), func(t *testing.T) {
				x := newFixture(t)
				x.inSyncWithOpenSyncPulls(7)
				x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
					if r.method == tt.method && r.path == tt.path {
						return status, `{"message":"Resource not accessible by personal access token"}`, true
					}
					return 0, "", false
				}

				report := x.sync(t)

				requireOutcome(t, &report, workflowsync.OutcomeFailed)
				if !errors.Is(report.Err, github.ErrPermission) || !strings.Contains(report.Err.Error(), tt.want) {
					t.Errorf("Err = %v, want ErrPermission naming %s", report.Err, tt.want)
				}
				if got := x.fake.writes(); !slices.Equal(got, tt.wantWrites) {
					t.Errorf("writes = %v, want %v", got, tt.wantWrites)
				}
				if _, exists := x.fake.branches[syncBranch]; exists != tt.branchStays {
					t.Errorf("sync branch exists = %t, want %t", exists, tt.branchStays)
				}
				if x.fake.pulls[0].closed == tt.pullStaysOpen {
					t.Errorf("pull request #7 closed = %t, want %t", x.fake.pulls[0].closed, !tt.pullStaysOpen)
				}
			})
		}
	}
}

func TestSyncOfARepositoryInSyncStopsAtTheFirstPullRequestItCannotCloseAndKeepsTheBranch(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7, 9, 11)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodPatch && r.path == repoPrefix+"/pulls/9" {
			return http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`, true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !errors.Is(report.Err, github.ErrStatus) || github.StatusOf(report.Err) != http.StatusUnprocessableEntity {
		t.Errorf("Err = %v, want the 422 status error", report.Err)
	}
	if !strings.Contains(report.Err.Error(), "closing pull request #9 of "+testOwner+"/"+testRepo) {
		t.Errorf("Err = %q, want it to name the pull request that could not be closed", report.Err)
	}
	if got, want := x.fake.writes(), []string{closeWrite(7), closeWrite(9)}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if _, exists := x.fake.branches[syncBranch]; !exists {
		t.Error("the sync branch was deleted although a pull request from it is still open")
	}
}

func TestSyncOfARepositoryInSyncRetriesAGatewayFailureWhenClosingWithTheSameBody(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	x.fake.hook = func(_ *fakeGitHub, r *logged, attempt int) (int, string, bool) {
		if r.method == http.MethodPatch && r.path == repoPrefix+"/pulls/7" && attempt == 1 {
			return http.StatusBadGateway, "bad gateway", true
		}
		return 0, "", false
	}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeInSync)
	if got, want := x.fake.writes(), []string{closeWrite(7), closeWrite(7), "DELETE /git/refs/heads/" + syncBranch}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
}

func TestSyncOfARepositoryOutOfSyncLeavesTheOpenSyncPullRequestToTheProposal(t *testing.T) {
	x := newFixture(t)
	x.fake.branches[syncBranch] = initialHead
	x.fake.pulls = []*pullState{{number: 7, head: syncBranch, base: "main", autoMerge: "merge"}}

	report := x.sync(t)

	requireOutcome(t, &report, workflowsync.OutcomeProposed)
	if x.fake.pulls[0].closed {
		t.Error("the open pull request was closed although the repository is not in sync")
	}
	for _, write := range x.fake.writes() {
		if strings.HasPrefix(write, "PATCH /pulls/") {
			t.Errorf("write %q, want no pull request closed while the repository differs from the rendering", write)
		}
	}
}

func (x *fixture) withdraw(t *testing.T) workflowsync.Report {
	t.Helper()
	entry := entryFor(rendering)
	entry.Setting.Stage = fleetpolicy.StageOff
	return x.syncer.Withdraw(t.Context(), entry)
}

func requestLines(f *fakeGitHub) []string {
	requests := f.requests()
	lines := make([]string, 0, len(requests))
	for _, r := range requests {
		lines = append(lines, r.method+" "+strings.TrimPrefix(r.path, repoPrefix))
	}
	return lines
}

func hookRefusingGET(path string, status int) hook {
	return func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodGet && r.path == path {
			return status, `{"message":"refused"}`, true
		}
		return 0, "", false
	}
}

func TestWithdrawClosesTheOpenSyncPullRequestAndDeletesItsBranch(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeOff)
	wantDetail := "closed stale pull request #7 " + pullURL(7) + "; deleted " + syncBranch
	if report.Detail != wantDetail || report.String() != testOwner+"/"+testRepo+": off: "+wantDetail {
		t.Errorf("report = %q with detail %q, want the off line naming the pull request and the branch", report.String(), report.Detail)
	}
	want := []string{"GET ", "GET /pulls", "PATCH /pulls/7", "DELETE /git/refs/heads/" + syncBranch}
	if got := requestLines(x.fake); !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if got, want := x.fake.writes(), []string{closeWrite(7), "DELETE /git/refs/heads/" + syncBranch}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if !x.fake.pulls[0].closed {
		t.Error("pull request #7 is still open")
	}
	if _, exists := x.fake.branches[syncBranch]; exists {
		t.Errorf("branches = %v, want %s deleted", x.fake.branches, syncBranch)
	}
}

func TestWithdrawClosesEveryOpenSyncPullRequestAndDeletesTheBranchOnce(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7, 9)

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeOff)
	wantLine := testOwner + "/" + testRepo + ": off: closed stale pull request #7 " + pullURL(7) +
		"; closed stale pull request #9 " + pullURL(9) + "; deleted " + syncBranch
	if report.String() != wantLine {
		t.Errorf("report = %q, want %q", report.String(), wantLine)
	}
	wantWrites := []string{closeWrite(7), closeWrite(9), "DELETE /git/refs/heads/" + syncBranch}
	if got := x.fake.writes(); !slices.Equal(got, wantWrites) {
		t.Errorf("writes = %v, want %v", got, wantWrites)
	}
	for _, p := range x.fake.pulls {
		if !p.closed {
			t.Errorf("pull request #%d is still open", p.number)
		}
	}
}

func TestWithdrawWithNoOpenSyncPullRequestOnlyReadsTheRepositoryAndItsPulls(t *testing.T) {
	tests := []struct {
		name  string
		setup func(x *fixture)
	}{
		{"no pull request at all", func(*fixture) {}},
		{"a leftover sync branch and no pull request", func(x *fixture) { x.fake.branches[syncBranch] = initialHead }},
		{"only a closed sync pull request", func(x *fixture) {
			x.fake.pulls = []*pullState{{number: 7, head: syncBranch, base: "main", closed: true}}
		}},
		{"open pull requests from other branches and into other bases", func(x *fixture) {
			x.fake.pulls = []*pullState{
				{number: 3, head: "feature", base: "main"},
				{number: 4, head: syncBranch, base: "release"},
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newFixture(t)
			tt.setup(x)

			report := x.withdraw(t)

			requireOutcome(t, &report, workflowsync.OutcomeOff)
			if report.Detail != "" || report.String() != testOwner+"/"+testRepo+": off" {
				t.Errorf("report = %q (detail %q), want a bare off line", report.String(), report.Detail)
			}
			if got, want := requestLines(x.fake), []string{"GET ", "GET /pulls"}; !slices.Equal(got, want) {
				t.Errorf("requests = %v, want %v", got, want)
			}
		})
	}
}

func TestWithdrawLeavesAnArchivedRepositoryAloneAfterReadingIt(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	x.fake.archived = true

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeOff)
	if report.Detail != "" {
		t.Errorf("Detail = %q, want none for an archived repository", report.Detail)
	}
	if got, want := requestLines(x.fake), []string{"GET "}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if x.fake.pulls[0].closed {
		t.Error("the pull request of an archived repository was closed")
	}
}

func TestWithdrawOfARepositoryThatDoesNotExistIsOffWithoutFurtherRequests(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	x.fake.hook = hookRefusingGET(repoPrefix, http.StatusNotFound)

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeOff)
	if report.Detail != "" {
		t.Errorf("Detail = %q, want none", report.Detail)
	}
	if got, want := requestLines(x.fake), []string{"GET "}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
}

func TestWithdrawFailsWhenGitHubAnswersForAnotherOwnerAndMakesNoFurtherRequest(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	x.fake.ownerLogin = "someone-else"

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !strings.Contains(report.Err.Error(), "another owner") || !strings.Contains(report.Err.Error(), "someone-else/"+testRepo) {
		t.Errorf("Err = %q, want it to say the repository answers for someone-else/%s", report.Err, testRepo)
	}
	if got, want := requestLines(x.fake), []string{"GET "}; !slices.Equal(got, want) {
		t.Errorf("requests = %v, want %v", got, want)
	}
	if x.fake.pulls[0].closed {
		t.Error("a pull request of another owner's repository was closed")
	}
}

func TestWithdrawTakesTheOwnerOfTheRepositoryIgnoringCase(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7)
	x.fake.ownerLogin = "ABROSIMOV"

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeOff)
	if !x.fake.pulls[0].closed {
		t.Error("pull request #7 is still open")
	}
}

func TestWithdrawNamesThePermissionARefusedRequestNeeds(t *testing.T) {
	tests := []struct {
		name          string
		method        string
		path          string
		want          string
		wantWrites    []string
		branchStays   bool
		pullStaysOpen bool
	}{
		{"reading the repository", http.MethodGet, repoPrefix, "(Metadata: read)", nil, true, true},
		{"listing the pull requests", http.MethodGet, repoPrefix + "/pulls", "(Pull requests: read)", nil, true, true},
		{"closing the pull request", http.MethodPatch, repoPrefix + "/pulls/7", "(Pull requests: write)", []string{closeWrite(7)}, true, true},
		{
			"deleting the branch", http.MethodDelete, repoPrefix + "/git/refs/heads/" + syncBranch, "(Contents: write)",
			[]string{closeWrite(7), "DELETE /git/refs/heads/" + syncBranch}, true, false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x := newFixture(t)
			x.inSyncWithOpenSyncPulls(7)
			x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
				if r.method == tt.method && r.path == tt.path {
					return http.StatusForbidden, `{"message":"Resource not accessible by personal access token"}`, true
				}
				return 0, "", false
			}

			report := x.withdraw(t)

			requireOutcome(t, &report, workflowsync.OutcomeFailed)
			if !errors.Is(report.Err, github.ErrPermission) || !strings.Contains(report.Err.Error(), tt.want) {
				t.Errorf("Err = %v, want ErrPermission naming %s", report.Err, tt.want)
			}
			if got := x.fake.writes(); !slices.Equal(got, tt.wantWrites) {
				t.Errorf("writes = %v, want %v", got, tt.wantWrites)
			}
			if _, exists := x.fake.branches[syncBranch]; exists != tt.branchStays {
				t.Errorf("sync branch exists = %t, want %t", exists, tt.branchStays)
			}
			if x.fake.pulls[0].closed == tt.pullStaysOpen {
				t.Errorf("pull request #7 closed = %t, want %t", x.fake.pulls[0].closed, !tt.pullStaysOpen)
			}
		})
	}
}

func TestWithdrawReportsAFailureWithTheRepositoryAndTheReason(t *testing.T) {
	x := newFixture(t)
	x.fake.hook = hookRefusingGET(repoPrefix, http.StatusInternalServerError)

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if want := testOwner + "/" + testRepo + ": failed: " + report.Err.Error(); report.String() != want {
		t.Errorf("String() = %q, want %q", report.String(), want)
	}
	if github.StatusOf(report.Err) != http.StatusInternalServerError {
		t.Errorf("Err = %v, want the 500 status error", report.Err)
	}
}

func TestWithdrawStopsAtTheFirstPullRequestItCannotCloseAndKeepsTheBranch(t *testing.T) {
	x := newFixture(t)
	x.inSyncWithOpenSyncPulls(7, 9, 11)
	x.fake.hook = func(_ *fakeGitHub, r *logged, _ int) (int, string, bool) {
		if r.method == http.MethodPatch && r.path == repoPrefix+"/pulls/9" {
			return http.StatusUnprocessableEntity, `{"message":"Validation Failed"}`, true
		}
		return 0, "", false
	}

	report := x.withdraw(t)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !strings.Contains(report.Err.Error(), "closing pull request #9 of "+testOwner+"/"+testRepo) {
		t.Errorf("Err = %q, want it to name the pull request that could not be closed", report.Err)
	}
	if got, want := x.fake.writes(), []string{closeWrite(7), closeWrite(9)}; !slices.Equal(got, want) {
		t.Errorf("writes = %v, want %v", got, want)
	}
	if _, exists := x.fake.branches[syncBranch]; !exists {
		t.Error("the sync branch was deleted although a pull request from it is still open")
	}
}

func TestWithdrawWithACancelledContextFailsWithoutAnyRequest(t *testing.T) {
	x := newFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	entry := entryFor(rendering)
	entry.Setting.Stage = fleetpolicy.StageOff

	report := x.syncer.Withdraw(ctx, entry)

	requireOutcome(t, &report, workflowsync.OutcomeFailed)
	if !errors.Is(report.Err, context.Canceled) {
		t.Errorf("Err = %v, want context.Canceled", report.Err)
	}
	if got := len(x.fake.requests()); got != 0 {
		t.Errorf("got %d requests, want none", got)
	}
}
