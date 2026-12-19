// Package workflowsync keeps .github/workflows/baseline.yml of a repository equal to its rendering of
// fleet/baseline.yml.tmpl, through a pull request from the branch fleet-baseline-sync that merges itself.
// Commits are made with GraphQL createCommitOnBranch, so GitHub signs them.
package workflowsync

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/abrosimov/gh-repo-settings/internal/cipolicy"
	"github.com/abrosimov/gh-repo-settings/internal/conformance"
	"github.com/abrosimov/gh-repo-settings/internal/github"
)

const (
	SyncBranch = "fleet-baseline-sync"

	// The commit is built here and the sync branch then moved onto it in one ref update: GitHub closes a
	// pull request whose head branch, even for a moment, has no commit its base lacks.
	scratchBranch = SyncBranch + "-next"

	PullTitle = "Sync the fleet baseline workflow"
	pullBody  = "`" + conformance.BaselinePath + "` is managed by gh-repo-settings from `fleet/baseline.yml.tmpl`, " +
		"rendered for this repository's stage, profile and runner. Change the template there, not the file here: " +
		"workflow-sync replaces any change made to it."
	commitBody = "Rendered by workflow-sync from fleet/baseline.yml.tmpl in gh-repo-settings."

	mergeMethodGraphQL = "MERGE"
	mergeMethodREST    = "merge"

	shortSHALength = 7
)

type Outcome string

const (
	OutcomeInSync   Outcome = "in sync"
	OutcomeProposed Outcome = "pull request"
	OutcomeSkipped  Outcome = "skipped"
	OutcomeFailed   Outcome = "failed"
	OutcomeOff      Outcome = "off"
)

var errOwnerMoved = errors.New("GitHub answers for another owner: the repository was transferred or renamed")

// Report is what one repository's sync did. Err is set only when Outcome is OutcomeFailed.
type Report struct {
	Err        error
	Repository string
	Outcome    Outcome
	Detail     string
}

type Syncer struct {
	api   *github.Client
	owner string
}

type target struct {
	entry *cipolicy.Entry
	repo  *github.Repository
	head  string
}

func (r *Report) String() string {
	switch {
	case r.Err != nil:
		return r.Repository + ": " + string(r.Outcome) + ": " + r.Err.Error()
	case r.Detail != "":
		return r.Repository + ": " + string(r.Outcome) + ": " + r.Detail
	default:
		return r.Repository + ": " + string(r.Outcome)
	}
}

func NewSyncer(api *github.Client, owner string) *Syncer {
	return &Syncer{api: api, owner: owner}
}

// Sync brings one repository past the off stage, whose entry carries its rendering, in line with it; a
// repository already in line keeps no open pull request from the sync branch.
func (s *Syncer) Sync(ctx context.Context, entry *cipolicy.Entry) Report {
	report := Report{Repository: s.owner + "/" + entry.Name}
	t, skipped, err := s.resolve(ctx, entry)
	switch {
	case err != nil:
		report.Outcome, report.Err = OutcomeFailed, err
		return report
	case skipped != "":
		report.Outcome, report.Detail = OutcomeSkipped, skipped
		return report
	default:
	}
	current, found, err := s.api.FileContent(ctx, s.owner, entry.Name, conformance.BaselinePath, t.head)
	if err != nil {
		report.Outcome, report.Err = OutcomeFailed, err
		return report
	}
	if found && bytes.Equal(current, entry.Baseline.Content) {
		closed, closeErr := s.closeStale(ctx, t)
		if closeErr != nil {
			report.Outcome, report.Err = OutcomeFailed, closeErr
			return report
		}
		report.Outcome, report.Detail = OutcomeInSync, strings.Join(closed, "; ")
		return report
	}
	actions, err := s.propose(ctx, t)
	if err != nil {
		report.Outcome, report.Err = OutcomeFailed, err
		return report
	}
	report.Outcome, report.Detail = OutcomeProposed, strings.Join(actions, "; ")
	return report
}

