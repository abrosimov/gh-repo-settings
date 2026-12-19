package conformance

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/abrosimov/gh-repo-settings/internal/github"
	"github.com/abrosimov/gh-repo-settings/internal/workflowfacts"
)

const (
	treeEntryBlob = "blob"
	treeEntryTree = "tree"

	dotGitHubDir       = ".github"
	workflowsDir       = "workflows"
	blobEncodingBase64 = "base64"
)

var (
	ErrContentsUnreadable = errors.New("default branch tree is unreadable: the token may lack read access to contents")

	errRepositoryEmpty = errors.New("repository is empty")
	errBlobEncoding    = errors.New("GitHub returned a blob in an unknown encoding")
)

// WorkflowSnapshot is what the workflow rules read of one commit: the entries of the root and of .github
// as paths from the root, and the workflows under .github/workflows with their content.
type WorkflowSnapshot struct {
	HeadSHA   string
	Files     []string
	Workflows []github.File
}

type gitBlob struct {
	Content  string `json:"content"`
	Encoding string `json:"encoding"`
}

type GitHubClient struct {
	api *github.Client
}

type gitTree struct {
	Tree []treeEntry `json:"tree"`
}

type treeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

func NewGitHubClient(httpClient *http.Client, baseURL, token string, backoff github.Backoff) *GitHubClient {
	return &GitHubClient{api: github.NewClient(httpClient, baseURL, token, backoff)}
}

func (c *GitHubClient) Repositories(ctx context.Context, owner string) ([]Repository, error) {
	listed, err := c.api.Repositories(ctx, owner)
	if err != nil {
		return nil, err
	}
	repositories := make([]Repository, 0, len(listed))
	for i := range listed {
		repo, err := c.toRepository(ctx, owner, &listed[i])
		if err != nil {
			return nil, err
		}
		repositories = append(repositories, repo)
	}
	return repositories, nil
}

func (c *GitHubClient) toRepository(ctx context.Context, owner string, listed *github.Repository) (Repository, error) {
	repo := Repository{
		Owner:         owner,
		Name:          listed.Name,
		DefaultBranch: listed.DefaultBranch,
		Fork:          listed.Fork,
		Archived:      listed.Archived,
	}
	if listed.License != nil {
		repo.Licence = listed.License.SPDXID
	}
	if repo.Skipped() {
		return repo, nil
	}
	root, err := c.tree(ctx, &repo, listed.DefaultBranch)
	if errors.Is(err, errRepositoryEmpty) {
		repo.Empty = true
		return repo, nil
	}
	if err != nil {
		return Repository{}, err
	}
	repo.Root = toEntries(root)
	if repo.DotGitHub, err = c.subtree(ctx, &repo, root, dotGitHubDir); err != nil {
		return Repository{}, err
	}
	if repo.Docs, err = c.subtree(ctx, &repo, root, "docs"); err != nil {
		return Repository{}, err
	}
	if repo.RequiredChecks, err = c.requiredChecks(ctx, &repo); err != nil {
		return Repository{}, err
	}
	if repo.ReportedChecks, err = c.reportedChecks(ctx, &repo); err != nil {
		return Repository{}, err
	}
	return repo, nil
}

