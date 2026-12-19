//go:build unit

package github_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	repositoryURL = "/repos/" + testOwner + "/" + testRepo
	workflowFile  = ".github/workflows/baseline.yml"
	workflowURL   = repositoryURL + "/contents/" + workflowFile
	refsURL       = repositoryURL + "/git/refs"
	syncBranch    = "fleet-baseline-sync"
	syncRefURL    = refsURL + "/heads/" + syncBranch
)

type commitRequest struct {
	Query     string `json:"query"`
	Variables struct {
		Input struct {
			Branch struct {
				RepositoryNameWithOwner string `json:"repositoryNameWithOwner"`
				BranchName              string `json:"branchName"`
			} `json:"branch"`
			Message struct {
				Headline string `json:"headline"`
				Body     string `json:"body"`
			} `json:"message"`
			ExpectedHeadOid string `json:"expectedHeadOid"`
			FileChanges     struct {
				Additions []struct {
					Path     string `json:"path"`
					Contents string `json:"contents"`
				} `json:"additions"`
			} `json:"fileChanges"`
		} `json:"input"`
	} `json:"variables"`
}

func fileAnswer(content []byte) map[string]any {
	return map[string]any{"type": "file", "encoding": "base64", "content": wrapBase64(content)}
}

// wrapBase64 breaks the encoding into lines of 60 characters, as the contents API does.
func wrapBase64(content []byte) string {
	encoded := base64.StdEncoding.EncodeToString(content)
	var wrapped strings.Builder
	for len(encoded) > 60 {
		wrapped.WriteString(encoded[:60] + "\n")
		encoded = encoded[60:]
	}
	return wrapped.String() + encoded + "\n"
}

func commitAnswer(oid string) map[string]any {
	return map[string]any{"data": map[string]any{"createCommitOnBranch": map[string]any{"commit": map[string]any{"oid": oid}}}}
}

func commitChange() *github.BranchChange {
	return &github.BranchChange{
		Owner: testOwner, Repo: testRepo, Branch: syncBranch + "-next", ExpectedHead: "head-sha",
		Headline: "Sync the fleet baseline workflow", Body: "Rendered by workflow-sync.",
		Files: []github.File{{Path: workflowFile, Content: []byte("name: baseline\n")}},
	}
}

func decodeCommitRequest(t *testing.T, body string) commitRequest {
	t.Helper()
	var decoded commitRequest
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("the request %q is not JSON: %v", body, err)
	}
	return decoded
}

func TestRepositoryReadsOneRepositoryByName(t *testing.T) {
	routes := map[string]handler{repositoryURL: respondJSON(repoJSON(testRepo, map[string]any{"archived": true, "default_branch": "trunk"}))}
	client, fake := newFakeGitHub(t, routes)

	repo, err := client.Repository(t.Context(), testOwner, testRepo)

	if err != nil || repo.Name != testRepo || repo.Owner.Login != testOwner || !repo.Archived || repo.DefaultBranch != "trunk" || repo.Fork {
		t.Errorf("Repository = %+v, %v; want the archived repository project of %s on trunk", repo, err, testOwner)
	}
	requirePaths(t, fake, repositoryURL)
	requireAuthorisedGets(t, fake.Requests())
}

func TestRepositoryEscapesTheNamesAndNamesTheRepositoryOnFailure(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{"/repos/a%20b/c%2Fd": respond(http.StatusInternalServerError, "boom")})

	_, err := client.Repository(t.Context(), "a b", "c/d")

	requireFailure(t, err, github.ErrStatus)
	if want := "reading a b/c/d: "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	requirePaths(t, fake, "/repos/a%20b/c%2Fd")
}

func TestRepositoryAsksForTheMetadataPermission(t *testing.T) {
	routes := map[string]handler{repositoryURL: respondJSON(repoJSON(testRepo, nil))}
	requireRefusalsNamePermission(t, routes, repositoryURL, github.PermissionMetadata, func(t *testing.T, client *github.Client) error {
		_, err := client.Repository(t.Context(), testOwner, testRepo)
		return err
	})
}

