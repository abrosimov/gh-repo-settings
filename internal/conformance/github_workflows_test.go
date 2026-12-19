//go:build unit

package conformance_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	workflowsSHA = "sha-workflows"
	projectName  = "project"
)

func blobPathOf(sha string) string { return repoPath(projectName) + "/git/blobs/" + sha }

func blobAnswer(content []byte) map[string]any {
	encoded := base64.StdEncoding.EncodeToString(content)
	var wrapped strings.Builder
	for len(encoded) > 60 {
		wrapped.WriteString(encoded[:60] + "\n")
		encoded = encoded[60:]
	}
	return map[string]any{"encoding": "base64", "content": wrapped.String() + encoded + "\n", "size": len(content)}
}

func headRoute() handler {
	return respondJSON(map[string]any{"object": map[string]any{"sha": headSHA}})
}

func projectRepository() *conformance.Repository {
	return &conformance.Repository{Owner: testOwner, Name: projectName, DefaultBranch: defaultBranch}
}

// snapshotRoutes serves a repository with workflows b.yml and a.yaml, in that order, beside entries that
// are not workflows.
func snapshotRoutes() map[string]handler {
	return map[string]handler{
		refPathOf(projectName): headRoute(),
		treeAt(projectName, headSHA): respondJSON(treeJSON(
			blobEntry("README.md"), treeEntry(".github", dotGitHubSHA), blobEntry("Taskfile.yml"), treeEntry("docs", docsSHA))),
		treeAt(projectName, dotGitHubSHA): respondJSON(treeJSON(
			blobEntry("CODEOWNERS"), treeEntry("workflows", workflowsSHA), blobEntry("labels.json"))),
		treeAt(projectName, workflowsSHA): respondJSON(treeJSON(
			blobEntry("b.yml"), blobEntry("a.yaml"), blobEntry("notes.txt"),
			commitEntry("sub.yml"), blobEntry("notyml"), blobEntry("x.yml.bak"), blobEntry("UPPER.YML"))),
		blobPathOf("sha-b.yml"):  respondJSON(blobAnswer([]byte("name: b\non: push\n"))),
		blobPathOf("sha-a.yaml"): respondJSON(blobAnswer([]byte("name: a\r\non: push\r\n\x00"))),
	}
}

func readWorkflows(t *testing.T, routes map[string]handler) (*conformance.WorkflowSnapshot, *fakeGitHub, error) {
	t.Helper()
	client, fake := newFakeGitHub(t, routes)
	snapshot, err := client.ReadWorkflows(t.Context(), projectRepository())
	return snapshot, fake, err
}

func TestReadWorkflowsReadsTheEntriesAndEveryYAMLWorkflowAtTheHeadOfTheDefaultBranch(t *testing.T) {
	snapshot, fake, err := readWorkflows(t, snapshotRoutes())

	if err != nil {
		t.Fatalf("ReadWorkflows: %v", err)
	}
	if snapshot.HeadSHA != headSHA {
		t.Errorf("HeadSHA = %q, want %q", snapshot.HeadSHA, headSHA)
	}
	wantFiles := []string{
		"README.md", ".github", "Taskfile.yml", "docs",
		".github/CODEOWNERS", ".github/workflows", ".github/labels.json",
	}
	if !slices.Equal(snapshot.Files, wantFiles) {
		t.Errorf("Files = %v, want %v", snapshot.Files, wantFiles)
	}
	wantWorkflows := []github.File{
		{Path: ".github/workflows/b.yml", Content: []byte("name: b\non: push\n")},
		{Path: ".github/workflows/a.yaml", Content: []byte("name: a\r\non: push\r\n\x00")},
	}
	if len(snapshot.Workflows) != len(wantWorkflows) {
		t.Fatalf("Workflows = %+v, want %+v", snapshot.Workflows, wantWorkflows)
	}
	for i, want := range wantWorkflows {
		if got := snapshot.Workflows[i]; got.Path != want.Path || !bytes.Equal(got.Content, want.Content) {
			t.Errorf("Workflows[%d] = %q %q, want %q %q", i, got.Path, got.Content, want.Path, want.Content)
		}
	}
	wantPaths := []string{
		refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA), treeAt(projectName, workflowsSHA),
		blobPathOf("sha-b.yml"), blobPathOf("sha-a.yaml"),
	}
	if got := fake.Paths(); !slices.Equal(got, wantPaths) {
		t.Errorf("requested paths = %v, want %v", got, wantPaths)
	}
	for i, request := range fake.Requests() {
		if request.Method != http.MethodGet || request.Header.Get("Authorization") != "Bearer "+testToken {
			t.Errorf("request %d = %s with %q, want an authorised GET", i, request.Method, request.Header.Get("Authorization"))
		}
	}
}

