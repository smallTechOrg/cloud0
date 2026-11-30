package iac

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/iac/github"
)

var trNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func trNew(gh *fakeGH, automerge bool) *Tracker {
	return NewTracker(gh, TrackerConfig{Base: "main", Automerge: automerge, Now: func() time.Time { return trNow }})
}

func openPR(t *testing.T, gh *fakeGH, head string) *github.PullRequest {
	t.Helper()
	pr, err := gh.CreatePR(context.Background(), "cloud0: create alert policy", "", head, "main")
	if err != nil {
		t.Fatal(err)
	}
	return gh.prs[pr.Number]
}

func bot(body string) github.Comment {
	return github.Comment{Body: body, User: github.PRUser{Login: "github-actions[bot]", Type: "Bot"}, HTMLURL: "https://github.com/acme/infra/pull/1#issuecomment-1"}
}

func yes() *bool { b := true; return &b }

func byNumber(t *testing.T, list []alerting.ChangeView, n int) alerting.ChangeView {
	t.Helper()
	for _, v := range list {
		if v.Number == n {
			return v
		}
	}
	t.Fatalf("PR #%d not in %+v", n, list)
	return alerting.ChangeView{}
}

func TestTrackerStatusesAndAutoMerge(t *testing.T) {
	gh := newFakeGH()
	tr := trNew(gh, true)
	ctx := context.Background()

	waiting := openPR(t, gh, "cloud0/a-1")    // no checks yet
	planning := openPR(t, gh, "cloud0/b-1")   // check running
	failed := openPR(t, gh, "cloud0/c-1")     // check failed
	unsafe := openPR(t, gh, "cloud0/d-1")     // plan touches a hand-written resource
	safe := openPR(t, gh, "cloud0/e-1")       // mergeable, safe → merged
	notCloud0 := openPR(t, gh, "feature/x-1") // ignored entirely
	gh.checks[planning.HeadSHA] = []github.CheckRun{{Name: "terraform", Status: "in_progress", HTMLURL: "https://ci/run/2"}}
	gh.checks[failed.HeadSHA] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "failure", HTMLURL: "https://ci/run/3"}}
	gh.comments[failed.Number] = []github.Comment{bot(planComment("plan failed"))}
	for _, pr := range []*github.PullRequest{unsafe, safe} {
		gh.checks[pr.HeadSHA] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "success"}}
		pr.Mergeable = yes()
	}
	gh.comments[unsafe.Number] = []github.Comment{bot(planComment("Plan: 0 to add, 1 to change, 0 to destroy.", "  # google_monitoring_alert_policy.run_5xx will be updated in-place"))}
	gh.comments[safe.Number] = []github.Comment{
		{Body: "Plan: 9 to add — a human's comment is ignored", User: github.PRUser{Login: "someone", Type: "User"}},
		bot(planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_vm_cpu_high will be created")),
	}

	res, err := tr.Changes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Configured || res.Repo != "acme/infra" || !res.Automerge || res.CheckedAt == nil || res.Error != "" {
		t.Fatalf("result = %+v", res)
	}
	if v := byNumber(t, res.Open, waiting.Number); v.Status != alerting.ChangeProposed {
		t.Errorf("waiting = %+v", v)
	}
	if v := byNumber(t, res.Open, planning.Number); v.Status != alerting.ChangePlanning || v.ChecksURL != "https://ci/run/2" {
		t.Errorf("planning = %+v", v)
	}
	if v := byNumber(t, res.Open, failed.Number); v.Status != alerting.ChangePlanFailed || v.ChecksURL != "https://ci/run/3" || !strings.Contains(v.Reason, "terraform (failure)") {
		t.Errorf("failed = %+v", v)
	}
	if v := byNumber(t, res.Open, unsafe.Number); v.Status != alerting.ChangeMergeBlocked || !strings.Contains(v.Reason, "hand-written") || len(v.Resources) != 1 {
		t.Errorf("unsafe = %+v", v)
	}
	if v := byNumber(t, res.Recent, safe.Number); v.Status != alerting.ChangeMerged || v.PlanSummary != "Plan: 1 to add, 0 to change, 0 to destroy." {
		t.Errorf("safe = %+v", v)
	}
	if len(gh.merged) != 1 || gh.merged[0] != safe.Number || len(gh.deleted) != 1 || gh.deleted[0] != "cloud0/e-1" {
		t.Fatalf("merged=%v deleted=%v", gh.merged, gh.deleted)
	}
	for _, v := range append(res.Open, res.Recent...) {
		if v.Number == notCloud0.Number {
			t.Fatal("non-cloud0 PR tracked")
		}
	}

	// The apply on main: running → merged, success → applied (and remembered).
	mergeSHA := gh.prs[safe.Number].MergeCommitSHA
	gh.checks[mergeSHA] = []github.CheckRun{{Name: "terraform", Status: "in_progress"}}
	_ = tr.Sync(ctx)
	res, _ = tr.Changes(ctx)
	if v := byNumber(t, res.Recent, safe.Number); v.Status != alerting.ChangeMerged || !strings.Contains(v.Reason, "applying") {
		t.Errorf("applying = %+v", v)
	}
	gh.checks[mergeSHA] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "success"}}
	_ = tr.Sync(ctx)
	res, _ = tr.Changes(ctx)
	if v := byNumber(t, res.Recent, safe.Number); v.Status != alerting.ChangeApplied {
		t.Errorf("applied = %+v", v)
	}
	if len(gh.merged) != 1 {
		t.Fatal("merged twice")
	}
}

