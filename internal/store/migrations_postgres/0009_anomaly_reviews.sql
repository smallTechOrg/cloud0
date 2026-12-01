-- +goose Up
-- Review state of an anomaly flag (a week, or one service in it, whose
-- week-over-week change crossed the thresholds). Flags themselves are
-- computed from snapshots; this only records that a person acknowledged or
-- dismissed one. item is the service label, or '' for the week total.
-- No row = the flag is open.
CREATE TABLE anomaly_reviews (
    iso_year    INTEGER NOT NULL,
    iso_week    INTEGER NOT NULL,
    scope       TEXT    NOT NULL,
    item        TEXT    NOT NULL,
    state       TEXT    NOT NULL CHECK (state IN ('acknowledged', 'dismissed')),
    reason      TEXT,
    by_sub      TEXT    NOT NULL,
    by_email    TEXT,
    updated_at  TEXT    NOT NULL,
    PRIMARY KEY (iso_year, iso_week, scope, item)
);

-- +goose Down
DROP TABLE anomaly_reviews;