func TestReadWorkflowsReadsOnlyTheHeadWhateverTheBranchIsCalled(t *testing.T) {
	routes := snapshotRoutes()
	routes["/repos/"+testOwner+"/"+projectName+"/git/ref/heads/release/1.0"] = headRoute()
	client, fake := newFakeGitHub(t, routes)
	repo := projectRepository()
	repo.DefaultBranch = "release/1.0"

	snapshot, err := client.ReadWorkflows(t.Context(), repo)

	if err != nil || snapshot.HeadSHA != headSHA {
		t.Fatalf("ReadWorkflows = %+v, %v; want the snapshot of %s", snapshot, err, headSHA)
	}
	if got := fake.Count(treeAt(projectName, "release/1.0")); got != 0 {
		t.Errorf("the tree was read by branch name %d times, want 0: a branch can move between requests", got)
	}
}

func TestReadWorkflowsStopsWhereTheDirectoriesStop(t *testing.T) {
	tests := []struct {
		name      string
		root      []treeEntryJSON
		dotGitHub []treeEntryJSON
		wantFiles []string
		wantPaths []string
	}{
		{
			name:      "no .github",
			root:      []treeEntryJSON{blobEntry("README.md")},
			wantFiles: []string{"README.md"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA)},
		},
		{
			name:      ".github is a file",
			root:      []treeEntryJSON{blobEntry(".github")},
			wantFiles: []string{".github"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA)},
		},
		{
			name:      "no workflows directory",
			root:      []treeEntryJSON{treeEntry(".github", dotGitHubSHA)},
			dotGitHub: []treeEntryJSON{blobEntry("CODEOWNERS")},
			wantFiles: []string{".github", ".github/CODEOWNERS"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA)},
		},
		{
			name:      "workflows is a file",
			root:      []treeEntryJSON{treeEntry(".github", dotGitHubSHA)},
			dotGitHub: []treeEntryJSON{blobEntry("workflows")},
			wantFiles: []string{".github", ".github/workflows"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA)},
		},
		{
			name:      "an empty .github",
			root:      []treeEntryJSON{treeEntry(".github", dotGitHubSHA)},
			dotGitHub: nil,
			wantFiles: []string{".github"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA)},
		},
		{
			name:      "a workflow directory that is a submodule",
			root:      []treeEntryJSON{treeEntry(".github", dotGitHubSHA)},
			dotGitHub: []treeEntryJSON{commitEntry("workflows")},
			wantFiles: []string{".github", ".github/workflows"},
			wantPaths: []string{refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			routes := map[string]handler{
				refPathOf(projectName):       headRoute(),
				treeAt(projectName, headSHA): respondJSON(treeJSON(tt.root...)),
			}
			if tt.dotGitHub != nil || slices.ContainsFunc(tt.root, func(e treeEntryJSON) bool { return e.Type == "tree" }) {
				routes[treeAt(projectName, dotGitHubSHA)] = respondJSON(treeJSON(tt.dotGitHub...))
			}

			snapshot, fake, err := readWorkflows(t, routes)

			if err != nil {
				t.Fatalf("ReadWorkflows: %v", err)
			}
			if !slices.Equal(snapshot.Files, tt.wantFiles) {
				t.Errorf("Files = %v, want %v", snapshot.Files, tt.wantFiles)
			}
			if snapshot.Workflows == nil || len(snapshot.Workflows) != 0 {
				t.Errorf("Workflows = %#v, want an empty list", snapshot.Workflows)
			}
			if got := fake.Paths(); !slices.Equal(got, tt.wantPaths) {
				t.Errorf("requested paths = %v, want %v", got, tt.wantPaths)
			}
		})
	}
}

