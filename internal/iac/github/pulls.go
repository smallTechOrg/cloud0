package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// PRUser is the author of a pull request or comment.
type PRUser struct {
	Login string `json:"login"`
	Type  string `json:"type"` // User | Bot
}

// PullRequest is the subset of a GitHub pull request cloud0 uses.
type PullRequest struct {
	Number         int
	Title          string
	Body           string
	State          string // open | closed
	HTMLURL        string
	HeadRef        string
	HeadSHA        string
	BaseRef        string
	Merged         bool
	MergedAt       *time.Time
	ClosedAt       *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	MergeCommitSHA string
	Mergeable      *bool
	MergeableState string
	User           PRUser
}

type restRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type restPR struct {
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	Body           *string    `json:"body"`
	State          string     `json:"state"`
	HTMLURL        string     `json:"html_url"`
	Head           restRef    `json:"head"`
	Base           restRef    `json:"base"`
	Merged         bool       `json:"merged"`
	MergedAt       *time.Time `json:"merged_at"`
	ClosedAt       *time.Time `json:"closed_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	Mergeable      *bool      `json:"mergeable"`
	MergeableState string     `json:"mergeable_state"`
	User           PRUser     `json:"user"`
}

func (r restPR) toPR() PullRequest {
	p := PullRequest{
		Number: r.Number, Title: r.Title, State: r.State, HTMLURL: r.HTMLURL,
		HeadRef: r.Head.Ref, HeadSHA: r.Head.SHA, BaseRef: r.Base.Ref,
		Merged: r.Merged || r.MergedAt != nil, MergedAt: r.MergedAt, ClosedAt: r.ClosedAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		Mergeable: r.Mergeable, MergeableState: r.MergeableState, User: r.User,
	}
	if r.Body != nil {
		p.Body = *r.Body
	}
	if r.MergeCommitSHA != nil {
		p.MergeCommitSHA = *r.MergeCommitSHA
	}
	return p
}

// CreatePR opens a pull request from head into base.
func (c *Client) CreatePR(ctx context.Context, title, body, head, base string) (PullRequest, error) {
	var out restPR
	in := map[string]any{"title": title, "body": body, "head": head, "base": base}
	if err := c.do(ctx, http.MethodPost, c.repoPath("/pulls"), in, &out); err != nil {
		return PullRequest{}, err
	}
	return out.toPR(), nil
}

// maxPRPages bounds ListPRs pagination (100 per page).
const maxPRPages = 3

// ListPRs lists pull requests in state ("open" | "closed" | "all") whose head
// branch is in this repository and starts with headPrefix, newest first, at
// most limit (≤ 0 means 100).
func (c *Client) ListPRs(ctx context.Context, state, headPrefix string, limit int) ([]PullRequest, error) {
	if limit <= 0 {
		limit = 100
	}
	switch state {
	case "open", "closed", "all":
	default:
		return nil, fmt.Errorf("github: invalid pull request state %q", state)
	}
	sortBy := "created"
	if state != "open" {
		sortBy = "updated"
	}
	out := []PullRequest{}
	for page := 1; page <= maxPRPages; page++ {
		var batch []restPR
		q := url.Values{"state": {state}, "sort": {sortBy}, "direction": {"desc"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if err := c.do(ctx, http.MethodGet, c.repoPath("/pulls?"+q.Encode()), nil, &batch); err != nil {
			return nil, err
		}
		for _, r := range batch {
			if !strings.HasPrefix(r.Head.Ref, headPrefix) {
				continue
			}
			if r.Head.Repo != nil && !strings.EqualFold(r.Head.Repo.FullName, c.repo) {
				continue
			}
			out = append(out, r.toPR())
			if len(out) >= limit {
				return out, nil
			}
		}
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}

// GetPR fetches one pull request (including mergeable / mergeable_state).
func (c *Client) GetPR(ctx context.Context, number int) (PullRequest, error) {
	var out restPR
	if err := c.do(ctx, http.MethodGet, c.repoPath("/pulls/"+strconv.Itoa(number)), nil, &out); err != nil {
		return PullRequest{}, err
	}
	return out.toPR(), nil
}

// MergePR merges a pull request with method (squash | merge | rebase). headSHA,
// when set, makes GitHub refuse if the head moved since it was checked. It
// returns the merge commit sha.
func (c *Client) MergePR(ctx context.Context, number int, headSHA, method, commitTitle string) (string, error) {
	if method == "" {
		method = "squash"
	}
	in := map[string]string{"merge_method": method}
	if headSHA != "" {
		in["sha"] = headSHA
	}
	if commitTitle != "" {
		in["commit_title"] = commitTitle
	}
	var out struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if err := c.do(ctx, http.MethodPut, c.repoPath("/pulls/"+strconv.Itoa(number)+"/merge"), in, &out); err != nil {
		return "", err
	}
	if !out.Merged {
		return "", errors.New("github: pull request was not merged: " + out.Message)
	}
	return out.SHA, nil
}

// CheckRun is one check run on a commit.
type CheckRun struct {
	Name        string     `json:"name"`
	Status      string     `json:"status"`     // queued | in_progress | completed
	Conclusion  string     `json:"conclusion"` // success | failure | neutral | cancelled | skipped | timed_out | action_required | ""
	HTMLURL     string     `json:"html_url"`
	CompletedAt *time.Time `json:"completed_at"`
}

// CheckRuns lists the check runs of a commit (first 100).
func (c *Client) CheckRuns(ctx context.Context, sha string) ([]CheckRun, error) {
	var out struct {
		CheckRuns []CheckRun `json:"check_runs"` // a null conclusion decodes as ""
	}
	if err := c.do(ctx, http.MethodGet, c.repoPath("/commits/"+url.PathEscape(sha)+"/check-runs?per_page=100"), nil, &out); err != nil {
		return nil, err
	}
	if out.CheckRuns == nil {
		out.CheckRuns = []CheckRun{}
	}
	return out.CheckRuns, nil
}

// CommitStatus is one legacy commit status.
type CommitStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"` // error | failure | pending | success
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
}

// CombinedStatus is the combined legacy status of a commit.
type CombinedStatus struct {
	State    string         `json:"state"`
	Statuses []CommitStatus `json:"statuses"`
}

// CombinedStatus fetches the combined legacy commit status.
func (c *Client) CombinedStatus(ctx context.Context, sha string) (CombinedStatus, error) {
	var out CombinedStatus
	if err := c.do(ctx, http.MethodGet, c.repoPath("/commits/"+url.PathEscape(sha)+"/status?per_page=100"), nil, &out); err != nil {
		return CombinedStatus{}, err
	}
	if out.Statuses == nil {
		out.Statuses = []CommitStatus{}
	}
	return out, nil
}

// Comment is one issue (pull request conversation) comment.
type Comment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	HTMLURL   string    `json:"html_url"`
	User      PRUser    `json:"user"`
	CreatedAt time.Time `json:"created_at"`
}

// maxCommentPages bounds IssueComments pagination (100 per page).
const maxCommentPages = 10

// IssueComments lists a pull request's conversation comments, oldest first.
func (c *Client) IssueComments(ctx context.Context, number int) ([]Comment, error) {
	out := []Comment{}
	for page := 1; page <= maxCommentPages; page++ {
		var batch []Comment
		p := c.repoPath("/issues/" + strconv.Itoa(number) + "/comments?per_page=100&page=" + strconv.Itoa(page))
		if err := c.do(ctx, http.MethodGet, p, nil, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return out, nil
}