func TestFileContentDecodesTheWrappedBase64OfAnyBytes(t *testing.T) {
	allBytes := make([]byte, 0, 256*3)
	for range 3 {
		for b := range 256 {
			allBytes = append(allBytes, byte(b))
		}
	}
	tests := []struct {
		name    string
		content []byte
	}{
		{"a text file", []byte("name: baseline\non: push\n")},
		{"no trailing newline", []byte("name: baseline")},
		{"every byte value", allBytes},
		{"an empty file", []byte{}},
		{"carriage returns", []byte("a\r\nb\r\n")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{workflowURL: respondJSON(fileAnswer(tt.content))})

			content, found, err := client.FileContent(t.Context(), testOwner, testRepo, workflowFile, "head-sha")

			if err != nil || !found || !bytes.Equal(content, tt.content) {
				t.Errorf("FileContent = %q, %t, %v; want %q found", content, found, err, tt.content)
			}
			requirePaths(t, fake, workflowURL)
			if got := fake.Requests()[0].Query.Get("ref"); got != "head-sha" {
				t.Errorf("ref = %q, want head-sha", got)
			}
		})
	}
}

func TestFileContentEscapesThePathSegmentsAndTheRef(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{repositoryURL + "/contents/docs/a%20b.yml": respondJSON(fileAnswer([]byte("x")))})

	_, found, err := client.FileContent(t.Context(), testOwner, testRepo, "docs/a b.yml", "feature/x y&z=1")

	if err != nil || !found {
		t.Fatalf("FileContent = %t, %v; want the file found", found, err)
	}
	if got := fake.Requests()[0].Query.Get("ref"); got != "feature/x y&z=1" {
		t.Errorf("ref = %q, want the ref whole, not split at & or =", got)
	}
	if got := fake.Requests()[0].Query; len(got) != 1 {
		t.Errorf("query = %v, want only ref", got)
	}
}

func TestFileContentReportsAMissingFileWithoutAnError(t *testing.T) {
	client, fake := newFakeGitHub(t, map[string]handler{workflowURL: respond(http.StatusNotFound, `{"message":"Not Found"}`)})

	content, found, err := client.FileContent(t.Context(), testOwner, testRepo, workflowFile, "head-sha")

	if err != nil || found || content != nil {
		t.Errorf("FileContent = %q, %t, %v; want nothing found and no error", content, found, err)
	}
	requirePaths(t, fake, workflowURL)
	requireBackoffs(t, fake)
}

func TestFileContentFailuresOtherThanNotFoundKeepTheirStatus(t *testing.T) {
	tests := []struct {
		name       string
		respond    handler
		status     int
		permission bool
	}{
		{"forbidden", respond(http.StatusForbidden, `{"message":"Resource not accessible"}`), http.StatusForbidden, true},
		{
			"rate limit spent",
			respondWithHeaders(http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}, "limit"),
			http.StatusForbidden, false,
		},
		{"unauthorised", respond(http.StatusUnauthorized, "bad credentials"), http.StatusUnauthorized, false},
		{"server error", respond(http.StatusInternalServerError, "boom"), http.StatusInternalServerError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{workflowURL: tt.respond})

			content, found, err := client.FileContent(t.Context(), testOwner, testRepo, workflowFile, "head-sha")

			requireFailure(t, err, github.ErrStatus)
			if github.StatusOf(err) != tt.status || content != nil || found {
				t.Errorf("FileContent = %q, %t, %v; want the %d failure and nothing found", content, found, err, tt.status)
			}
			if got := errors.Is(err, github.ErrPermission); got != tt.permission {
				t.Errorf("errors.Is(err, ErrPermission) = %t, want %t", got, tt.permission)
			}
			if got := strings.Contains(err.Error(), "(Contents: read)"); got != tt.permission {
				t.Errorf("err = %q names (Contents: read): %t, want %t", err, got, tt.permission)
			}
		})
	}
}

