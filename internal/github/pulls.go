package github

import (
	"context"
	"iter"
	"net/url"
	"strconv"
	"time"
)

const (
	MergeableStateBlocked = "blocked"

	queryState = "state"
)

type PullRequest struct {
	UpdatedAt      time.Time  `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	User           Account    `json:"user"`
	Head           PullRef    `json:"head"`
	Base           PullRef    `json:"base"`
	HTMLURL        string     `json:"html_url"`
	MergeableState string     `json:"mergeable_state"`
	Number         int        `json:"number"`
	Draft          bool       `json:"draft"`
}

type PullRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

func (c *Client) OpenPulls(ctx context.Context, owner, repo string) ([]PullRequest, error) {
	query := url.Values{queryState: {"open"}, queryPerPage: {pageSize}}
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

// ClosedPulls yields the closed pull requests into base page by page, most recently updated first.
func (c *Client) ClosedPulls(ctx context.Context, owner, repo, base string) iter.Seq2[[]PullRequest, error] {
	query := url.Values{queryState: {"closed"}, "base": {base}, querySort: {"updated"}, "direction": {"desc"}, queryPerPage: {pageSize}}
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