func TestReadWorkflowsOfAnEmptyWorkflowsDirectoryHasNoWorkflows(t *testing.T) {
	routes := snapshotRoutes()
	routes[treeAt(projectName, workflowsSHA)] = respondJSON(treeJSON())

	snapshot, _, err := readWorkflows(t, routes)

	if err != nil {
		t.Fatalf("ReadWorkflows: %v", err)
	}
	if snapshot.Workflows == nil || len(snapshot.Workflows) != 0 {
		t.Errorf("ReadWorkflows = %+v; want an empty list of workflows", snapshot)
	}
	if want := 7; len(snapshot.Files) != want {
		t.Errorf("Files = %v, want the %d entries of the root and .github", snapshot.Files, want)
	}
}

func TestReadWorkflowsReportsAnUnreadableTreeWhereverItIsRefused(t *testing.T) {
	trees := []struct {
		name string
		path string
	}{
		{"root tree", treeAt(projectName, headSHA)},
		{".github tree", treeAt(projectName, dotGitHubSHA)},
		{"workflows tree", treeAt(projectName, workflowsSHA)},
	}
	for _, tree := range trees {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(tree.name+" "+strconv.Itoa(status), func(t *testing.T) {
				routes := snapshotRoutes()
				routes[tree.path] = respond(status, `{"message":"refused"}`)

				snapshot, fake, err := readWorkflows(t, routes)

				if !errors.Is(err, conformance.ErrContentsUnreadable) || snapshot != nil {
					t.Fatalf("ReadWorkflows = %+v, %v; want ErrContentsUnreadable and no snapshot", snapshot, err)
				}
				if !strings.Contains(err.Error(), testOwner+"/"+projectName) || !strings.Contains(err.Error(), "read access to contents") {
					t.Errorf("err = %q, want it to name the repository and the permission", err)
				}
				if got := fake.Count(tree.path); got != 1 {
					t.Errorf("%s requested %d times, want 1", tree.path, got)
				}
				if got := fake.Count(blobPathOf("sha-b.yml")); got != 0 {
					t.Errorf("a blob was read %d times after a refused tree, want 0", got)
				}
				requireBackoffs(t, fake)
			})
		}
	}
}

func TestReadWorkflowsDoesNotBlameTheTokenForASpentRateLimitOnATree(t *testing.T) {
	spent := map[string]string{"X-RateLimit-Remaining": "0"}
	limited := respondWithHeaders(http.StatusForbidden, spent, `{"message":"API rate limit exceeded"}`)
	for _, path := range []string{treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA), treeAt(projectName, workflowsSHA)} {
		t.Run(path, func(t *testing.T) {
			routes := snapshotRoutes()
			routes[path] = limited

			snapshot, _, err := readWorkflows(t, routes)

			if err == nil || snapshot != nil {
				t.Fatalf("ReadWorkflows = %+v, %v; want an error", snapshot, err)
			}
			blamesTheToken := errors.Is(err, conformance.ErrContentsUnreadable)
			if blamesTheToken || !errors.Is(err, github.ErrStatus) || github.StatusOf(err) != http.StatusForbidden {
				t.Errorf("err = %v, want the 403 status error and no claim that the token lacks a permission", err)
			}
		})
	}
}

func TestReadWorkflowsNamesThePermissionAMissingOneRefusesAt(t *testing.T) {
	targets := []struct {
		name       string
		path       string
		permission string
	}{
		{"git ref", refPathOf(projectName), "Contents"},
		{"blob", blobPathOf("sha-a.yaml"), "Contents"},
	}
	for _, target := range targets {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(target.name+" "+strconv.Itoa(status), func(t *testing.T) {
				routes := snapshotRoutes()
				routes[target.path] = respond(status, `{"message":"Resource not accessible by personal access token"}`)

				snapshot, fake, err := readWorkflows(t, routes)

				if !errors.Is(err, github.ErrPermission) || snapshot != nil {
					t.Fatalf("ReadWorkflows = %+v, %v; want ErrPermission and no snapshot", snapshot, err)
				}
				if want := "(" + target.permission + ": read)"; !strings.Contains(err.Error(), want) {
					t.Errorf("err = %q, want it to name %s", err, want)
				}
				if github.StatusOf(err) != status {
					t.Errorf("StatusOf(err) = %d, want %d", github.StatusOf(err), status)
				}
				requireBackoffs(t, fake)
			})
		}
	}
}