func TestFileContentRefusesWhatIsNotARegularFileOfAtMostOneMegabyte(t *testing.T) {
	tests := []struct {
		name   string
		answer any
		want   error
	}{
		{"a directory listing", []map[string]any{{"type": "file", "name": "baseline.yml"}}, nil},
		{"a directory", map[string]any{"type": "dir", "entries": []string{}}, github.ErrNotAFile},
		{"a symlink", map[string]any{"type": "symlink", "target": "ci.yml"}, github.ErrNotAFile},
		{"a submodule", map[string]any{"type": "submodule", "submodule_git_url": "https://example.test/x.git"}, github.ErrNotAFile},
		{"a file over 1 MB", map[string]any{"type": "file", "encoding": "none", "content": ""}, github.ErrNotAFile},
		{"a file in an unknown encoding", map[string]any{"type": "file", "encoding": "utf-8", "content": "name: x"}, github.ErrNotAFile},
		{"an answer without a type", map[string]any{"encoding": "base64", "content": wrapBase64([]byte("x"))}, github.ErrNotAFile},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{workflowURL: respondJSON(tt.answer)})

			content, found, err := client.FileContent(t.Context(), testOwner, testRepo, workflowFile, "head-sha")

			if err == nil || found || content != nil {
				t.Fatalf("FileContent = %q, %t, %v; want an error and nothing found", content, found, err)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if !strings.Contains(err.Error(), workflowFile) {
				t.Errorf("err = %q, want it to name %s", err, workflowFile)
			}
		})
	}
}

func TestFileContentReportsBase64ItCannotDecode(t *testing.T) {
	answer := map[string]any{"type": "file", "encoding": "base64", "content": "not base64 !!!"}
	client, _ := newFakeGitHub(t, map[string]handler{workflowURL: respondJSON(answer)})

	content, found, err := client.FileContent(t.Context(), testOwner, testRepo, workflowFile, "head-sha")

	if err == nil || found || content != nil || errors.Is(err, github.ErrNotAFile) {
		t.Fatalf("FileContent = %q, %t, %v; want a decoding error that is not ErrNotAFile", content, found, err)
	}
	if !strings.HasPrefix(err.Error(), "decoding reading "+workflowFile+" at head-sha in "+testOwner+"/"+testRepo) {
		t.Errorf("err = %q, want it to say which file could not be decoded", err)
	}
}

func TestCommitParentsListsTheParentsInOrder(t *testing.T) {
	tests := []struct {
		name    string
		parents []map[string]any
		want    []string
	}{
		{"one parent", []map[string]any{{"sha": "p1"}}, []string{"p1"}},
		{"a merge", []map[string]any{{"sha": "p2"}, {"sha": "p1"}}, []string{"p2", "p1"}},
		{"a root commit", []map[string]any{}, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fake := newFakeGitHub(t, map[string]handler{commitURL: respondJSON(map[string]any{"parents": tt.parents})})

			parents, err := client.CommitParents(t.Context(), testOwner, testRepo, testSHA)

			if err != nil || parents == nil || strings.Join(parents, ",") != strings.Join(tt.want, ",") {
				t.Errorf("CommitParents = %#v, %v; want %v", parents, err, tt.want)
			}
			requirePaths(t, fake, commitURL)
		})
	}
}

func TestCommitParentsFailureNamesTheCommitAndAsksForTheContentsPermission(t *testing.T) {
	routes := map[string]handler{commitURL: respondJSON(map[string]any{"parents": []map[string]any{}})}
	requireRefusalsNamePermission(t, routes, commitURL, github.PermissionContents, func(t *testing.T, client *github.Client) error {
		parents, err := client.CommitParents(t.Context(), testOwner, testRepo, testSHA)
		if parents != nil {
			t.Errorf("CommitParents = %v, want none alongside an error", parents)
		}
		return err
	})
	client, _ := newFakeGitHub(t, map[string]handler{commitURL: respond(http.StatusInternalServerError, "boom")})

	_, err := client.CommitParents(t.Context(), testOwner, testRepo, testSHA)

	want := "reading the commit " + testSHA + " of " + testOwner + "/" + testRepo + ": "
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %v, want it to start with %q", err, want)
	}
}

