package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MaxSpendCheckRuns is how many spend-check runs are kept; older ones are
// deleted when a new run is stored.
const MaxSpendCheckRuns = 60

// SpendCheckRun is one stored POST /api/jobs/spend-check result. Findings is
// the JSON array of spendcheck.Finding (kept as JSON so this package does not
// depend on the check's types).
type SpendCheckRun struct {
	ID           int64           `json:"id"`
	RanAt        time.Time       `json:"ran_at"`
	SettledUntil time.Time       `json:"settled_until"`
	ThresholdPct float64         `json:"threshold_pct"`
	MinAmount    float64         `json:"min_amount"`
	Currency     string          `json:"currency"`
	Checked      int             `json:"checked"`
	FindingCount int             `json:"finding_count"`
	Findings     json.RawMessage `json:"findings"`
	Caller       string          `json:"caller"`
}

// InsertSpendCheckRun stores a run and prunes all but the newest
// MaxSpendCheckRuns. Findings must be a JSON array ("[]" when none).
func InsertSpendCheckRun(ctx context.Context, q Querier, r SpendCheckRun) (int64, error) {
	if r.RanAt.IsZero() {
		return 0, fmt.Errorf("%w: spend check ran_at required", ErrInvalidInput)
	}
	findings := r.Findings
	if len(findings) == 0 || string(findings) == "null" {
		findings = json.RawMessage("[]")
	}
	var probe []json.RawMessage
	if err := json.Unmarshal(findings, &probe); err != nil {
		return 0, fmt.Errorf("%w: spend check findings must be a JSON array: %v", ErrInvalidInput, err)
	}
	id, err := InsertID(ctx, q, `INSERT INTO spend_check_runs (ran_at, settled_until, threshold_pct, min_amount, currency, checked, finding_count, findings_json, caller)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, FormatTime(r.RanAt), FormatTime(r.SettledUntil), r.ThresholdPct, r.MinAmount, r.Currency,
		r.Checked, len(probe), string(findings), r.Caller)
	if err != nil {
		return 0, fmt.Errorf("store: insert spend check run: %w", err)
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM spend_check_runs WHERE id NOT IN (SELECT id FROM spend_check_runs ORDER BY ran_at DESC, id DESC LIMIT ?)`, MaxSpendCheckRuns); err != nil {
		return 0, fmt.Errorf("store: prune spend check runs: %w", err)
	}
	return id, nil
}

// LatestSpendCheckRun returns the newest stored run, or ErrNotFound.
func LatestSpendCheckRun(ctx context.Context, q Querier) (SpendCheckRun, error) {
	var r SpendCheckRun
	var ran, settled, findings string
	err := q.QueryRowContext(ctx, `SELECT id, ran_at, settled_until, threshold_pct, min_amount, currency, checked, finding_count, findings_json, caller
FROM spend_check_runs ORDER BY ran_at DESC, id DESC LIMIT 1`).Scan(&r.ID, &ran, &settled, &r.ThresholdPct, &r.MinAmount, &r.Currency, &r.Checked, &r.FindingCount, &findings, &r.Caller)
	if errors.Is(err, sql.ErrNoRows) {
		return SpendCheckRun{}, fmt.Errorf("%w: no spend check run", ErrNotFound)
	}
	if err != nil {
		return SpendCheckRun{}, fmt.Errorf("store: latest spend check run: %w", err)
	}
	if r.RanAt, err = ParseTime(ran); err != nil {
		return SpendCheckRun{}, fmt.Errorf("store: spend check run %d ran_at %q: %w", r.ID, ran, err)
	}
	if r.SettledUntil, err = ParseTime(settled); err != nil {
		return SpendCheckRun{}, fmt.Errorf("store: spend check run %d settled_until %q: %w", r.ID, settled, err)
	}
	r.Findings = json.RawMessage(findings)
	return r, nil
}

// LatestSuccessfulRun returns the newest finished refresh run whose status is
// ok or partial (any trigger), or ErrNotFound when none finished well.
func LatestSuccessfulRun(ctx context.Context, q Querier) (Run, error) {
	r, err := scanRun(q.QueryRowContext(ctx, `SELECT `+runColumns+` FROM runs WHERE status IN (?, ?) AND finished_at IS NOT NULL ORDER BY finished_at DESC, id DESC LIMIT 1`, string(RunOK), string(RunPartial)))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, fmt.Errorf("%w: no successful run", ErrNotFound)
	}
	if err != nil {
		return Run{}, fmt.Errorf("store: latest successful run: %w", err)
	}
	return r, nil
}
