package store

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestAccessRequests_InsertGetListAndDecide(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()

	if _, err := InsertAccessRequest(ctx, s.DB, NewAccessRequest{CreatedAt: testNow, Name: "A", IPHash: "h"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("missing email: err = %v", err)
	}
	if _, err := GetAccessRequest(ctx, s.DB, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id: err = %v", err)
	}

	first, err := InsertAccessRequest(ctx, s.DB, NewAccessRequest{CreatedAt: testNow, Name: "Ada", Email: "ada@example.com", IPHash: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != AccessRequestNew || first.Company != nil || first.Message != nil || first.UserAgent != nil || first.HandledAt != nil || !first.CreatedAt.Equal(testNow) {
		t.Fatalf("first = %+v", first)
	}
	var ids []int64
	ids = append(ids, first.ID)
	for i := 1; i < 5; i++ {
		a, err := InsertAccessRequest(ctx, s.DB, NewAccessRequest{CreatedAt: testNow.Add(time.Duration(i) * time.Hour), Name: "N", Email: "n@example.com",
			Company: "Example Co", Role: "CTO", Message: "hello\nthere", IPHash: "h2", UserAgent: "Mozilla/5.0"})
		if err != nil {
			t.Fatal(err)
		}
		if a.Company == nil || *a.Company != "Example Co" || a.Message == nil || *a.Message != "hello\nthere" || a.UserAgent == nil {
			t.Fatalf("optional fields not stored: %+v", a)
		}
		ids = append(ids, a.ID)
	}

	page, err := ListAccessRequests(ctx, s.DB, "", 0, 3)
	if err != nil || len(page) != 3 || page[0].ID != ids[4] || page[2].ID != ids[2] {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	rest, err := ListAccessRequests(ctx, s.DB, "", page[2].ID, 3)
	if err != nil || len(rest) != 2 || rest[0].ID != ids[1] || rest[1].ID != ids[0] {
		t.Fatalf("second page = %+v, %v", rest, err)
	}

	decided, err := SetAccessRequestStatus(ctx, s.DB, ids[0], AccessRequestApproved, testNow.Add(24*time.Hour))
	if err != nil || decided.Status != AccessRequestApproved || decided.HandledAt == nil || !decided.HandledAt.Equal(testNow.Add(24*time.Hour)) {
		t.Fatalf("approve = %+v, %v", decided, err)
	}
	if _, err := SetAccessRequestStatus(ctx, s.DB, ids[1], AccessRequestDeclined, testNow); err != nil {
		t.Fatal(err)
	}
	approved, err := ListAccessRequests(ctx, s.DB, AccessRequestApproved, 0, 10)
	if err != nil || len(approved) != 1 || approved[0].ID != ids[0] {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	counts, err := AccessRequestCounts(ctx, s.DB)
	if err != nil || counts[AccessRequestNew] != 3 || counts[AccessRequestApproved] != 1 || counts[AccessRequestDeclined] != 1 {
		t.Fatalf("counts = %v, %v", counts, err)
	}
	back, err := SetAccessRequestStatus(ctx, s.DB, ids[0], AccessRequestNew, testNow)
	if err != nil || back.Status != AccessRequestNew || back.HandledAt != nil {
		t.Fatalf("back to new = %+v, %v", back, err)
	}

	if _, err := SetAccessRequestStatus(ctx, s.DB, ids[0], "maybe", testNow); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad status: err = %v", err)
	}
	if _, err := SetAccessRequestStatus(ctx, s.DB, 9999, AccessRequestApproved, testNow); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing id: err = %v", err)
	}
	if _, err := ListAccessRequests(ctx, s.DB, "maybe", 0, 10); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad list status: err = %v", err)
	}
	// The CHECK constraint backs up the Go validation.
	if _, err := s.DB.ExecContext(ctx, `UPDATE access_requests SET status = 'maybe' WHERE id = ?`, ids[0]); err == nil {
		t.Fatal("status CHECK constraint missing")
	}
}

func TestAccessRequests_DedupeAndDailyCountWindows(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	for i, at := range []time.Time{testNow.Add(-30 * time.Hour), testNow.Add(-2 * time.Hour), testNow.Add(-time.Hour)} {
		email := "old@example.com"
		if i > 0 {
			email = "recent@example.com"
		}
		if _, err := InsertAccessRequest(ctx, s.DB, NewAccessRequest{CreatedAt: at, Name: "N", Email: email, IPHash: "h"}); err != nil {
			t.Fatal(err)
		}
	}
	since := testNow.Add(-24 * time.Hour)
	for email, want := range map[string]bool{"old@example.com": false, "recent@example.com": true, "none@example.com": false} {
		if got, err := AccessRequestExistsSince(ctx, s.DB, email, since); err != nil || got != want {
			t.Errorf("exists %s = %v, %v; want %v", email, got, err, want)
		}
	}
	if n, err := CountAccessRequestsSince(ctx, s.DB, since); err != nil || n != 2 {
		t.Fatalf("count since = %d, %v; want 2", n, err)
	}
}

func TestMigrate_0008DownAndUpAgain(t *testing.T) {
	s := openMigrated(t)
	ctx := context.Background()
	p, err := s.provider()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 7); err != nil {
		t.Fatalf("down to 7: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx, `SELECT COUNT(*) FROM access_requests`); err == nil {
		t.Fatal("access_requests survived the down migration")
	}
	applied, err := s.Migrate(ctx)
	if err != nil || len(applied) != 2 || applied[0].Source != "0008_access_requests.sql" || applied[1].Source != "0009_anomaly_reviews.sql" {
		t.Fatalf("up again: %+v %v", applied, err)
	}
	if _, err := InsertAccessRequest(ctx, s.DB, NewAccessRequest{CreatedAt: testNow, Name: "N", Email: "e@example.com", IPHash: "h"}); err != nil {
		t.Fatal(err)
	}
}

// Both dialects must create the same columns; only the id type may differ.
func TestMigration0008_DialectsDefineTheSameColumns(t *testing.T) {
	cols := func(dir string) []string {
		b, err := migrationsFS.ReadFile(dir + "/0008_access_requests.sql")
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(b), "-- +goose Down")
		var out []string
		for _, m := range regexp.MustCompile(`(?m)^\s{4}([a-z_]+)\s+[A-Z]`).FindAllStringSubmatch(up, -1) {
			out = append(out, m[1])
		}
		sort.Strings(out)
		return out
	}
	lite, pg := cols("migrations"), cols("migrations_postgres")
	if strings.Join(lite, ",") != strings.Join(pg, ",") || len(lite) != 11 {
		t.Fatalf("sqlite columns %v, postgres columns %v", lite, pg)
	}
}