func TestReadWorkflowsDoesNotBlameAPermissionForARateLimitOnABlob(t *testing.T) {
	routes := snapshotRoutes()
	routes[blobPathOf("sha-b.yml")] = respondWithHeaders(
		http.StatusForbidden, map[string]string{"Retry-After": "60"}, `{"message":"secondary rate limit"}`)

	_, _, err := readWorkflows(t, routes)

	if !errors.Is(err, github.ErrStatus) || errors.Is(err, github.ErrPermission) || strings.Contains(err.Error(), ": read)") {
		t.Errorf("err = %v, want the 403 without permission wording", err)
	}
}

func TestReadWorkflowsRefusesABlobItCannotRead(t *testing.T) {
	tests := []struct {
		name   string
		answer handler
		want   string
	}{
		{"an unknown encoding", respondJSON(map[string]any{"encoding": "utf-8", "content": "name: b"}), "unknown encoding"},
		{"no encoding", respondJSON(map[string]any{"content": "bmFtZTogYg=="}), "unknown encoding"},
		{"invalid base64", respondJSON(map[string]any{"encoding": "base64", "content": "not base64 !!!"}), "decoding reading the blob sha-b.yml"},
		{"a body that is not JSON", respond(http.StatusOK, "<html>"), "decoding"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			routes := snapshotRoutes()
			routes[blobPathOf("sha-b.yml")] = tt.answer

			snapshot, _, err := readWorkflows(t, routes)

			if err == nil || snapshot != nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReadWorkflows = %+v, %v; want an error containing %q and no snapshot", snapshot, err, tt.want)
			}
			if !strings.Contains(err.Error(), testOwner+"/"+projectName) {
				t.Errorf("err = %q, want it to name the repository", err)
			}
		})
	}
}

func TestReadWorkflowsReturnsNoPartialSnapshotWhenALaterBlobFails(t *testing.T) {
	routes := snapshotRoutes()
	routes[blobPathOf("sha-a.yaml")] = respond(http.StatusInternalServerError, "boom")

	snapshot, fake, err := readWorkflows(t, routes)

	if !errors.Is(err, github.ErrStatus) || snapshot != nil {
		t.Fatalf("ReadWorkflows = %+v, %v; want a status error and no snapshot", snapshot, err)
	}
	if got := fake.Count(blobPathOf("sha-b.yml")); got != 1 {
		t.Errorf("the first blob was read %d times, want 1", got)
	}
}

func TestReadWorkflowsRetriesATransientFailureOnEveryRequest(t *testing.T) {
	for path := range snapshotRoutes() {
		t.Run(path, func(t *testing.T) {
			routes := snapshotRoutes()
			routes[path] = failThenServe(2, http.StatusBadGateway, routes[path])

			snapshot, fake, err := readWorkflows(t, routes)

			if err != nil || len(snapshot.Workflows) != 2 {
				t.Fatalf("ReadWorkflows = %+v, %v; want both workflows after two retries", snapshot, err)
			}
			if got := fake.Count(path); got != 3 {
				t.Errorf("%s requested %d times, want 3", path, got)
			}
			requireBackoffs(t, fake, 1, 2)
		})
	}
}

