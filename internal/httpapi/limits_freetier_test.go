package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alertlog"
	"github.com/smallTechOrg/cloud0/internal/freetier"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/limits"
	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
)

type ftUsage struct {
	lines []freetier.Line
	err   error
}

func (f *ftUsage) MonthUsage(context.Context, time.Time, time.Time) ([]freetier.Line, error) {
	return f.lines, f.err
}

type ftCatalog map[string]map[string][]freetier.Tier

func (c ftCatalog) Tiers(_ context.Context, id string) (map[string][]freetier.Tier, error) {
	if t, ok := c[id]; ok {
		return t, nil
	}
	return nil, errors.New("no catalog")
}

// Two weeks into a 30-day month: 1,071,060 uptime checks of a 1M free tier
// (over), 100 of 150 MiB metric volume (projected over 100 % → over), 30 of
// 1M time series (ok).
var ftLines = []freetier.Line{
	{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "UP", SKU: "Monitoring Uptime Checks", PricingUnit: "count", Usage: 1071060, Cost: 1507.481},
	{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "MV", SKU: "Metric Volume", PricingUnit: "mebibyte", Usage: 100},
	{ServiceID: "MON", Service: "Cloud Monitoring", SKUID: "TS", SKU: "Time series billed count", PricingUnit: "count", Usage: 30},
}

var ftCat = ftCatalog{"MON": {
	"UP": {{Start: 0}, {Start: 1000000, Paid: true}},
	"MV": {{Start: 0}, {Start: 150, Paid: true}},
	"TS": {{Start: 0}, {Start: 1000000, Paid: true}},
}}

func ftStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), testenv.TempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestLimits_DiscoveredFreeTiers(t *testing.T) {
	now := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	st := ftStore(t)
	deps := Deps{Config: jobsConfig(t, jobsAud, jobsInvoker), Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return now }, FreeTier: &FreeTierDeps{Usage: &ftUsage{lines: ftLines}, Catalog: ftCat}}
	resp, err := deps.evaluateLimits(context.Background(), weekOf(t, "2026-W46"), now, true)
	if err != nil {
		t.Fatal(err)
	}
	if resp.FreeTierError != nil {
		t.Errorf("free_tier_error = %q", *resp.FreeTierError)
	}
	var cat []limitEntry
	for _, e := range resp.Limits {
		if e.Source == "catalog" {
			cat = append(cat, e)
		} else if e.Source != "allowance" || e.Editable == e.Stub {
			t.Errorf("seeded row %s: source %q editable %v", e.ID, e.Source, e.Editable)
		}
	}
	if len(cat) != 3 {
		t.Fatalf("catalog rows = %+v", cat)
	}
	up := cat[0]
	if up.ID != CatalogLimitPrefix+"UP" || up.Service != "Cloud Monitoring" || up.Label != "Monitoring Uptime Checks" || up.Unit != "count" ||
		up.Allowance != 1000000 || up.Level != limits.LevelOver || up.Editable || up.BilledCost == nil || *up.BilledCost != 1507.48 ||
		up.Used == nil || *up.Used != 1071060 || up.Reason == nil {
		t.Errorf("uptime row = %+v", up)
	}
	if mv := cat[1]; mv.Label != "Metric Volume" || mv.Level != limits.LevelOver || *mv.Projected != 200 {
		t.Errorf("metric volume row (100 MiB in half the month → 200 projected) = %+v", mv)
	}
	if ts := cat[2]; ts.Level != limits.LevelOK {
		t.Errorf("time series row = %+v", ts)
	}

	// Without discovery (the metrics table path) no catalog rows and no error.
	resp, err = deps.evaluateLimits(context.Background(), weekOf(t, "2026-W46"), now, false)
	if err != nil || resp.FreeTierError != nil {
		t.Fatalf("err %v free_tier_error %v", err, resp.FreeTierError)
	}
	for _, e := range resp.Limits {
		if e.Source == "catalog" {
			t.Errorf("catalog row without discovery: %s", e.ID)
		}
	}

	// A usage failure keeps the seeded rows and explains itself.
	deps.FreeTier = &FreeTierDeps{Usage: &ftUsage{err: errors.New("boom")}, Catalog: ftCat}
	resp, err = deps.evaluateLimits(context.Background(), weekOf(t, "2026-W46"), now, true)
	if err != nil || resp.FreeTierError == nil || len(resp.Limits) == 0 {
		t.Fatalf("err %v free_tier_error %v rows %d", err, resp.FreeTierError, len(resp.Limits))
	}
	// Not wired at all.
	deps.FreeTier = nil
	resp, _ = deps.evaluateLimits(context.Background(), weekOf(t, "2026-W46"), now, true)
	if resp.FreeTierError == nil || !strings.Contains(*resp.FreeTierError, "not discovered") {
		t.Errorf("free_tier_error = %v", resp.FreeTierError)
	}
}

