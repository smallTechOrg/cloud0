package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

func TestSpendCheckRuns_InsertLatestAndPrune(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	if _, err := LatestSpendCheckRun(ctx, s.DB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty table: err = %v, want ErrNotFound", err)
	}
	if _, err := InsertSpendCheckRun(ctx, s.DB, SpendCheckRun{}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("zero ran_at: err = %v", err)
	}
	if _, err := InsertSpendCheckRun(ctx, s.DB, SpendCheckRun{RanAt: testNow, Findings: json.RawMessage(`{}`)}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("object findings: err = %v", err)
	}
	for i := 0; i < MaxSpendCheckRuns+3; i++ {
		f := json.RawMessage(`[]`)
		if i == MaxSpendCheckRuns+2 {
			f = json.RawMessage(`[{"period":"day","project":"proj-a"},{"period":"week","project":"proj-b"}]`)
		}
		if _, err := InsertSpendCheckRun(ctx, s.DB, SpendCheckRun{RanAt: testNow.Add(time.Duration(i) * time.Hour), SettledUntil: testNow,
			ThresholdPct: 20, MinAmount: 100, Currency: "USD", Checked: 7, Findings: f, Caller: "scheduler@example.iam.gserviceaccount.com"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LatestSpendCheckRun(ctx, s.DB)
	if err != nil {
		t.Fatal(err)
	}
	if got.FindingCount != 2 || got.Checked != 7 || got.ThresholdPct != 20 || got.Currency != "USD" || !got.RanAt.Equal(testNow.Add(time.Duration(MaxSpendCheckRuns+2)*time.Hour)) {
		t.Fatalf("latest = %+v", got)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM spend_check_runs`).Scan(&n); err != nil || n != MaxSpendCheckRuns {
		t.Fatalf("kept %d rows (err %v), want %d", n, err, MaxSpendCheckRuns)
	}
}

func TestLatestSuccessfulRun_SkipsFailedAndRunning(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	if _, err := LatestSuccessfulRun(ctx, s.DB); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no runs: err = %v", err)
	}
	w := isoweek.MustParse("2026-W44")
	mk := func(start time.Time, st RunStatus) int64 {
		r, err := CreateRun(ctx, s.DB, NewRun{Trigger: TriggerRefreshWeek, From: w, To: w, StartedAt: start})
		if err != nil {
			t.Fatal(err)
		}
		if st != RunRunning {
			if err := FinishRun(ctx, s.DB, r.ID, st, start.Add(time.Minute), nil); err != nil {
				t.Fatal(err)
			}
		}
		return r.ID
	}
	okID := mk(testNow, RunOK)
	mk(testNow.Add(time.Hour), RunFailed)
	mk(testNow.Add(2*time.Hour), RunRunning)
	got, err := LatestSuccessfulRun(ctx, s.DB)
	if err != nil || got.ID != okID {
		t.Fatalf("got %+v, %v; want run %d", got, err, okID)
	}
	partialID := mk(testNow.Add(3*time.Hour), RunPartial)
	if got, err := LatestSuccessfulRun(ctx, s.DB); err != nil || got.ID != partialID {
		t.Fatalf("got %+v, %v; want partial run %d", got, err, partialID)
	}
}