func TestReadWorkflowsGivesUpAfterThreeAttemptsAndNamesTheFailedRequest(t *testing.T) {
	routes := snapshotRoutes()
	routes[blobPathOf("sha-b.yml")] = respond(http.StatusBadGateway, "<html>bad gateway</html>")

	snapshot, fake, err := readWorkflows(t, routes)

	if !errors.Is(err, github.ErrStatus) || snapshot != nil || github.StatusOf(err) != http.StatusBadGateway {
		t.Fatalf("ReadWorkflows = %+v, %v; want the 502 and no snapshot", snapshot, err)
	}
	if !strings.Contains(err.Error(), "reading the blob sha-b.yml of "+testOwner+"/"+projectName) {
		t.Errorf("err = %q, want it to name the blob and the repository", err)
	}
	if got := fake.Count(blobPathOf("sha-b.yml")); got != 3 {
		t.Errorf("the blob was requested %d times, want 3", got)
	}
}

const (
	actionsSHA     = "sha-actions"
	actionASHA     = "sha-action-a"
	subWorkflowSHA = "sha-sub-workflows"
)

// nestedRoutes serves a .github holding dependabot.yml, a submodule, non-YAML blobs, an actions tree
// with one action, and a workflows tree with a workflow and a subdirectory.
func nestedRoutes() map[string]handler {
	yaml := func(content string) handler { return respondJSON(blobAnswer([]byte(content))) }
	return map[string]handler{
		refPathOf(projectName): headRoute(),
		treeAt(projectName, headSHA): respondJSON(treeJSON(
			blobEntry("README.md"), treeEntry(".github", dotGitHubSHA))),
		treeAt(projectName, dotGitHubSHA): respondJSON(treeJSON(
			blobEntry("dependabot.yml"), treeEntry("actions", actionsSHA), blobEntry("labels.json"),
			commitEntry("vendored"), treeEntry("workflows", workflowsSHA))),
		treeAt(projectName, actionsSHA): respondJSON(treeJSON(
			treeEntry("a", actionASHA), commitEntry("submodule"), blobEntry("notes.md"))),
		treeAt(projectName, actionASHA): respondJSON(treeJSON(blobEntry("action.yml"), blobEntry("README.md"))),
		treeAt(projectName, workflowsSHA): respondJSON(treeJSON(
			blobEntry("ci.yml"), blobEntry("notes.txt"), treeEntry("sub", subWorkflowSHA))),
		treeAt(projectName, subWorkflowSHA): respondJSON(treeJSON(blobEntry("x.yml"), blobEntry("y.txt"))),
		blobPathOf("sha-ci.yml"):            yaml("name: ci\non: push\n"),
		blobPathOf("sha-dependabot.yml"):    yaml("version: 2\n"),
		blobPathOf("sha-action.yml"):        yaml("name: a\nruns:\n  using: node20\n"),
		blobPathOf("sha-x.yml"):             yaml("# nested\n"),
	}
}

func requireFiles(t *testing.T, label string, got, want []github.File) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %+v, want %+v", label, got, want)
	}
	for i := range want {
		if got[i].Path != want[i].Path || !bytes.Equal(got[i].Content, want[i].Content) {
			t.Errorf("%s[%d] = %q %q, want %q %q", label, i, got[i].Path, got[i].Content, want[i].Path, want[i].Content)
		}
	}
}

func TestReadWorkflowsReadsEveryOtherYAMLFileUnderDotGitHubAtAnyDepth(t *testing.T) {
	snapshot, fake, err := readWorkflows(t, nestedRoutes())

	if err != nil {
		t.Fatalf("ReadWorkflows: %v", err)
	}
	requireFiles(t, "Workflows", snapshot.Workflows, []github.File{
		{Path: ".github/workflows/ci.yml", Content: []byte("name: ci\non: push\n")},
	})
	requireFiles(t, "OtherYAML", snapshot.OtherYAML, []github.File{
		{Path: ".github/dependabot.yml", Content: []byte("version: 2\n")},
		{Path: ".github/actions/a/action.yml", Content: []byte("name: a\nruns:\n  using: node20\n")},
		{Path: ".github/workflows/sub/x.yml", Content: []byte("# nested\n")},
	})
	wantFiles := []string{
		"README.md", ".github",
		".github/dependabot.yml", ".github/actions", ".github/labels.json", ".github/vendored", ".github/workflows",
	}
	if !slices.Equal(snapshot.Files, wantFiles) {
		t.Errorf("Files = %v, want only the entries of the root and .github: %v", snapshot.Files, wantFiles)
	}
	requirePaths(t, fake,
		refPathOf(projectName), treeAt(projectName, headSHA), treeAt(projectName, dotGitHubSHA), treeAt(projectName, workflowsSHA),
		blobPathOf("sha-ci.yml"), blobPathOf("sha-dependabot.yml"),
		treeAt(projectName, actionsSHA), treeAt(projectName, actionASHA), blobPathOf("sha-action.yml"),
		treeAt(projectName, subWorkflowSHA), blobPathOf("sha-x.yml"))
	if got := fake.Count(treeAt(projectName, workflowsSHA)); got != 1 {
		t.Errorf("the workflows tree was requested %d times, want once", got)
	}
}

