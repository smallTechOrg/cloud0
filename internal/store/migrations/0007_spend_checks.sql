-- +goose Up
-- Spend-check results (SMA-101). POST /api/jobs/spend-check stores each run
-- here (its breaches as JSON) so the Summary page can show the latest one;
-- only the newest runs are kept (store.MaxSpendCheckRuns).
CREATE TABLE spend_check_runs (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    ran_at         TEXT    NOT NULL,
    settled_until  TEXT    NOT NULL,
    threshold_pct  REAL    NOT NULL,
    min_amount     REAL    NOT NULL,
    currency       TEXT    NOT NULL,
    checked        INTEGER NOT NULL,
    finding_count  INTEGER NOT NULL,
    findings_json  TEXT    NOT NULL,
    caller         TEXT    NOT NULL
);
CREATE INDEX idx_spend_check_runs_ran_at ON spend_check_runs (ran_at DESC);

-- +goose Down
DROP INDEX idx_spend_check_runs_ran_at;
DROP TABLE spend_check_runs;
