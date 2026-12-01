package store

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
)

func TestAnomalyReviews_SetReplaceListDelete(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	w42, w43 := isoweek.MustParse("2026-W42"), isoweek.MustParse("2026-W43")
	if _, err := SetAnomalyReview(ctx, s.DB, w42, AnomalyReview{Scope: "all", Item: "", State: ReviewAcknowledged, BySub: "u1", ByEmail: "a@example.com"}, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := SetAnomalyReview(ctx, s.DB, w42, AnomalyReview{Scope: "all", Item: "Cloud SQL", State: ReviewAcknowledged, BySub: "u1"}, testNow); err != nil {
		t.Fatal(err)
	}
	later := testNow.Add(time.Hour)
	got, err := SetAnomalyReview(ctx, s.DB, w42, AnomalyReview{Scope: "all", Item: "Cloud SQL", State: ReviewDismissed, Reason: "planned migration", BySub: "u2"}, later)
	if err != nil || got.Week != "2026-W42" || !got.UpdatedAt.Equal(later.UTC().Truncate(time.Second)) {
		t.Fatalf("replace: %+v %v", got, err)
	}
	if _, err := SetAnomalyReview(ctx, s.DB, w43, AnomalyReview{Scope: "proj-a", Item: "", State: ReviewDismissed, BySub: "u1"}, testNow); err != nil {
		t.Fatal(err)
	}
	m, err := AnomalyReviewsInRange(ctx, s.DB, "all", w42, w43)
	if err != nil || len(m) != 1 || len(m[w42]) != 2 {
		t.Fatalf("range: %+v %v", m, err)
	}
	if r := m[w42]["Cloud SQL"]; r.State != ReviewDismissed || r.Reason != "planned migration" || r.BySub != "u2" || r.ByEmail != "" {
		t.Fatalf("replaced review: %+v", r)
	}
	if r := m[w42][""]; r.State != ReviewAcknowledged || r.ByEmail != "a@example.com" || r.Scope != "all" {
		t.Fatalf("week review: %+v", r)
	}
	if err := DeleteAnomalyReview(ctx, s.DB, w42, "all", "Cloud SQL"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteAnomalyReview(ctx, s.DB, w42, "all", "Cloud SQL"); err != nil {
		t.Fatalf("deleting twice: %v", err)
	}
	if m, _ = AnomalyReviewsInRange(ctx, s.DB, "all", w42, w42); len(m[w42]) != 1 {
		t.Fatalf("after delete: %+v", m)
	}
}

func TestAnomalyReviews_InvalidInput(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	w := isoweek.MustParse("2026-W42")
	for name, r := range map[string]AnomalyReview{
		"bad state":   {Scope: "all", State: "open", BySub: "u"},
		"no sub":      {Scope: "all", State: ReviewDismissed},
		"no scope":    {State: ReviewDismissed, BySub: "u"},
		"long reason": {Scope: "all", State: ReviewDismissed, BySub: "u", Reason: strings.Repeat("x", MaxReviewReasonLen+1)},
	} {
		if _, err := SetAnomalyReview(ctx, s.DB, w, r, testNow); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMigration0009_DownUpAndDialects(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	p, err := s.provider()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 8); err != nil {
		t.Fatalf("down to 8: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx, `SELECT COUNT(*) FROM anomaly_reviews`); err == nil {
		t.Fatal("anomaly_reviews survived the down migration")
	}
	if applied, err := s.Migrate(ctx); err != nil || len(applied) != 1 || applied[0].Source != "0009_anomaly_reviews.sql" {
		t.Fatalf("up again: %+v %v", applied, err)
	}
	cols := func(dir string) string {
		b, err := migrationsFS.ReadFile(dir + "/0009_anomaly_reviews.sql")
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(b), "-- +goose Down")
		var out []string
		for _, m := range regexp.MustCompile(`(?m)^\s{4}([a-z_]+)\s+[A-Z]`).FindAllStringSubmatch(up, -1) {
			out = append(out, m[1])
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	if lite, pg := cols("migrations"), cols("migrations_postgres"); lite != pg || strings.Count(lite, ",") != 8 {
		t.Fatalf("sqlite %s, postgres %s", lite, pg)
	}
}
