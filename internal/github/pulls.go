package github

import (
	"context"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	MergeableStateBlocked = "blocked"

	queryState  = "state"
	queryBase   = "base"
	stateOpen   = "open"
	stateClosed = "closed"

	enableAutoMergeMutation = `mutation($input: EnablePullRequestAutoMergeInput!) {
  enablePullRequestAutoMerge(input: $input) { clientMutationId }
}`
)

// AutoMerge is nil on a pull request that merges only by hand.
type PullRequest struct {
	UpdatedAt      time.Time  `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	AutoMerge      *AutoMerge `json:"auto_merge"`
	User           Account    `json:"user"`
	Head           PullRef    `json:"head"`
	Base           PullRef    `json:"base"`
	HTMLURL        string     `json:"html_url"`
	MergeableState string     `json:"mergeable_state"`
	NodeID         string     `json:"node_id"`
	Number         int        `json:"number"`
	Draft          bool       `json:"draft"`
}

type PullRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

// MergeMethod is as the REST API reports it: merge, squash or rebase.
type AutoMerge struct {
	MergeMethod string `json:"merge_method"`
}

type NewPull struct {
	Title string `json:"title"`
	Head  string `json:"head"`
	Base  string `json:"base"`
	Body  string `json:"body"`
}

type pullStateUpdate struct {
	State string `json:"state"`
}

type enableAutoMergeInput struct {
	PullRequestID string `json:"pullRequestId"`
	MergeMethod   string `json:"mergeMethod"`
}

type enableAutoMergeData struct {
	EnablePullRequestAutoMerge struct {
		ClientMutationID *string `json:"clientMutationId"`
	} `json:"enablePullRequestAutoMerge"`
}

func (c *Client) OpenPulls(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	query := url.Values{queryState: {stateOpen}, queryPerPage: {pageSize}}
	pulls, err := List[PullRequest](ctx, c, RepositoryPath(owner, repo)+"/pulls?"+query.Encode(),
		"the open pull requests of "+owner+"/"+repo)
	if err != nil {
		return nil, RequirePermission(err, PermissionPullRequests)
	}
	return pulls, nil
}

// Pull reads one pull request, which unlike a listed one carries its mergeable_state.
func (c *Client) Pull(ctx context.Context, owner, repo string, number int) (PullRequest, error) {
	path := RepositoryPath(owner, repo) + "/pulls/" + strconv.Itoa(number)
	pull, err := Get[PullRequest](ctx, c, path, "reading pull request #"+strconv.Itoa(number)+" of "+owner+"/"+repo)
	if err != nil {
		return PullRequest{}, RequirePermission(err, PermissionPullRequests)
	}
	return pull, nil
}

// OpenPullsFrom lists the open pull requests from the owner's branch head into base.
func (c *Client) OpenPullsFrom(ctx context.Context, owner, repo, head, base string) ([]PullRequest, error) {
	query := url.Values{queryState: {stateOpen}, "head": {owner + ":" + head}, queryBase: {base}, queryPerPage: {pageSize}}
	pulls, err := List[PullRequest](ctx, c, RepositoryPath(owner, repo)+"/pulls?"+query.Encode(),
		"the open pull requests from "+head+" into "+base+" of "+owner+"/"+repo)
	if err != nil {
		return nil, RequirePermission(err, PermissionPullRequests)
	}
	return pulls, nil
}

func (c *Client) CreatePull(ctx context.Context, owner, repo string, pull *NewPull) (PullRequest, error) {
	created, err := Send[NewPull, PullRequest](ctx, c, http.MethodPost, RepositoryPath(owner, repo)+"/pulls",
		"opening a pull request from "+pull.Head+" into "+pull.Base+" of "+owner+"/"+repo, pull)
	if err != nil {
		return PullRequest{}, RequireWritePermission(err, PermissionPullRequests)
	}
	return created, nil
}

func (c *Client) ClosePull(ctx context.Context, owner, repo string, number int) error {
	_, err := Send[pullStateUpdate, PullRequest](ctx, c, http.MethodPatch, RepositoryPath(owner, repo)+"/pulls/"+strconv.Itoa(number),
		"closing pull request #"+strconv.Itoa(number)+" of "+owner+"/"+repo, &pullStateUpdate{State: stateClosed})
	return RequireWritePermission(err, PermissionPullRequests)
}

// EnableAutoMerge turns on auto-merge of the pull request with the merge method, a GraphQL
// PullRequestMergeMethod such as MERGE.
func (c *Client) EnableAutoMerge(ctx context.Context, owner, repo string, pull *PullRequest, mergeMethod string) error {
	operation := "enabling auto-merge of pull request #" + strconv.Itoa(pull.Number) + " of " + owner + "/" + repo
	variables := inputVariables[enableAutoMergeInput]{Input: enableAutoMergeInput{PullRequestID: pull.NodeID, MergeMethod: mergeMethod}}
	_, err := GraphQL[inputVariables[enableAutoMergeInput], enableAutoMergeData](ctx, c, enableAutoMergeMutation,
		&variables, operation)
	return RequireWritePermission(err, PermissionPullRequests)
}

// ClosedPulls yields the closed pull requests into base page by page, most recently updated first.
func (c *Client) ClosedPulls(ctx context.Context, owner, repo, base string) iter.Seq2[[]PullRequest, error] {
	query := url.Values{queryState: {stateClosed}, queryBase: {base}, querySort: {"updated"}, "direction": {"desc"}, queryPerPage: {pageSize}}
	pages := Pages[[]PullRequest](ctx, c, RepositoryPath(owner, repo)+"/pulls?"+query.Encode(),
		"the closed pull requests into "+base+" of "+owner+"/"+repo)
	return func(yield func([]PullRequest, error) bool) {
		for page, err := range pages {
			if !yield(page, RequirePermission(err, PermissionPullRequests)) || err != nil {
				return
			}
		}
	}
}