// Withdraw closes the open pull requests from the sync branch of a repository at the off stage, which would
// otherwise merge the baseline into a repository the policy leaves alone, and deletes the branch. It makes
// no write to a repository that does not exist, is archived or has no such pull request.
func (s *Syncer) Withdraw(ctx context.Context, entry *cipolicy.Entry) Report {
	report := Report{Repository: s.owner + "/" + entry.Name, Outcome: OutcomeOff}
	repo, err := s.api.Repository(ctx, s.owner, entry.Name)
	switch {
	case github.StatusOf(err) == http.StatusNotFound:
		return report
	case err != nil:
		report.Outcome, report.Err = OutcomeFailed, err
		return report
	case !strings.EqualFold(repo.Owner.Login, s.owner):
		report.Outcome, report.Err = OutcomeFailed, fmt.Errorf("%w (%s)", errOwnerMoved, repo.FullName())
		return report
	case repo.Archived:
		return report
	default:
	}
	closed, err := s.closeStale(ctx, &target{entry: entry, repo: &repo})
	if err != nil {
		report.Outcome, report.Err = OutcomeFailed, err
		return report
	}
	report.Detail = strings.Join(closed, "; ")
	return report
}

// resolve reads the repository and the head of its default branch, or says why it is skipped.
func (s *Syncer) resolve(ctx context.Context, entry *cipolicy.Entry) (*target, string, error) {
	repo, err := s.api.Repository(ctx, s.owner, entry.Name)
	if err != nil {
		return nil, "", err
	}
	switch {
	case !strings.EqualFold(repo.Owner.Login, s.owner):
		return nil, "", fmt.Errorf("%w (%s)", errOwnerMoved, repo.FullName())
	case repo.Archived:
		return nil, "archived", nil
	case repo.Fork:
		return nil, "a fork", nil
	default:
	}
	head, err := s.api.BranchHead(ctx, s.owner, entry.Name, repo.DefaultBranch)
	if github.StatusOf(err) == http.StatusConflict {
		return nil, "empty", nil
	}
	if err != nil {
		return nil, "", err
	}
	return &target{entry: entry, repo: &repo, head: head}, "", nil
}

// closeStale closes the open pull requests from the sync branch, which would otherwise merge a rendering
// the default branch no longer needs, and then deletes the branch.
func (s *Syncer) closeStale(ctx context.Context, t *target) ([]string, error) {
	pulls, err := s.api.OpenPullsFrom(ctx, s.owner, t.entry.Name, SyncBranch, t.repo.DefaultBranch)
	if err != nil || len(pulls) == 0 {
		return nil, err
	}
	actions := make([]string, 0, len(pulls)+1)
	for i := range pulls {
		if err := s.api.ClosePull(ctx, s.owner, t.entry.Name, pulls[i].Number); err != nil {
			return nil, err
		}
		actions = append(actions, "closed stale pull request #"+strconv.Itoa(pulls[i].Number)+" "+pulls[i].HTMLURL)
	}
	if err := s.api.DeleteBranch(ctx, s.owner, t.entry.Name, SyncBranch); err != nil {
		return nil, err
	}
	return append(actions, "deleted "+SyncBranch), nil
}

func (s *Syncer) propose(ctx context.Context, t *target) ([]string, error) {
	var actions []string
	commit, err := s.prepareBranch(ctx, t)
	if err != nil {
		return nil, fmt.Errorf("bringing %s to %s plus the rendering: %w", SyncBranch, t.repo.DefaultBranch, err)
	}
	if commit == "" {
		actions = append(actions, SyncBranch+" already carries the rendering")
	} else {
		actions = append(actions, "committed "+commit[:min(len(commit), shortSHALength)]+" on "+SyncBranch)
	}
	pull, opened, err := s.ensurePull(ctx, t)
	if err != nil {
		return nil, err
	}
	number := "#" + strconv.Itoa(pull.Number)
	if opened {
		actions = append(actions, "opened pull request "+number+" "+pull.HTMLURL)
	} else {
		actions = append(actions, "pull request "+number+" already open "+pull.HTMLURL)
	}
	if pull.AutoMerge != nil && pull.AutoMerge.MergeMethod == mergeMethodREST {
		return append(actions, "auto-merge already on"), nil
	}
	if err := s.api.EnableAutoMerge(ctx, s.owner, t.entry.Name, &pull, mergeMethodGraphQL); err != nil {
		return nil, err
	}
	return append(actions, "enabled auto-merge"), nil
}

