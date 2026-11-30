package iac

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/iac/github"
)

// BranchPrefix starts the head branch of every cloud0 pull request; the
// tracker only ever looks at (and merges) pull requests from such branches.
const BranchPrefix = "cloud0/"

// GitHub is the subset of *github.Client the repo and the tracker use.
type GitHub interface {
	Repo() string
	RepoURL() string
	GetFile(ctx context.Context, path, ref string) ([]byte, bool, error)
	ListDir(ctx context.Context, path, ref string) ([]github.DirEntry, bool, error)
	CommitToNewBranch(ctx context.Context, base, branch, message string, changes []github.FileChange) (string, error)
	CreatePR(ctx context.Context, title, body, head, base string) (github.PullRequest, error)
	ListPRs(ctx context.Context, state, headPrefix string, limit int) ([]github.PullRequest, error)
	GetPR(ctx context.Context, number int) (github.PullRequest, error)
	CheckRuns(ctx context.Context, sha string) ([]github.CheckRun, error)
	CombinedStatus(ctx context.Context, sha string) (github.CombinedStatus, error)
	IssueComments(ctx context.Context, number int) ([]github.Comment, error)
	MergePR(ctx context.Context, number int, headSHA, method, commitTitle string) (string, error)
	DeleteBranch(ctx context.Context, branch string) error
}

// Repo implements alerting.IaCRepo on a GitHub repository.
type Repo struct {
	gh      GitHub
	base    string
	dirTmpl string
	now     func() time.Time
}

// NewRepo returns the infra repo; base is the branch the infra CI applies
// from, dirTemplate the project root path with "{project}".
func NewRepo(gh GitHub, base, dirTemplate string, now func() time.Time) *Repo {
	if now == nil {
		now = time.Now
	}
	return &Repo{gh: gh, base: base, dirTmpl: strings.Trim(dirTemplate, "/"), now: now}
}

var _ alerting.IaCRepo = (*Repo)(nil)

// RepoName is "owner/repo".
func (r *Repo) RepoName() string { return r.gh.Repo() }

// ProjectDir replaces {project} in the directory template.
func (r *Repo) ProjectDir(project string) string {
	return strings.ReplaceAll(r.dirTmpl, "{project}", project)
}

// ReadFile reads path on the base branch.
func (r *Repo) ReadFile(ctx context.Context, path string) ([]byte, bool, error) {
	b, found, err := r.gh.GetFile(ctx, path, r.base)
	return b, found, r.mapErr(err)
}

// ListDir lists the file names in dir on the base branch.
func (r *Repo) ListDir(ctx context.Context, dir string) ([]string, error) {
	entries, _, err := r.gh.ListDir(ctx, dir, r.base)
	if err != nil {
		return nil, r.mapErr(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type == "file" || e.Type == "" {
			out = append(out, e.Name)
		}
	}
	return out, nil
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

// BranchName is "cloud0/<slug>-<UTC timestamp>".
func BranchName(slug string, now time.Time) string {
	s := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(slug), "-"), "-")
	if len(s) > 60 {
		s = strings.TrimRight(s[:60], "-")
	}
	if s == "" {
		s = "change"
	}
	return BranchPrefix + s + "-" + now.UTC().Format("20060102-150405")
}

// Propose commits every file of p in ONE commit on a new branch from the base
// branch's head and opens the pull request.
func (r *Repo) Propose(ctx context.Context, p alerting.ChangeProposal) (alerting.ProposedChange, error) {
	if len(p.Files) == 0 {
		return alerting.ProposedChange{}, fmt.Errorf("%w: nothing to change in the infra repo", alerting.ErrInvalidParams)
	}
	changes := make([]github.FileChange, 0, len(p.Files))
	for _, f := range p.Files {
		changes = append(changes, github.FileChange{Path: f.Path, Content: []byte(f.Content), Delete: f.Action == alerting.ActionDelete})
	}
	branch := BranchName(p.Slug, r.now())
	msg := p.Title + "\n\nProposed by cloud0. See the pull request for the preview diff."
	if _, err := r.gh.CommitToNewBranch(ctx, r.base, branch, msg, changes); err != nil {
		return alerting.ProposedChange{}, r.mapErr(err)
	}
	pr, err := r.gh.CreatePR(ctx, p.Title, p.Body, branch, r.base)
	if err != nil {
		_ = r.gh.DeleteBranch(context.WithoutCancel(ctx), branch)
		return alerting.ProposedChange{}, r.mapErr(err)
	}
	return alerting.ProposedChange{Number: pr.Number, URL: pr.HTMLURL, Branch: branch}, nil
}

// mapErr turns GitHub failures into the alerting sentinels the HTTP layer maps.
func (r *Repo) mapErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var ae *github.APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return fmt.Errorf("%w: the GitHub App cannot access %s (%v): install it on the repository with Contents and Pull requests write, Checks and Commit statuses read", alerting.ErrPermissionDenied, r.gh.Repo(), err)
		case http.StatusUnprocessableEntity:
			return fmt.Errorf("%w: GitHub rejected the change on %s: %v", alerting.ErrInvalidParams, r.gh.Repo(), err)
		}
	}
	return fmt.Errorf("%w: GitHub (%s): %v", alerting.ErrUpstream, r.gh.Repo(), err)
}