func TestCreateCommitOnBranchSendsTheMutationForTheExpectedHeadAndReturnsTheNewCommit(t *testing.T) {
	recorded := &recorder{t: t}
	client, fake := newFakeGitHub(t, map[string]handler{graphQLPath: recorded.wrap(respondJSON(commitAnswer("new-commit-sha")))})
	change := commitChange()
	change.Files = []github.File{
		{Path: workflowFile, Content: []byte("name: baseline\r\n\x00\xff")},
		{Path: ".github/workflows/second.yml", Content: []byte{}},
	}

	oid, err := client.CreateCommitOnBranch(t.Context(), change)

	if err != nil || oid != "new-commit-sha" {
		t.Fatalf("CreateCommitOnBranch = %q, %v; want new-commit-sha", oid, err)
	}
	requirePaths(t, fake, graphQLPath)
	sent := recorded.All()[0]
	if sent.Method != http.MethodPost {
		t.Errorf("method = %s, want POST", sent.Method)
	}
	request := decodeCommitRequest(t, sent.Body)
	if !strings.Contains(request.Query, "createCommitOnBranch") || !strings.Contains(request.Query, "CreateCommitOnBranchInput") {
		t.Errorf("query = %q, want the createCommitOnBranch mutation", request.Query)
	}
	input := request.Variables.Input
	if input.Branch.RepositoryNameWithOwner != testOwner+"/"+testRepo || input.Branch.BranchName != syncBranch+"-next" {
		t.Errorf("branch = %+v, want %s/%s on %s-next", input.Branch, testOwner, testRepo, syncBranch)
	}
	if input.ExpectedHeadOid != "head-sha" {
		t.Errorf("expectedHeadOid = %q, want head-sha", input.ExpectedHeadOid)
	}
	if input.Message.Headline != change.Headline || input.Message.Body != change.Body {
		t.Errorf("message = %+v, want the headline and body of the change", input.Message)
	}
	requireAdditions(t, &request, change.Files)
}

func requireAdditions(t *testing.T, request *commitRequest, files []github.File) {
	t.Helper()
	additions := request.Variables.Input.FileChanges.Additions
	if len(additions) != len(files) {
		t.Fatalf("additions = %+v, want the %d files in order", additions, len(files))
	}
	for i, file := range files {
		decoded, err := base64.StdEncoding.DecodeString(additions[i].Contents)
		if additions[i].Path != file.Path || err != nil || !bytes.Equal(decoded, file.Content) {
			t.Errorf("addition %d = %q with %q, %v; want %s with %q as base64", i, additions[i].Path, decoded, err, file.Path, file.Content)
		}
	}
}

func TestCreateCommitOnBranchSendsNoBodyWhenThereIsNone(t *testing.T) {
	recorded := &recorder{t: t}
	client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: recorded.wrap(respondJSON(commitAnswer("sha")))})
	change := commitChange()
	change.Body = ""

	_, err := client.CreateCommitOnBranch(t.Context(), change)

	if err != nil {
		t.Fatalf("CreateCommitOnBranch: %v", err)
	}
	if body := recorded.Bodies()[0]; strings.Contains(body, `"body"`) {
		t.Errorf("request = %s, want no message body", body)
	}
}

func TestCreateCommitOnBranchWithNoFilesSendsAnEmptyListNotNull(t *testing.T) {
	recorded := &recorder{t: t}
	client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: recorded.wrap(respondJSON(commitAnswer("sha")))})
	change := commitChange()
	change.Files = nil

	_, err := client.CreateCommitOnBranch(t.Context(), change)

	if err != nil {
		t.Fatalf("CreateCommitOnBranch: %v", err)
	}
	if body := recorded.Bodies()[0]; !strings.Contains(body, `"additions":[]`) {
		t.Errorf("request = %s, want an empty list of additions", body)
	}
}

