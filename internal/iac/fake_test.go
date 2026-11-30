package iac

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/smallTechOrg/cloud0/internal/iac/github"
)

// fakeGH is an in-memory GitHub implementing the GitHub interface.
type fakeGH struct {
	mu       sync.Mutex
	files    map[string][]byte // on the base branch
	commits  []fakeCommit
	prs      map[int]*github.PullRequest
	nextPR   int
	checks   map[string][]github.CheckRun
	statuses map[string]github.CombinedStatus
	comments map[int][]github.Comment
	merged   []int
	deleted  []string
	mergeErr error
	prErr    error
	listErr  error
}

type fakeCommit struct {
	base, branch, message string
	changes               []github.FileChange
}

func newFakeGH() *fakeGH {
	return &fakeGH{files: map[string][]byte{}, prs: map[int]*github.PullRequest{}, nextPR: 1,
		checks: map[string][]github.CheckRun{}, statuses: map[string]github.CombinedStatus{}, comments: map[int][]github.Comment{}}
}

func (f *fakeGH) Repo() string    { return "acme/infra" }
func (f *fakeGH) RepoURL() string { return "https://github.com/acme/infra" }
func (f *fakeGH) GetFile(_ context.Context, path, _ string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[path]
	return b, ok, nil
}
func (f *fakeGH) ListDir(_ context.Context, dir, _ string) ([]github.DirEntry, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []github.DirEntry
	for p := range f.files {
		if strings.HasPrefix(p, dir+"/") && !strings.Contains(strings.TrimPrefix(p, dir+"/"), "/") {
			out = append(out, github.DirEntry{Name: strings.TrimPrefix(p, dir+"/"), Path: p, Type: "file"})
		}
	}
	return out, len(out) > 0, nil
}
func (f *fakeGH) CommitToNewBranch(_ context.Context, base, branch, message string, changes []github.FileChange) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits = append(f.commits, fakeCommit{base, branch, message, changes})
	return fmt.Sprintf("sha%d", len(f.commits)), nil
}
func (f *fakeGH) CreatePR(_ context.Context, title, body, head, base string) (github.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.prErr != nil {
		return github.PullRequest{}, f.prErr
	}
	n := f.nextPR
	f.nextPR++
	pr := &github.PullRequest{Number: n, Title: title, Body: body, State: "open", HeadRef: head, BaseRef: base,
		HeadSHA: fmt.Sprintf("head%d", n), HTMLURL: fmt.Sprintf("https://github.com/acme/infra/pull/%d", n)}
	f.prs[n] = pr
	return *pr, nil
}
func (f *fakeGH) ListPRs(_ context.Context, state, prefix string, _ int) ([]github.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []github.PullRequest
	for n := f.nextPR - 1; n >= 1; n-- {
		pr, ok := f.prs[n]
		if ok && pr.State == state && strings.HasPrefix(pr.HeadRef, prefix) {
			out = append(out, *pr)
		}
	}
	return out, nil
}
func (f *fakeGH) GetPR(_ context.Context, n int) (github.PullRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, ok := f.prs[n]
	if !ok {
		return github.PullRequest{}, github.ErrNotFound
	}
	return *pr, nil
}
func (f *fakeGH) CheckRuns(_ context.Context, sha string) ([]github.CheckRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checks[sha], nil
}
func (f *fakeGH) CombinedStatus(_ context.Context, sha string) (github.CombinedStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.statuses[sha], nil
}
func (f *fakeGH) IssueComments(_ context.Context, n int) ([]github.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.comments[n], nil
}
func (f *fakeGH) MergePR(_ context.Context, n int, headSHA, method, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	pr := f.prs[n]
	if pr.HeadSHA != headSHA || method != "squash" {
		return "", fmt.Errorf("bad merge request %s %s", headSHA, method)
	}
	pr.State, pr.Merged, pr.MergeCommitSHA = "closed", true, fmt.Sprintf("merge%d", n)
	f.merged = append(f.merged, n)
	return pr.MergeCommitSHA, nil
}
func (f *fakeGH) DeleteBranch(_ context.Context, branch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, branch)
	return nil
}