func TestSpendCheck_LimitWarningsOncePerLevel(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	st := ftStore(t)
	now := jobsNow // 2026-11-30 10:00 UTC
	lines := append([]freetier.Line(nil), ftLines...)
	lines[1].Usage = 130 // 87 % of 150 MiB used: near
	usage := &ftUsage{lines: lines}
	build := func() {
		env.h = NewHandler(Deps{
			Config: jobsConfig(t, jobsAud, jobsInvoker), Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now: func() time.Time { return now }, Jobs: &JobsDeps{Verifier: func() *oidc.Verifier {
				v := oidc.NewGoogle(jobsAud)
				v.JWKSURL = env.is.URL()
				v.Now = func() time.Time { return jobsNow }
				return v
			}(), Fetcher: env.fetch, Stdout: env.stdout},
			FreeTier: &FreeTierDeps{Usage: usage, Catalog: ftCat},
			UI:       http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		})
	}
	build()
	run := func() (spendCheckResponse, []map[string]any) {
		t.Helper()
		env.stdout.Reset()
		rec := env.post(env.token(nil), `{"periods": ["day"]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d %s", rec.Code, rec.Body)
		}
		var res spendCheckResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		var lines []map[string]any
		for _, l := range strings.Split(strings.TrimSpace(env.stdout.String()), "\n") {
			if l == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatalf("log line %q: %v", l, err)
			}
			if m["cloud0_event"] == alertlog.Event && strings.HasPrefix(m["kind"].(string), "free_tier_") {
				lines = append(lines, m)
			}
		}
		return res, lines
	}

	res, logged := run()
	if res.LimitCheckError != nil {
		t.Errorf("limit_check_error = %q", *res.LimitCheckError)
	}
	// Uptime 107 % (over) and metric volume 130 of 150 MiB (87 %, near): one line per level.
	if len(res.LimitWarnings) != 2 || len(logged) != 2 {
		t.Fatalf("warnings %+v lines %v", res.LimitWarnings, logged)
	}
	w := res.LimitWarnings[0]
	if !w.Alerted || w.LimitID != "sku/UP" || w.Level != limits.LevelOver || w.Month != "2026-11" || w.Currency != "INR" ||
		w.BilledCost == nil || !strings.Contains(w.Message, "free tier used up in 2026-11") || !strings.Contains(w.Message, "billed so far 1,507.48 INR") {
		t.Errorf("uptime warning = %+v", w)
	}
	if mv := res.LimitWarnings[1]; !mv.Alerted || mv.Level != limits.LevelNear || !strings.HasPrefix(mv.Message, "Cloud Monitoring · Metric Volume: 87% of the 150 mebibyte free tier used in 2026-11") {
		t.Errorf("metric volume warning = %+v", mv)
	}
	if logged[0]["kind"] != alertlog.KindFreeTierOver || logged[0]["severity"] != "WARNING" || logged[0]["count"] != 1.0 ||
		logged[0]["message"] != w.Message || logged[1]["kind"] != alertlog.KindFreeTierNear {
		t.Errorf("log lines = %v", logged)
	}
	if items, _ := logged[0]["items"].([]any); len(items) != 1 || items[0].(map[string]any)["limit_id"] != "sku/UP" {
		t.Errorf("over items = %v", logged[0]["items"])
	}

	// Later the same month, same levels: listed, not logged again.
	now = now.Add(6 * time.Hour)
	res, logged = run()
	if len(res.LimitWarnings) != 2 || len(logged) != 0 || res.LimitWarnings[0].Alerted {
		t.Fatalf("second run: warnings %+v lines %v", res.LimitWarnings, logged)
	}

	// Metric volume crosses 100 %: escalation is logged once more.
	lines[1].Usage = 151
	res, logged = run()
	if len(logged) != 1 || logged[0]["kind"] != alertlog.KindFreeTierOver || !strings.HasPrefix(logged[0]["message"].(string), "Cloud Monitoring · Metric Volume: free tier used up") {
		t.Fatalf("escalation: lines %v", logged)
	}

	// "limits": false skips the check.
	env.stdout.Reset()
	rec := env.post(env.token(nil), `{"periods": ["day"], "limits": false}`)
	var res2 spendCheckResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &res2)
	if rec.Code != http.StatusOK || len(res2.LimitWarnings) != 0 {
		t.Errorf("limits=false: %d %s", rec.Code, rec.Body)
	}
}

func weekOf(t *testing.T, s string) isoweek.Week {
	t.Helper()
	w, err := isoweek.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestSortLimits_GroupsByServiceHighestPercentFirst(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	es := []limitEntry{
		{ID: "gcs_a", Service: "Cloud Storage", Label: "A", Pct: p(40)},
		{ID: "log", Service: "Cloud Logging", Label: "Ingest", Pct: p(8)},
		{ID: "gcs_b", Service: "Cloud Storage", Label: "B", Pct: p(205)},
		{ID: "mon_up", Service: "Cloud Monitoring", Label: "Uptime", Pct: p(150)},
		{ID: "gcs_nd", Service: "Cloud Storage", Label: "C", Pct: nil},
		{ID: "mon_mv", Service: "Cloud Monitoring", Label: "Metric volume", Pct: p(10)},
		{ID: "run_nd", Service: "Cloud Run", Label: "Egress", Pct: nil},
	}
	sortLimits(es)
	var got []string
	for _, e := range es {
		got = append(got, e.ID)
	}
	want := "gcs_b gcs_a gcs_nd mon_up mon_mv log run_nd"
	if strings.Join(got, " ") != want {
		t.Errorf("order = %s, want %s", strings.Join(got, " "), want)
	}
}