func TestCreateCommitOnBranchRetriesAGatewayFailureWithTheSameRequest(t *testing.T) {
	recorded := &recorder{t: t}
	route := recorded.wrap(failThenServe(2, http.StatusBadGateway, respondJSON(commitAnswer("sha"))))
	client, fake := newFakeGitHub(t, map[string]handler{graphQLPath: route})

	oid, err := client.CreateCommitOnBranch(t.Context(), commitChange())

	if err != nil || oid != "sha" {
		t.Fatalf("CreateCommitOnBranch = %q, %v; want sha after two retries", oid, err)
	}
	bodies := recorded.Bodies()
	if len(bodies) != 3 || bodies[0] != bodies[1] || bodies[1] != bodies[2] || !strings.Contains(bodies[2], "head-sha") {
		t.Errorf("bodies = %q, want the same request three times", bodies)
	}
	requireBackoffs(t, fake, 1, 2)
}

func TestCreateCommitOnBranchFailsOnGraphQLErrors(t *testing.T) {
	answer := map[string]any{"errors": []map[string]any{{"type": "STALE_DATA", "message": "Expected branch to point to head-sha"}}}
	client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respondJSON(answer)})

	oid, err := client.CreateCommitOnBranch(t.Context(), commitChange())

	requireFailure(t, err, github.ErrGraphQL)
	if oid != "" {
		t.Errorf("oid = %q, want none alongside an error", oid)
	}
	operation := "committing on the branch " + syncBranch + "-next of " + testOwner + "/" + testRepo
	for _, want := range []string{operation, "STALE_DATA: Expected branch"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want it to contain %q", err, want)
		}
	}
}

func TestCreateCommitOnBranchFailsWhenTheAnswerCarriesNoCommit(t *testing.T) {
	answers := map[string]map[string]any{
		"a null mutation result": {"data": map[string]any{"createCommitOnBranch": nil}},
		"a null commit":          {"data": map[string]any{"createCommitOnBranch": map[string]any{"commit": nil}}},
		"an empty oid":           commitAnswer(""),
	}
	for name, answer := range answers {
		t.Run(name, func(t *testing.T) {
			client, _ := newFakeGitHub(t, map[string]handler{graphQLPath: respondJSON(answer)})

			oid, err := client.CreateCommitOnBranch(t.Context(), commitChange())

			if err == nil {
				t.Errorf("CreateCommitOnBranch = %q, nil; want an error rather than a branch to be created at no commit", oid)
			}
		})
	}
}

func TestCreateCommitOnBranchAsksForTheContentsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, graphQLPath, github.PermissionContents, func(t *testing.T, client *github.Client) error {
		oid, err := client.CreateCommitOnBranch(t.Context(), commitChange())
		if oid != "" {
			t.Errorf("oid = %q, want none alongside an error", oid)
		}
		return err
	})
}

func TestCreateBranchPostsTheRefAtTheCommit(t *testing.T) {
	for _, branch := range []string{syncBranch, "release/1.0"} {
		t.Run(branch, func(t *testing.T) {
			recorded := &recorder{t: t}
			client, fake := newFakeGitHub(t, map[string]handler{refsURL: recorded.wrap(respondWithJSON(http.StatusCreated, map[string]any{}))})

			err := client.CreateBranch(t.Context(), testOwner, testRepo, branch, "commit-sha")

			if err != nil {
				t.Fatalf("CreateBranch: %v", err)
			}
			requirePaths(t, fake, refsURL)
			requireEveryBody(t, recorded, 1, `{"ref":"refs/heads/`+branch+`","sha":"commit-sha"}`)
			if method := recorded.All()[0].Method; method != http.MethodPost {
				t.Errorf("method = %s, want POST", method)
			}
		})
	}
}

func TestCreateBranchFailureNamesTheBranchAndKeepsTheStatus(t *testing.T) {
	exists := respond(http.StatusUnprocessableEntity, `{"message":"Reference already exists"}`)
	client, _ := newFakeGitHub(t, map[string]handler{refsURL: exists})

	err := client.CreateBranch(t.Context(), testOwner, testRepo, syncBranch, "commit-sha")

	requireFailure(t, err, github.ErrStatus)
	if want := "creating the branch " + syncBranch + " of " + testOwner + "/" + testRepo + ": "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
	if github.StatusOf(err) != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "Reference already exists") {
		t.Errorf("err = %q, want the 422 and GitHub's message", err)
	}
}

func TestCreateBranchAsksForTheContentsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, refsURL, github.PermissionContents, func(t *testing.T, client *github.Client) error {
		return client.CreateBranch(t.Context(), testOwner, testRepo, syncBranch, "commit-sha")
	})
}

func TestMoveBranchForcesTheRefOntoTheCommit(t *testing.T) {
	tests := []struct {
		branch string
		path   string
	}{
		{syncBranch, syncRefURL},
		{"release/1.0", refsURL + "/heads/release/1.0"},
		{"my branch", refsURL + "/heads/my%20branch"},
	}
	for _, tt := range tests {
		t.Run(tt.branch, func(t *testing.T) {
			recorded := &recorder{t: t}
			client, fake := newFakeGitHub(t, map[string]handler{tt.path: recorded.wrap(respondJSON(map[string]any{}))})

			err := client.MoveBranch(t.Context(), testOwner, testRepo, tt.branch, "commit-sha")

			if err != nil {
				t.Fatalf("MoveBranch: %v", err)
			}
			requirePaths(t, fake, tt.path)
			requireEveryBody(t, recorded, 1, `{"sha":"commit-sha","force":true}`)
			if method := recorded.All()[0].Method; method != http.MethodPatch {
				t.Errorf("method = %s, want PATCH", method)
			}
		})
	}
}

func TestMoveBranchFailureNamesTheBranchAndTheCommit(t *testing.T) {
	missing := respond(http.StatusUnprocessableEntity, `{"message":"Object does not exist"}`)
	client, _ := newFakeGitHub(t, map[string]handler{syncRefURL: missing})

	err := client.MoveBranch(t.Context(), testOwner, testRepo, syncBranch, "commit-sha")

	requireFailure(t, err, github.ErrStatus)
	want := "moving the branch " + syncBranch + " of " + testOwner + "/" + testRepo + " to commit-sha: "
	if !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestMoveBranchAsksForTheContentsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, syncRefURL, github.PermissionContents, func(t *testing.T, client *github.Client) error {
		return client.MoveBranch(t.Context(), testOwner, testRepo, syncBranch, "commit-sha")
	})
}

func TestDeleteBranchSendsADELETEForTheRef(t *testing.T) {
	for _, tt := range []struct{ branch, path string }{
		{syncBranch + "-next", refsURL + "/heads/" + syncBranch + "-next"},
		{"feature/x", refsURL + "/heads/feature/x"},
	} {
		t.Run(tt.branch, func(t *testing.T) {
			recorded := &recorder{t: t}
			client, fake := newFakeGitHub(t, map[string]handler{tt.path: recorded.wrap(respond(http.StatusNoContent, ""))})

			err := client.DeleteBranch(t.Context(), testOwner, testRepo, tt.branch)

			if err != nil {
				t.Fatalf("DeleteBranch: %v", err)
			}
			requirePaths(t, fake, tt.path)
			if sent := recorded.All()[0]; sent.Method != http.MethodDelete || sent.Body != "" {
				t.Errorf("request = %s with body %q, want DELETE without a body", sent.Method, sent.Body)
			}
		})
	}
}

func TestDeleteBranchFailureNamesTheBranch(t *testing.T) {
	missing := respond(http.StatusUnprocessableEntity, `{"message":"Reference does not exist"}`)
	client, _ := newFakeGitHub(t, map[string]handler{syncRefURL: missing})

	err := client.DeleteBranch(t.Context(), testOwner, testRepo, syncBranch)

	requireFailure(t, err, github.ErrStatus)
	if want := "deleting the branch " + syncBranch + " of " + testOwner + "/" + testRepo + ": "; !strings.HasPrefix(err.Error(), want) {
		t.Errorf("err = %q, want it to start with %q", err, want)
	}
}

func TestDeleteBranchAsksForTheContentsWritePermission(t *testing.T) {
	requireWriteRefusalsNamePermission(t, syncRefURL, github.PermissionContents, func(t *testing.T, client *github.Client) error {
		return client.DeleteBranch(t.Context(), testOwner, testRepo, syncBranch)
	})
}