func TestTrackerApplyFailedAndClosed(t *testing.T) {
	gh := newFakeGH()
	tr := trNew(gh, true)
	a := openPR(t, gh, "cloud0/a-1")
	a.State, a.Merged, a.MergeCommitSHA = "closed", true, "m1"
	gh.checks["m1"] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "failure", HTMLURL: "https://ci/apply"}}
	b := openPR(t, gh, "cloud0/b-1")
	b.State = "closed"
	res, _ := tr.Changes(context.Background())
	if v := byNumber(t, res.Recent, a.Number); v.Status != alerting.ChangeApplyFailed || v.ChecksURL != "https://ci/apply" {
		t.Errorf("apply failed = %+v", v)
	}
	if v := byNumber(t, res.Recent, b.Number); v.Status != alerting.ChangeClosed {
		t.Errorf("closed = %+v", v)
	}
}

func TestTrackerNoAutomergeConflictsAndRefusal(t *testing.T) {
	gh := newFakeGH()
	ctx := context.Background()
	pr := openPR(t, gh, "cloud0/a-1")
	gh.checks[pr.HeadSHA] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "success"}}
	gh.comments[pr.Number] = []github.Comment{bot(planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_a will be created"))}

	res, _ := trNew(gh, false).Changes(ctx)
	if v := byNumber(t, res.Open, pr.Number); v.Status != alerting.ChangeMergeBlocked || !strings.Contains(v.Reason, "CLOUD0_IAC_AUTOMERGE") {
		t.Errorf("automerge off = %+v", v)
	}
	tr := trNew(gh, true)
	res, _ = tr.Changes(ctx) // mergeable unknown
	if v := byNumber(t, res.Open, pr.Number); v.Status != alerting.ChangePlanning || !strings.Contains(v.Reason, "computing") {
		t.Errorf("mergeable unknown = %+v", v)
	}
	no := false
	pr.Mergeable = &no
	_ = tr.Sync(ctx)
	res, _ = tr.Changes(ctx)
	if v := byNumber(t, res.Open, pr.Number); v.Status != alerting.ChangeMergeBlocked || !strings.Contains(v.Reason, "conflicts") {
		t.Errorf("conflict = %+v", v)
	}
	pr.Mergeable = yes()
	gh.mergeErr = errors.New("405 Required review is missing")
	_ = tr.Sync(ctx)
	res, _ = tr.Changes(ctx)
	if v := byNumber(t, res.Open, pr.Number); v.Status != alerting.ChangeMergeBlocked || !strings.Contains(v.Reason, "review") {
		t.Errorf("refused = %+v", v)
	}
	if len(gh.merged) != 0 {
		t.Fatal("must not merge")
	}
}

func TestTrackerSyncErrorKeepsLastLists(t *testing.T) {
	gh := newFakeGH()
	tr := trNew(gh, true)
	openPR(t, gh, "cloud0/a-1")
	if err := tr.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	gh.listErr = errors.New("rate limited")
	if err := tr.Sync(context.Background()); err == nil {
		t.Fatal("want error")
	}
	res, _ := tr.Changes(context.Background())
	if len(res.Open) != 1 || !strings.Contains(res.Error, "rate limited") {
		t.Fatalf("res = %+v", res)
	}
	tr.Kick()
	tr.Kick() // never blocks
}

func TestNotConfigured(t *testing.T) {
	r := NotConfigured([]string{"CLOUD0_IAC_REPO"}, true)
	if r.Configured || len(r.Missing) != 1 || r.Open == nil || r.Recent == nil {
		t.Fatalf("%+v", r)
	}
}

// GitHub merges asynchronously: right after a merge the PR can still be
// listed as open. The tracker must not merge it a second time.
func TestTrackerDoesNotMergeTwiceWhileGitHubIsMerging(t *testing.T) {
	gh := newFakeGH()
	tr := trNew(gh, true)
	ctx := context.Background()
	pr := openPR(t, gh, "cloud0/e-1")
	gh.checks[pr.HeadSHA] = []github.CheckRun{{Name: "terraform", Status: "completed", Conclusion: "success"}}
	pr.Mergeable = yes()
	gh.comments[pr.Number] = []github.Comment{bot(planComment("Plan: 1 to add, 0 to change, 0 to destroy.", "  # google_monitoring_alert_policy.cloud0_x will be created"))}

	if err := tr.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// Simulate GitHub still listing the PR as open after the merge call.
	gh.mu.Lock()
	pr.State, pr.Merged = "open", false
	gh.mu.Unlock()
	if err := tr.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(gh.merged) != 1 {
		t.Fatalf("merged %d times, want exactly once", len(gh.merged))
	}
	res, _ := tr.Changes(ctx)
	for _, v := range res.Open {
		if v.Number == pr.Number && v.Status != alerting.ChangeMerged {
			t.Fatalf("status while GitHub is merging = %q, want merged", v.Status)
		}
	}
}
