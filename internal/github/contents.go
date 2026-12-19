package github

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

const (
	PermissionWorkflows = "Workflows"

	contentTypeFile = "file"
	encodingBase64  = "base64"
	branchRefPrefix = "refs/heads/"
)

const createCommitMutation = `mutation($input: CreateCommitOnBranchInput!) {
  createCommitOnBranch(input: $input) { commit { oid } }
}`

var ErrNotAFile = errors.New("the path is not a regular file of at most 1 MB")

// BranchChange is one commit that adds or replaces Files on Branch, whose head must be ExpectedHead.
type BranchChange struct {
	Owner        string
	Repo         string
	Branch       string
	ExpectedHead string
	Headline     string
	Body         string
	Files        []File
}

type File struct {
	Path    string
	Content []byte
}

type inputVariables[T any] struct {
	Input T `json:"input"`
}

type createCommitInput struct {
	Branch          committableBranch `json:"branch"`
	Message         commitMessage     `json:"message"`
	ExpectedHeadOid string            `json:"expectedHeadOid"`
	FileChanges     fileChanges       `json:"fileChanges"`
}

type committableBranch struct {
	RepositoryNameWithOwner string `json:"repositoryNameWithOwner"`
	BranchName              string `json:"branchName"`
}

type commitMessage struct {
	Headline string `json:"headline"`
	Body     string `json:"body,omitempty"`
}

type fileChanges struct {
	Additions []fileAddition `json:"additions"`
}

type fileAddition struct {
	Path     string `json:"path"`
	Contents string `json:"contents"`
}

type createCommitData struct {
	CreateCommitOnBranch struct {
		Commit struct {
			Oid string `json:"oid"`
		} `json:"commit"`
	} `json:"createCommitOnBranch"`
}

type commitParents struct {
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

type fileContent struct {
	Type     string `json:"type"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
}

type refCreation struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

type refUpdate struct {
	SHA   string `json:"sha"`
	Force bool   `json:"force"`
}

// Repository reads one repository by name, for a token that cannot list the owner's repositories.
func (c *Client) Repository(ctx context.Context, owner, name string) (Repository, error) {
	repo, err := Get[Repository](ctx, c, RepositoryPath(owner, name), "reading "+owner+"/"+name)
	if err != nil {
		return Repository{}, RequirePermission(err, PermissionMetadata)
	}
	return repo, nil
}

// FileContent reads the file at path on ref, and reports false when the ref has no such path. GitHub
// answers 404 for a path it hides from the token too, so a caller reads the repository first.
func (c *Client) FileContent(ctx context.Context, owner, repo, path, ref string) (content []byte, found bool, err error) {
	operation := "reading " + path + " at " + ref + " in " + owner + "/" + repo
	apiPath := RepositoryPath(owner, repo) + "/contents/" + EscapeRef(path) + "?ref=" + url.QueryEscape(ref)
	file, err := Get[fileContent](ctx, c, apiPath, operation)
	if StatusOf(err) == http.StatusNotFound {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, RequirePermission(err, PermissionContents)
	}
	if file.Type != contentTypeFile || file.Encoding != encodingBase64 {
		return nil, false, fmt.Errorf("%s: %w (type %q, encoding %q)", operation, ErrNotAFile, file.Type, file.Encoding)
	}
	content, err = base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return nil, false, fmt.Errorf("decoding %s: %w", operation, err)
	}
	return content, true, nil
}

func (c *Client) CommitParents(ctx context.Context, owner, repo, sha string) ([]string, error) {
	path := RepositoryPath(owner, repo) + "/git/commits/" + url.PathEscape(sha)
	commit, err := Get[commitParents](ctx, c, path, "reading the commit "+sha+" of "+owner+"/"+repo)
	if err != nil {
		return nil, RequirePermission(err, PermissionContents)
	}
	parents := make([]string, 0, len(commit.Parents))
	for _, parent := range commit.Parents {
		parents = append(parents, parent.SHA)
	}
	return parents, nil
}

// CreateCommitOnBranch commits the file additions on top of the branch, which must point at
// change.ExpectedHead, and returns the new commit's SHA. GitHub signs a commit made this way.
func (c *Client) CreateCommitOnBranch(ctx context.Context, change *BranchChange) (string, error) {
	input := createCommitInput{
		Branch:          committableBranch{RepositoryNameWithOwner: change.Owner + "/" + change.Repo, BranchName: change.Branch},
		Message:         commitMessage{Headline: change.Headline, Body: change.Body},
		ExpectedHeadOid: change.ExpectedHead,
		FileChanges:     fileChanges{Additions: make([]fileAddition, 0, len(change.Files))},
	}
	for _, file := range change.Files {
		input.FileChanges.Additions = append(input.FileChanges.Additions,
			fileAddition{Path: file.Path, Contents: base64.StdEncoding.EncodeToString(file.Content)})
	}
	operation := "committing on the branch " + change.Branch + " of " + change.Owner + "/" + change.Repo
	data, err := GraphQL[inputVariables[createCommitInput], createCommitData](ctx, c, createCommitMutation,
		&inputVariables[createCommitInput]{Input: input}, operation)
	if err != nil {
		return "", RequireWritePermission(err, PermissionContents)
	}
	if data.CreateCommitOnBranch.Commit.Oid == "" {
		return "", fmt.Errorf("%s: %w: the response carries no commit", operation, ErrGraphQL)
	}
	return data.CreateCommitOnBranch.Commit.Oid, nil
}

func (c *Client) CreateBranch(ctx context.Context, owner, repo, branch, sha string) error {
	_, err := Send[refCreation, gitReference](ctx, c, http.MethodPost, RepositoryPath(owner, repo)+"/git/refs",
		"creating the branch "+branch+" of "+owner+"/"+repo, &refCreation{Ref: branchRefPrefix + branch, SHA: sha})
	return RequireWritePermission(err, PermissionContents)
}

// MoveBranch points the branch at sha whether or not sha descends from its head.
func (c *Client) MoveBranch(ctx context.Context, owner, repo, branch, sha string) error {
	path := RepositoryPath(owner, repo) + "/git/refs/heads/" + EscapeRef(branch)
	_, err := Send[refUpdate, gitReference](ctx, c, http.MethodPatch, path,
		"moving the branch "+branch+" of "+owner+"/"+repo+" to "+sha, &refUpdate{SHA: sha, Force: true})
	return RequireWritePermission(err, PermissionContents)
}

func (c *Client) DeleteBranch(ctx context.Context, owner, repo, branch string) error {
	path := RepositoryPath(owner, repo) + "/git/refs/heads/" + EscapeRef(branch)
	return RequireWritePermission(Delete(ctx, c, path, "deleting the branch "+branch+" of "+owner+"/"+repo), PermissionContents)
}