// prepareBranch returns the commit it made, or "" when the sync branch already is the default branch's
// head plus one commit that leaves the rendering in place.
func (s *Syncer) prepareBranch(ctx context.Context, t *target) (string, error) {
	syncHead, exists, err := s.branchHead(ctx, t.entry.Name, SyncBranch)
	if err != nil {
		return "", err
	}
	if exists {
		carries, carriesErr := s.carriesRendering(ctx, t, syncHead)
		if carriesErr != nil || carries {
			return "", carriesErr
		}
	}
	if err = s.pointBranch(ctx, t.entry.Name, scratchBranch, t.head); err != nil {
		return "", err
	}
	commit, err := s.api.CreateCommitOnBranch(ctx, &github.BranchChange{
		Owner:        s.owner,
		Repo:         t.entry.Name,
		Branch:       scratchBranch,
		ExpectedHead: t.head,
		Headline:     PullTitle,
		Body:         commitBody,
		Files:        []github.File{{Path: conformance.BaselinePath, Content: t.entry.Baseline.Content}},
	})
	if err != nil {
		return "", err
	}
	if exists {
		err = s.api.MoveBranch(ctx, s.owner, t.entry.Name, SyncBranch, commit)
	} else {
		err = s.api.CreateBranch(ctx, s.owner, t.entry.Name, SyncBranch, commit)
	}
	if err != nil {
		return "", err
	}
	return commit, s.api.DeleteBranch(ctx, s.owner, t.entry.Name, scratchBranch)
}

func (s *Syncer) carriesRendering(ctx context.Context, t *target, syncHead string) (bool, error) {
	parents, err := s.api.CommitParents(ctx, s.owner, t.entry.Name, syncHead)
	if err != nil || len(parents) != 1 || parents[0] != t.head {
		return false, err
	}
	content, found, err := s.api.FileContent(ctx, s.owner, t.entry.Name, conformance.BaselinePath, syncHead)
	if err != nil {
		return false, err
	}
	return found && bytes.Equal(content, t.entry.Baseline.Content), nil
}

func (s *Syncer) pointBranch(ctx context.Context, repo, branch, sha string) error {
	head, exists, err := s.branchHead(ctx, repo, branch)
	switch {
	case err != nil:
		return err
	case !exists:
		return s.api.CreateBranch(ctx, s.owner, repo, branch, sha)
	case head != sha:
		return s.api.MoveBranch(ctx, s.owner, repo, branch, sha)
	default:
		return nil
	}
}

// branchHead reports false for a branch that does not exist; the repository was read before, so a 404
// here is the branch, not the token.
func (s *Syncer) branchHead(ctx context.Context, repo, branch string) (head string, exists bool, err error) {
	head, err = s.api.BranchHead(ctx, s.owner, repo, branch)
	if github.StatusOf(err) == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return head, true, nil
}

func (s *Syncer) ensurePull(ctx context.Context, t *target) (github.PullRequest, bool, error) {
	pulls, err := s.api.OpenPullsFrom(ctx, s.owner, t.entry.Name, SyncBranch, t.repo.DefaultBranch)
	if err != nil {
		return github.PullRequest{}, false, err
	}
	if len(pulls) > 0 {
		return pulls[0], false, nil
	}
	pull, err := s.api.CreatePull(ctx, s.owner, t.entry.Name, &github.NewPull{
		Title: PullTitle, Head: SyncBranch, Base: t.repo.DefaultBranch, Body: pullBody,
	})
	if err != nil {
		return github.PullRequest{}, false, err
	}
	return pull, true, nil
}