// The gate counts even where the ruleset does not list it yet, as before the apply that adds it.
func (c *GitHubClient) requiredChecks(ctx context.Context, repo *Repository) ([]string, error) {
	listed, err := c.api.RequiredChecks(ctx, repo.Owner, repo.Name, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	checks := append([]string{GateCheck}, listed...)
	slices.Sort(checks)
	return slices.Compact(checks), nil
}

// reportedChecks names the checks a GitHub Actions job reports on the head of the default branch and,
// when that head lacks a required one, on the head of the last merged pull request.
func (c *GitHubClient) reportedChecks(ctx context.Context, repo *Repository) ([]string, error) {
	head, err := c.api.BranchHead(ctx, repo.Owner, repo.Name, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	reported, err := c.jobNames(ctx, repo, head)
	if err != nil {
		return nil, err
	}
	if len(missingChecks(repo.RequiredChecks, reported)) == 0 {
		return reported, nil
	}
	merged, found, err := c.lastMergedPull(ctx, repo)
	if err != nil || !found {
		return reported, err
	}
	fromPull, err := c.jobNames(ctx, repo, merged.Head.SHA)
	if err != nil {
		return nil, err
	}
	reported = append(reported, fromPull...)
	slices.Sort(reported)
	return slices.Compact(reported), nil
}

func (c *GitHubClient) jobNames(ctx context.Context, repo *Repository, sha string) ([]string, error) {
	jobs, err := c.api.CommitJobs(ctx, repo.Owner, repo.Name, sha)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(jobs))
	for i := range jobs {
		names = append(names, jobs[i].Name)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// GitHub cannot sort by merge time, but a pull request is never merged after it was last updated: once
// the pages, sorted by update, reach one updated before the latest merge found, no later merge follows.
func (c *GitHubClient) lastMergedPull(ctx context.Context, repo *Repository) (github.PullRequest, bool, error) {
	var latest github.PullRequest
	found := false
	for page, err := range c.api.ClosedPulls(ctx, repo.Owner, repo.Name, repo.DefaultBranch) {
		if err != nil {
			return github.PullRequest{}, false, err
		}
		for i := range page {
			pull := &page[i]
			if found && pull.UpdatedAt.Before(*latest.MergedAt) {
				return latest, true, nil
			}
			if pull.MergedAt != nil && (!found || pull.MergedAt.After(*latest.MergedAt)) {
				latest, found = *pull, true
			}
		}
	}
	return latest, found, nil
}

func (c *GitHubClient) subtree(ctx context.Context, repo *Repository, root *gitTree, name string) ([]Entry, error) {
	for _, entry := range root.Tree {
		if entry.Path == name && entry.Type == treeEntryTree {
			tree, err := c.tree(ctx, repo, entry.SHA)
			if err != nil {
				return nil, err
			}
			return toEntries(tree), nil
		}
	}
	return nil, nil
}

func (c *GitHubClient) tree(ctx context.Context, repo *Repository, ref string) (*gitTree, error) {
	operation := "reading the tree " + ref + " of " + repo.Owner + "/" + repo.Name
	path := github.RepositoryPath(repo.Owner, repo.Name) + "/git/trees/" + github.EscapeRef(ref)
	tree, err := github.Get[gitTree](ctx, c.api, path, operation)
	switch github.StatusOf(err) {
	case http.StatusConflict:
		return nil, errRepositoryEmpty
	case http.StatusForbidden, http.StatusNotFound:
		return nil, fmt.Errorf("%s/%s: %w", repo.Owner, repo.Name, ErrContentsUnreadable)
	default:
	}
	if err != nil {
		return nil, err
	}
	return &tree, nil
}

// ReadWorkflows reads, at the head of the default branch, the entries of the root and of .github and
// every workflow directly under .github/workflows.
func (c *GitHubClient) ReadWorkflows(ctx context.Context, repo *Repository) (*WorkflowSnapshot, error) {
	head, err := c.api.BranchHead(ctx, repo.Owner, repo.Name, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	snapshot := &WorkflowSnapshot{HeadSHA: head, Files: []string{}, Workflows: []github.File{}}
	tree, err := c.tree(ctx, repo, head)
	if err != nil {
		return nil, err
	}
	snapshot.Files = appendPaths(snapshot.Files, "", tree)
	for _, dir := range []string{dotGitHubDir, workflowsDir} {
		sha, found := subtreeSHA(tree, dir)
		if !found {
			return snapshot, nil
		}
		if tree, err = c.tree(ctx, repo, sha); err != nil {
			return nil, err
		}
		if dir == dotGitHubDir {
			snapshot.Files = appendPaths(snapshot.Files, dotGitHubDir+"/", tree)
		}
	}
	for _, entry := range tree.Tree {
		if entry.Type != treeEntryBlob || !isWorkflowFile(entry.Path) {
			continue
		}
		content, err := c.blob(ctx, repo, entry.SHA)
		if err != nil {
			return nil, err
		}
		snapshot.Workflows = append(snapshot.Workflows,
			github.File{Path: workflowfacts.WorkflowsDir + "/" + entry.Path, Content: content})
	}
	return snapshot, nil
}

func (c *GitHubClient) blob(ctx context.Context, repo *Repository, sha string) ([]byte, error) {
	operation := "reading the blob " + sha + " of " + repo.Owner + "/" + repo.Name
	path := github.RepositoryPath(repo.Owner, repo.Name) + "/git/blobs/" + url.PathEscape(sha)
	blob, err := github.Get[gitBlob](ctx, c.api, path, operation)
	if err != nil {
		return nil, github.RequirePermission(err, github.PermissionContents)
	}
	if blob.Encoding != blobEncodingBase64 {
		return nil, fmt.Errorf("%s: %w %q", operation, errBlobEncoding, blob.Encoding)
	}
	content, err := base64.StdEncoding.DecodeString(blob.Content)
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", operation, err)
	}
	return content, nil
}

func subtreeSHA(tree *gitTree, name string) (string, bool) {
	for _, entry := range tree.Tree {
		if entry.Path == name && entry.Type == treeEntryTree {
			return entry.SHA, true
		}
	}
	return "", false
}

func appendPaths(paths []string, prefix string, tree *gitTree) []string {
	for _, entry := range tree.Tree {
		paths = append(paths, prefix+entry.Path)
	}
	return paths
}

// isWorkflowFile mirrors workflowfacts.WorkflowFiles: a .yml or .yaml file, the ones GitHub runs.
func isWorkflowFile(name string) bool {
	return strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")
}

func toEntries(tree *gitTree) []Entry {
	entries := make([]Entry, 0, len(tree.Tree))
	for _, e := range tree.Tree {
		switch e.Type {
		case treeEntryBlob:
			entries = append(entries, Entry{Name: e.Path})
		case treeEntryTree:
			entries = append(entries, Entry{Name: e.Path, IsDir: true})
		default:
		}
	}
	return entries
}
