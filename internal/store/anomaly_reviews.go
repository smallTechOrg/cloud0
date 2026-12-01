package store

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

// Anomaly review states (migration 0009). An anomaly flag without a review
// row is open.
const (
	ReviewAcknowledged = "acknowledged"
	ReviewDismissed    = "dismissed"
	// MaxReviewReasonLen bounds the optional reason, in characters.
	MaxReviewReasonLen = 500
)

// AnomalyReview is the review state of one flag: a week (Item "") or one
// service in it, for one scope.
type AnomalyReview struct {
	Week      string    `json:"week"`
	Scope     string    `json:"scope"`
	Item      string    `json:"item"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	BySub     string    `json:"by_sub"`
	ByEmail   string    `json:"by_email,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// SetAnomalyReview records (or replaces) the review of a flag.
func SetAnomalyReview(ctx context.Context, q Querier, week isoweek.Week, r AnomalyReview, now time.Time) (AnomalyReview, error) {
	if !week.Valid() || r.Scope == "" || r.BySub == "" || now.IsZero() {
		return AnomalyReview{}, fmt.Errorf("%w: anomaly review needs a week, scope, by_sub and now", ErrInvalidInput)
	}
	if r.State != ReviewAcknowledged && r.State != ReviewDismissed {
		return AnomalyReview{}, fmt.Errorf("%w: anomaly review state %q", ErrInvalidInput, r.State)
	}
	if utf8.RuneCountInString(r.Reason) > MaxReviewReasonLen {
		return AnomalyReview{}, fmt.Errorf("%w: reason longer than %d characters", ErrInvalidInput, MaxReviewReasonLen)
	}
	r.Week, r.UpdatedAt = week.String(), now.UTC().Truncate(time.Second)
	_, err := q.ExecContext(ctx, `INSERT INTO anomaly_reviews (iso_year, iso_week, scope, item, state, reason, by_sub, by_email, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (iso_year, iso_week, scope, item) DO UPDATE SET state = excluded.state, reason = excluded.reason, by_sub = excluded.by_sub, by_email = excluded.by_email, updated_at = excluded.updated_at`,
		week.Year, week.Week, r.Scope, r.Item, r.State, nullIfEmpty(r.Reason), r.BySub, nullIfEmpty(r.ByEmail), FormatTime(r.UpdatedAt))
	if err != nil {
		return AnomalyReview{}, fmt.Errorf("store: set anomaly review %s: %w", week, err)
	}
	return r, nil
}

// DeleteAnomalyReview reopens a flag; reopening an open flag is not an error.
func DeleteAnomalyReview(ctx context.Context, q Querier, week isoweek.Week, scope, item string) error {
	if _, err := q.ExecContext(ctx, `DELETE FROM anomaly_reviews WHERE iso_year = ? AND iso_week = ? AND scope = ? AND item = ?`, week.Year, week.Week, scope, item); err != nil {
		return fmt.Errorf("store: delete anomaly review %s: %w", week, err)
	}
	return nil
}

// AnomalyReviewsInRange returns the reviews of one scope for first..last
// inclusive, keyed by week then item.
func AnomalyReviewsInRange(ctx context.Context, q Querier, scope string, first, last isoweek.Week) (map[isoweek.Week]map[string]AnomalyReview, error) {
	if !first.Valid() || !last.Valid() || isoweek.Compare(first, last) > 0 {
		return nil, fmt.Errorf("%w: week range %v..%v", ErrInvalidInput, first, last)
	}
	rows, err := q.QueryContext(ctx, `SELECT iso_year, iso_week, item, state, COALESCE(reason, ''), by_sub, COALESCE(by_email, ''), updated_at FROM anomaly_reviews
WHERE scope = ? AND (iso_year * 100 + iso_week) BETWEEN ? AND ?`, scope, weekOrdinal(first), weekOrdinal(last))
	if err != nil {
		return nil, fmt.Errorf("store: anomaly reviews in range: %w", err)
	}
	defer rows.Close()
	out := map[isoweek.Week]map[string]AnomalyReview{}
	for rows.Next() {
		var w isoweek.Week
		var r AnomalyReview
		var updated string
		if err := rows.Scan(&w.Year, &w.Week, &r.Item, &r.State, &r.Reason, &r.BySub, &r.ByEmail, &updated); err != nil {
			return nil, fmt.Errorf("store: anomaly reviews in range: %w", err)
		}
		if r.UpdatedAt, err = ParseTime(updated); err != nil {
			return nil, fmt.Errorf("store: anomaly review updated_at %q: %w", updated, err)
		}
		r.Week, r.Scope = w.String(), scope
		if out[w] == nil {
			out[w] = map[string]AnomalyReview{}
		}
		out[w][r.Item] = r
	}
	return out, rows.Err()
}
