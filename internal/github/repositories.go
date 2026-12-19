package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

const ownerTypeUser = "User"

var (
	ErrOwnerNotFound        = errors.New("no GitHub user or organisation with this login")
	ErrUserNotAuthenticated = errors.New("the owner is a user other than the token's own account, whose private repositories cannot be listed")
)

type Account struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type License struct {
	SPDXID string `json:"spdx_id"`
}

type Repository struct {
	License       *License `json:"license"`
	Owner         Account  `json:"owner"`
	Name          string   `json:"name"`
	DefaultBranch string   `json:"default_branch"`
	Fork          bool     `json:"fork"`
	Archived      bool     `json:"archived"`
}

func (r *Repository) FullName() string {
	return r.Owner.Login + "/" + r.Name
}

// Repositories lists every repository the owner, a user or an organisation, owns.
func (c *Client) Repositories(ctx context.Context, owner string) ([]Repository, error) {
	listPath, err := c.repositoriesPath(ctx, owner)
	if err != nil {
		return nil, err
	}
	listed, err := List[Repository](ctx, c, listPath, "repositories of "+owner)
	if err != nil {
		return nil, err
	}
	owned := make([]Repository, 0, len(listed))
	for i := range listed {
		if strings.EqualFold(listed[i].Owner.Login, owner) {
			owned = append(owned, listed[i])
		}
	}
	return owned, nil
}

// A user's private repositories are listed only by /user/repos, which serves the token's own account.
func (c *Client) repositoriesPath(ctx context.Context, owner string) (string, error) {
	query := url.Values{queryPerPage: {pageSize}, querySort: {"full_name"}}
	ownerAccount, err := Get[Account](ctx, c, "/users/"+url.PathEscape(owner), "looking up "+owner)
	if err != nil {
		if StatusOf(err) == http.StatusNotFound {
			return "", fmt.Errorf("%w: %s", ErrOwnerNotFound, owner)
		}
		return "", err
	}
	if ownerAccount.Type != ownerTypeUser {
		query.Set("type", "all")
		return "/orgs/" + url.PathEscape(owner) + "/repos?" + query.Encode(), nil
	}
	authenticated, err := Get[Account](ctx, c, "/user", "looking up the token's account")
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(authenticated.Login, owner) {
		return "", fmt.Errorf("listing repositories of %s: %w (the token belongs to %s)", owner, ErrUserNotAuthenticated, authenticated.Login)
	}
	query.Set("affiliation", "owner")
	query.Set("visibility", "all")
	return "/user/repos?" + query.Encode(), nil
}