func TestReadWorkflowsTellsADirectoryNamedLikeAFileOrLikeWorkflowsApartFromTheRealOnes(t *testing.T) {
	const dirSHA, nestedSHA = "sha-dir-yml", "sha-nested-workflows"
	routes := map[string]handler{
		refPathOf(projectName):       headRoute(),
		treeAt(projectName, headSHA): respondJSON(treeJSON(treeEntry(".github", dotGitHubSHA))),
		treeAt(projectName, dotGitHubSHA): respondJSON(treeJSON(
			treeEntry("dir.yml", dirSHA), treeEntry("actions", actionsSHA))),
		treeAt(projectName, dirSHA):     respondJSON(treeJSON(blobEntry("inner.yaml"))),
		treeAt(projectName, actionsSHA): respondJSON(treeJSON(treeEntry("workflows", nestedSHA))),
		treeAt(projectName, nestedSHA):  respondJSON(treeJSON(blobEntry("n.yml"))),
		blobPathOf("sha-inner.yaml"):    respondJSON(blobAnswer([]byte("# inner\n"))),
		blobPathOf("sha-n.yml"):         respondJSON(blobAnswer([]byte("# n\n"))),
	}

	snapshot, _, err := readWorkflows(t, routes)

	if err != nil {
		t.Fatalf("ReadWorkflows: %v", err)
	}
	if len(snapshot.Workflows) != 0 {
		t.Errorf("Workflows = %+v, want none: there is no .github/workflows", snapshot.Workflows)
	}
	requireFiles(t, "OtherYAML", snapshot.OtherYAML, []github.File{
		{Path: ".github/dir.yml/inner.yaml", Content: []byte("# inner\n")},
		{Path: ".github/actions/workflows/n.yml", Content: []byte("# n\n")},
	})
}

func TestReadWorkflowsOtherYAMLIsAnEmptyListWhereverNoYAMLIsFound(t *testing.T) {
	tests := []struct {
		name   string
		routes map[string]handler
	}{
		{"workflows and no other YAML", snapshotRoutes()},
		{"no .github", map[string]handler{
			refPathOf(projectName):       headRoute(),
			treeAt(projectName, headSHA): respondJSON(treeJSON(blobEntry("README.md"))),
		}},
		{"an empty .github", map[string]handler{
			refPathOf(projectName):            headRoute(),
			treeAt(projectName, headSHA):      respondJSON(treeJSON(treeEntry(".github", dotGitHubSHA))),
			treeAt(projectName, dotGitHubSHA): respondJSON(treeJSON()),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot, _, err := readWorkflows(t, tt.routes)

			if err != nil {
				t.Fatalf("ReadWorkflows: %v", err)
			}
			if snapshot.OtherYAML == nil || len(snapshot.OtherYAML) != 0 {
				t.Errorf("OtherYAML = %#v, want an empty list", snapshot.OtherYAML)
			}
		})
	}
}

