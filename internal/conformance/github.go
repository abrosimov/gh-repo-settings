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
// as paths from the root, the workflows directly under .github/workflows, and every other .yml and .yaml
// file under .github at any depth, composite actions among them, with their content.
type WorkflowSnapshot struct {
	HeadSHA   string
	Files     []string
	Workflows []github.File
	OtherYAML []github.File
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
	if github.StatusOf(err) == http.StatusConflict {
		return nil, errRepositoryEmpty
	}
	if statusErr, ok := errors.AsType[*github.StatusError](err); ok && statusErr.PermissionDenied() {
		return nil, fmt.Errorf("%s/%s: %w", repo.Owner, repo.Name, ErrContentsUnreadable)
	}
	if err != nil {
		return nil, err
	}
	return &tree, nil
}

// ReadWorkflows reads, at the head of the default branch, the entries of the root and of .github, every
// workflow directly under .github/workflows and then every other YAML file under .github.
func (c *GitHubClient) ReadWorkflows(ctx context.Context, repo *Repository) (*WorkflowSnapshot, error) {
	head, err := c.api.BranchHead(ctx, repo.Owner, repo.Name, repo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	snapshot := &WorkflowSnapshot{HeadSHA: head, Files: []string{}, Workflows: []github.File{}, OtherYAML: []github.File{}}
	root, err := c.tree(ctx, repo, head)
	if err != nil {
		return nil, err
	}
	snapshot.Files = appendPaths(snapshot.Files, "", root)
	sha, found := subtreeSHA(root, dotGitHubDir)
	if !found {
		return snapshot, nil
	}
	dotGitHub, err := c.tree(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	snapshot.Files = appendPaths(snapshot.Files, dotGitHubDir+"/", dotGitHub)
	var workflows *gitTree
	if sha, found := subtreeSHA(dotGitHub, workflowsDir); found {
		if workflows, err = c.tree(ctx, repo, sha); err != nil {
			return nil, err
		}
		if snapshot.Workflows, err = c.yamlBlobs(ctx, repo, workflowfacts.WorkflowsDir, workflows, snapshot.Workflows); err != nil {
			return nil, err
		}
	}
	if snapshot.OtherYAML, err = c.otherYAML(ctx, repo, dotGitHubDir, dotGitHub, workflows, snapshot.OtherYAML); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// otherYAML appends the YAML files under dir, whose tree is given, at any depth, except those directly
// under .github/workflows; that directory's tree, already read, is passed as workflows.
func (c *GitHubClient) otherYAML(ctx context.Context, repo *Repository, dir string, tree, workflows *gitTree,
	files []github.File,
) ([]github.File, error) {
	var err error
	if dir != workflowfacts.WorkflowsDir {
		if files, err = c.yamlBlobs(ctx, repo, dir, tree, files); err != nil {
			return nil, err
		}
	}
	for _, entry := range tree.Tree {
		if entry.Type != treeEntryTree {
			continue
		}
		subdir := dir + "/" + entry.Path
		subtree := workflows
		if subdir != workflowfacts.WorkflowsDir {
			if subtree, err = c.tree(ctx, repo, entry.SHA); err != nil {
				return nil, err
			}
		}
		if files, err = c.otherYAML(ctx, repo, subdir, subtree, workflows, files); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (c *GitHubClient) yamlBlobs(ctx context.Context, repo *Repository, dir string, tree *gitTree, files []github.File) (
	[]github.File, error,
) {
	for _, entry := range tree.Tree {
		if entry.Type != treeEntryBlob || !isYAMLFile(entry.Path) {
			continue
		}
		content, err := c.blob(ctx, repo, entry.SHA)
		if err != nil {
			return nil, err
		}
		files = append(files, github.File{Path: dir + "/" + entry.Path, Content: content})
	}
	return files, nil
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

// isYAMLFile mirrors workflowfacts: a .yml or .yaml file, the ones GitHub runs and the policy reads.
func isYAMLFile(name string) bool {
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
