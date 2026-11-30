package iac

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/iac/github"
)

// TrackerConfig configures a Tracker.
type TrackerConfig struct {
	Base      string        // base branch (CLOUD0_IAC_BRANCH)
	Automerge bool          // CLOUD0_IAC_AUTOMERGE
	Interval  time.Duration // background sync period; default 60 s
	// MaxAge: Changes() syncs first when the snapshot is older; default 30 s.
	MaxAge time.Duration
	Logger *slog.Logger
	Now    func() time.Time
}

// Tracker follows cloud0's pull requests on the infra repo, auto-merges the
// ones whose plan is safe, and keeps a snapshot for GET /alerts/changes.
type Tracker struct {
	gh  GitHub
	cfg TrackerConfig

	syncMu sync.Mutex // one sync at a time (never merge twice)
	mu     sync.Mutex
	snap   alerting.ChangesResult
	have   bool
	final  map[int]alerting.ChangeView // merged PRs whose apply finished, or closed ones
	kick   chan struct{}
	// merging: PRs this process asked GitHub to merge. GitHub merges
	// asynchronously, so the next sync can still list one as open; it must
	// not be merged again (GitHub answers 405 "Merge already in progress").
	merging map[int]time.Time
}

// NewTracker returns a tracker; call Run in a goroutine.
func NewTracker(gh GitHub, cfg TrackerConfig) *Tracker {
	if cfg.Interval <= 0 {
		cfg.Interval = time.Minute
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = 30 * time.Second
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Tracker{gh: gh, cfg: cfg, final: map[int]alerting.ChangeView{}, kick: make(chan struct{}, 1)}
}

var _ alerting.ChangesProvider = (*Tracker)(nil)

// Kick asks the background loop for a sync now.
func (t *Tracker) Kick() {
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// Run syncs every Interval and on Kick until ctx ends.
func (t *Tracker) Run(ctx context.Context) {
	tick := time.NewTicker(t.cfg.Interval)
	defer tick.Stop()
	t.syncLogged(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-t.kick:
			// The infra CI needs a moment to start; the ticker catches the rest.
		}
		t.syncLogged(ctx)
	}
}

func (t *Tracker) syncLogged(ctx context.Context) {
	sctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := t.Sync(sctx); err != nil && ctx.Err() == nil {
		t.cfg.Logger.Warn("iac.sync", slog.String("error", err.Error()))
	}
}

// Changes returns the latest snapshot, syncing first when it is stale (the
// background loop may be CPU-throttled between requests on Cloud Run).
func (t *Tracker) Changes(ctx context.Context) (alerting.ChangesResult, error) {
	t.mu.Lock()
	fresh := t.have && t.snap.CheckedAt != nil && t.cfg.Now().Sub(*t.snap.CheckedAt) < t.cfg.MaxAge
	t.mu.Unlock()
	if !fresh {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := t.Sync(sctx)
		cancel()
		if err != nil {
			t.cfg.Logger.Warn("iac.sync", slog.String("error", err.Error()))
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := t.snap
	out.Open = append([]alerting.ChangeView{}, t.snap.Open...)
	out.Recent = append([]alerting.ChangeView{}, t.snap.Recent...)
	return out, nil
}

// Sync reads every open and recently closed cloud0 pull request, merges the
// safe ones and stores the snapshot. A failed sync keeps the previous lists
// and records the error.
func (t *Tracker) Sync(ctx context.Context) error {
	t.syncMu.Lock()
	defer t.syncMu.Unlock()
	now := t.cfg.Now().UTC()
	res := alerting.ChangesResult{Configured: true, Repo: t.gh.Repo(), RepoURL: t.gh.RepoURL(), Automerge: t.cfg.Automerge,
		Missing: []string{}, Open: []alerting.ChangeView{}, Recent: []alerting.ChangeView{}, CheckedAt: &now}
	fail := func(err error) error {
		t.mu.Lock()
		defer t.mu.Unlock()
		prev := t.snap
		if t.have {
			res.Open, res.Recent = prev.Open, prev.Recent
		}
		res.Error = err.Error()
		t.snap, t.have = res, true
		return err
	}
	open, err := t.gh.ListPRs(ctx, "open", BranchPrefix, 50)
	if err != nil {
		return fail(fmt.Errorf("list open pull requests: %w", err))
	}
	for _, pr := range open {
		v := t.evaluate(ctx, pr)
		if v.Status == alerting.ChangeMerged {
			res.Recent = append(res.Recent, v)
			continue
		}
		res.Open = append(res.Open, v)
	}
	closed, err := t.gh.ListPRs(ctx, "closed", BranchPrefix, 20)
	if err != nil {
		return fail(fmt.Errorf("list closed pull requests: %w", err))
	}
	for _, pr := range closed {
		if containsPR(res.Recent, pr.Number) {
			continue
		}
		res.Recent = append(res.Recent, t.closedView(ctx, pr))
	}
	sort.SliceStable(res.Recent, func(i, j int) bool { return res.Recent[i].UpdatedAt.After(res.Recent[j].UpdatedAt) })
	t.mu.Lock()
	t.snap, t.have = res, true
	t.mu.Unlock()
	return nil
}

func containsPR(list []alerting.ChangeView, n int) bool {
	for _, v := range list {
		if v.Number == n {
			return true
		}
	}
	return false
}

func baseView(pr github.PullRequest) alerting.ChangeView {
	return alerting.ChangeView{Number: pr.Number, Title: pr.Title, URL: pr.HTMLURL, Branch: pr.HeadRef,
		Resources: []string{}, CreatedAt: pr.CreatedAt, UpdatedAt: pr.UpdatedAt, MergedAt: pr.MergedAt}
}

// checks summarises the check runs and commit statuses of sha.
type checkState struct {
	none, running, failed bool
	failName, url         string
}

func (t *Tracker) checks(ctx context.Context, sha string) (checkState, error) {
	var s checkState
	runs, err := t.gh.CheckRuns(ctx, sha)
	if err != nil {
		return s, err
	}
	st, err := t.gh.CombinedStatus(ctx, sha)
	if err != nil {
		return s, err
	}
	s.none = len(runs) == 0 && len(st.Statuses) == 0
	for _, r := range runs {
		if r.Status != "completed" {
			s.running = true
			if s.url == "" {
				s.url = r.HTMLURL
			}
			continue
		}
		switch r.Conclusion {
		case "success", "neutral", "skipped":
		default:
			if !s.failed {
				s.failed, s.failName, s.url = true, r.Name+" ("+r.Conclusion+")", r.HTMLURL
			}
		}
	}
	for _, c := range st.Statuses {
		switch c.State {
		case "pending":
			s.running = true
		case "failure", "error":
			if !s.failed {
				s.failed, s.failName, s.url = true, c.Context+" ("+c.State+")", c.TargetURL
			}
		}
	}
	return s, nil
}

// evaluate decides the status of an open pull request and merges it when the
// checks passed and the plan is safe.
func (t *Tracker) evaluate(ctx context.Context, pr github.PullRequest) alerting.ChangeView {
	v := baseView(pr)
	cs, err := t.checks(ctx, pr.HeadSHA)
	if err != nil {
		v.Status, v.Reason = alerting.ChangePlanning, "could not read the checks: "+err.Error()
		return v
	}
	switch {
	case cs.failed:
		v.Status, v.Reason, v.ChecksURL = alerting.ChangePlanFailed, "check "+cs.failName+" failed", cs.url
		t.attachPlan(ctx, pr, &v)
		return v
	case cs.none:
		v.Status, v.Reason = alerting.ChangeProposed, "waiting for the infra CI to start"
		return v
	case cs.running:
		v.Status, v.Reason, v.ChecksURL = alerting.ChangePlanning, "the infra CI is planning", cs.url
		return v
	}
	plan, ok := t.attachPlan(ctx, pr, &v)
	if !ok {
		v.Status, v.Reason = alerting.ChangePlanning, "checks passed; waiting for the plan comment"
		return v
	}
	if safe, why := plan.SafeToMerge(); !safe {
		v.Status, v.Reason = alerting.ChangeMergeBlocked, why
		return v
	}
	if !t.cfg.Automerge {
		v.Status, v.Reason = alerting.ChangeMergeBlocked, "auto-merge is off (CLOUD0_IAC_AUTOMERGE=false): review and merge it on GitHub"
		return v
	}
	full, err := t.gh.GetPR(ctx, pr.Number)
	if err != nil {
		v.Status, v.Reason = alerting.ChangePlanning, "could not read the pull request: "+err.Error()
		return v
	}
	if full.Mergeable == nil {
		v.Status, v.Reason = alerting.ChangePlanning, "GitHub is still computing whether it can be merged"
		return v
	}
	if !*full.Mergeable {
		v.Status, v.Reason = alerting.ChangeMergeBlocked, "it conflicts with "+t.cfg.Base+" (another change touched the same file): close it and apply again"
		return v
	}
	t.mu.Lock()
	asked, pending := t.merging[pr.Number]
	t.mu.Unlock()
	if pending && t.cfg.Now().Sub(asked) < 10*time.Minute {
		now := t.cfg.Now().UTC()
		v.Status, v.Reason, v.MergedAt, v.UpdatedAt = alerting.ChangeMerged, "", &asked, now
		return v
	}
	if _, err := t.gh.MergePR(ctx, pr.Number, pr.HeadSHA, "squash", pr.Title+" (#"+fmt.Sprint(pr.Number)+")"); err != nil {
		if strings.Contains(err.Error(), "Merge already in progress") {
			now := t.cfg.Now().UTC()
			v.Status, v.Reason, v.UpdatedAt = alerting.ChangeMerged, "", now
			return v
		}
		v.Status, v.Reason = alerting.ChangeMergeBlocked, "GitHub refused the merge: "+err.Error()
		return v
	}
	t.mu.Lock()
	if t.merging == nil {
		t.merging = map[int]time.Time{}
	}
	t.merging[pr.Number] = t.cfg.Now().UTC()
	t.mu.Unlock()
	if err := t.gh.DeleteBranch(ctx, pr.HeadRef); err != nil {
		t.cfg.Logger.Warn("iac.delete_branch", slog.Int("pr", pr.Number), slog.String("error", err.Error()))
	}
	t.cfg.Logger.Info("iac.merged", slog.Int("pr", pr.Number), slog.String("plan", plan.Summary))
	now := t.cfg.Now().UTC()
	v.Status, v.Reason, v.MergedAt, v.UpdatedAt = alerting.ChangeMerged, "", &now, now
	return v
}

// attachPlan finds the latest bot comment with a plan and records it on v.
func (t *Tracker) attachPlan(ctx context.Context, pr github.PullRequest, v *alerting.ChangeView) (Plan, bool) {
	comments, err := t.gh.IssueComments(ctx, pr.Number)
	if err != nil {
		return Plan{}, false
	}
	for i := len(comments) - 1; i >= 0; i-- {
		c := comments[i]
		if !strings.EqualFold(c.User.Type, "Bot") {
			continue
		}
		p := ParsePlan(c.Body)
		if !p.Found && !strings.Contains(c.Body, "Terraform plan") {
			continue
		}
		v.PlanSummary, v.PlanURL, v.Resources = p.Summary, c.HTMLURL, p.Addresses()
		if v.PlanSummary == "" {
			v.PlanSummary = "plan failed (no summary)"
		}
		return p, true
	}
	return Plan{}, false
}

// closedView: merged → applied / apply_failed / merged (apply running), from
// the checks on the merge commit; closed unmerged → closed.
func (t *Tracker) closedView(ctx context.Context, pr github.PullRequest) alerting.ChangeView {
	t.mu.Lock()
	if v, ok := t.final[pr.Number]; ok {
		t.mu.Unlock()
		return v
	}
	t.mu.Unlock()
	v := baseView(pr)
	if !pr.Merged {
		v.Status = alerting.ChangeClosed
		t.remember(v)
		return v
	}
	v.Status = alerting.ChangeMerged
	if pr.MergeCommitSHA == "" {
		v.Reason = "waiting for the merge commit"
		return v
	}
	cs, err := t.checks(ctx, pr.MergeCommitSHA)
	switch {
	case err != nil:
		v.Reason = "could not read the apply checks: " + err.Error()
	case cs.failed:
		v.Status, v.Reason, v.ChecksURL = alerting.ChangeApplyFailed, "apply check "+cs.failName+" failed on "+t.cfg.Base, cs.url
		t.remember(v)
	case cs.none:
		v.Reason = "waiting for the apply on " + t.cfg.Base + " to start"
	case cs.running:
		v.Reason, v.ChecksURL = "applying on "+t.cfg.Base, cs.url
	default:
		v.Status = alerting.ChangeApplied
		t.remember(v)
	}
	return v
}

func (t *Tracker) remember(v alerting.ChangeView) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.final[v.Number] = v
}

// NotConfigured is the GET /alerts/changes answer without a GitHub App.
func NotConfigured(missing []string, automerge bool) alerting.ChangesResult {
	return alerting.ChangesResult{Configured: false, Automerge: automerge, Missing: append([]string{}, missing...),
		Open: []alerting.ChangeView{}, Recent: []alerting.ChangeView{}}
}