func TestReadWorkflowsReportsAnUnreadableNestedTreeWhereverItIsRefused(t *testing.T) {
	for _, tree := range []string{actionsSHA, actionASHA, subWorkflowSHA} {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			t.Run(tree+" "+strconv.Itoa(status), func(t *testing.T) {
				routes := nestedRoutes()
				routes[treeAt(projectName, tree)] = respond(status, `{"message":"refused"}`)

				snapshot, fake, err := readWorkflows(t, routes)

				if !errors.Is(err, conformance.ErrContentsUnreadable) || snapshot != nil {
					t.Fatalf("ReadWorkflows = %+v, %v; want ErrContentsUnreadable and no snapshot", snapshot, err)
				}
				if !strings.Contains(err.Error(), testOwner+"/"+projectName) || !strings.Contains(err.Error(), "read access to contents") {
					t.Errorf("err = %q, want it to name the repository and the permission", err)
				}
				if got := fake.Count(treeAt(projectName, tree)); got != 1 {
					t.Errorf("the refused tree was requested %d times, want 1", got)
				}
				requireBackoffs(t, fake)
			})
		}
	}
}

func TestReadWorkflowsDoesNotBlameTheTokenForASpentRateLimitOnANestedTree(t *testing.T) {
	limits := []struct {
		name    string
		status  int
		headers map[string]string
	}{
		{"primary limit", http.StatusForbidden, map[string]string{"X-RateLimit-Remaining": "0"}},
		{"secondary limit", http.StatusTooManyRequests, map[string]string{"Retry-After": "60"}},
	}
	for _, tree := range []string{actionsSHA, actionASHA, subWorkflowSHA} {
		for _, limit := range limits {
			t.Run(tree+" "+limit.name, func(t *testing.T) {
				routes := nestedRoutes()
				routes[treeAt(projectName, tree)] = respondWithHeaders(limit.status, limit.headers, `{"message":"API rate limit exceeded"}`)

				snapshot, _, err := readWorkflows(t, routes)

				if err == nil || snapshot != nil {
					t.Fatalf("ReadWorkflows = %+v, %v; want an error", snapshot, err)
				}
				blamesTheToken := errors.Is(err, conformance.ErrContentsUnreadable)
				if blamesTheToken || !errors.Is(err, github.ErrStatus) || github.StatusOf(err) != limit.status {
					t.Errorf("err = %v, want the %d status error and no claim that the token lacks a permission", err, limit.status)
				}
			})
		}
	}
}

func TestReadWorkflowsNamesThePermissionARefusedNestedBlobNeeds(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			routes := nestedRoutes()
			routes[blobPathOf("sha-x.yml")] = respond(status, `{"message":"Resource not accessible by personal access token"}`)

			snapshot, _, err := readWorkflows(t, routes)

			if !errors.Is(err, github.ErrPermission) || snapshot != nil {
				t.Fatalf("ReadWorkflows = %+v, %v; want ErrPermission and no snapshot", snapshot, err)
			}
			if want := "(Contents: read)"; !strings.Contains(err.Error(), want) {
				t.Errorf("err = %q, want it to name %s", err, want)
			}
		})
	}
}

func TestReadWorkflowsRetriesATransientFailureOnEveryNestedRequest(t *testing.T) {
	for _, path := range slices.Sorted(maps.Keys(nestedRoutes())) {
		t.Run(path, func(t *testing.T) { requireServedAfterTwoGatewayFailures(t, path) })
	}
}

func requireServedAfterTwoGatewayFailures(t *testing.T, path string) {
	t.Helper()
	routes := nestedRoutes()
	routes[path] = failThenServe(2, http.StatusBadGateway, routes[path])

	snapshot, fake, err := readWorkflows(t, routes)

	if err != nil || len(snapshot.OtherYAML) != 3 {
		t.Fatalf("ReadWorkflows = %+v, %v; want the three other YAML files after two retries", snapshot, err)
	}
	if got := fake.Count(path); got != 3 {
		t.Errorf("%s requested %d times, want 3", path, got)
	}
	requireBackoffs(t, fake, 1, 2)
}

func TestReadWorkflowsWithACancelledContextMakesNoRequest(t *testing.T) {
	client, fake := newFakeGitHub(t, snapshotRoutes())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	snapshot, err := client.ReadWorkflows(ctx, projectRepository())

	if err == nil || snapshot != nil || len(fake.Paths()) != 0 {
		t.Errorf("ReadWorkflows = %+v, %v with requests %v; want an error and none", snapshot, err, fake.Paths())
	}
}
