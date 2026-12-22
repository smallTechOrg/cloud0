package spendcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func day(s string) time.Time { return ts(s + "T00:00:00Z") }

func one(t *testing.T, now time.Time, settle time.Duration, p string) PeriodWindows {
	t.Helper()
	ws := Windows(now, settle, []string{p})
	if len(ws) != 1 {
		t.Fatalf("windows = %v", ws)
	}
	return ws[0]
}

func wantWin(t *testing.T, name string, got Window, start, end string) {
	t.Helper()
	if !got.Start.Equal(day(start)) || !got.End.Equal(day(end)) {
		t.Errorf("%s = [%s, %s), want [%s, %s)", name, got.Start.Format("2006-01-02"), got.End.Format("2006-01-02"), start, end)
	}
}

func TestDayWindows(t *testing.T) {
	cases := []struct {
		name, now   string
		settle      time.Duration
		cur, prev   string
		curE, prevE string
	}{
		{"plain", "2026-11-30T10:00:00Z", 0, "2026-11-29", "2026-11-28", "2026-11-30", "2026-11-29"},
		{"settle pushes back a day", "2026-11-30T10:00:00Z", 48 * time.Hour, "2026-11-27", "2026-11-26", "2026-11-28", "2026-11-27"},
		{"month boundary", "2026-12-01T05:00:00Z", 0, "2026-11-30", "2026-11-29", "2026-12-01", "2026-11-30"},
		{"year boundary with settle", "2027-01-02T01:00:00Z", 48 * time.Hour, "2026-12-30", "2026-12-29", "2026-12-31", "2026-12-30"},
		{"exact midnight cutoff", "2026-11-30T00:00:00Z", 0, "2026-11-29", "2026-11-28", "2026-11-30", "2026-11-29"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := one(t, ts(c.now), c.settle, PeriodDay)
			wantWin(t, "current", w.Current, c.cur, c.curE)
			wantWin(t, "previous", w.Previous, c.prev, c.prevE)
		})
	}
}

func TestWeekWindows(t *testing.T) {
	// 2026-12-28 is the Monday of 2026-W53; 2027-01-04 starts 2027-W01.
	w := one(t, ts("2027-01-05T12:00:00Z"), 0, PeriodWeek)
	wantWin(t, "current", w.Current, "2026-12-28", "2027-01-04")
	wantWin(t, "previous", w.Previous, "2026-12-21", "2026-12-28")

	// 48 h settle on Tuesday 2027-01-05 01:00 → cutoff Sun 2027-01-03, still in W53: last complete is W52.
	w = one(t, ts("2027-01-05T01:00:00Z"), 48*time.Hour, PeriodWeek)
	wantWin(t, "current", w.Current, "2026-12-21", "2026-12-28")

	// 2025-12-29 is the Monday of 2026-W01.
	w = one(t, ts("2026-01-06T00:00:00Z"), 0, PeriodWeek)
	wantWin(t, "current", w.Current, "2025-12-29", "2026-01-05")
	wantWin(t, "previous", w.Previous, "2025-12-22", "2025-12-29")

	// Cutoff exactly Monday 00:00: the week that just ended counts.
	w = one(t, ts("2026-11-30T00:00:00Z"), 0, PeriodWeek)
	wantWin(t, "current", w.Current, "2026-11-23", "2026-11-30")
}

func TestMonthWindows(t *testing.T) {
	// First of the month: nothing settled yet → skipped.
	w := one(t, ts("2026-11-01T10:00:00Z"), 0, PeriodMonth)
	if w.SkippedReason == "" || !strings.Contains(w.SkippedReason, "2026-11") {
		t.Errorf("1st of month should be skipped, got %+v", w)
	}

	// Mid month: 1..29 Nov vs 1..29 Oct.
	w = one(t, ts("2026-11-30T10:00:00Z"), 0, PeriodMonth)
	wantWin(t, "current", w.Current, "2026-11-01", "2026-11-30")
	wantWin(t, "previous", w.Previous, "2026-10-01", "2026-10-30")

	// Mar 31 (non-leap): 30 settled days of March vs February clamped to 28.
	w = one(t, ts("2027-03-31T10:00:00Z"), 0, PeriodMonth)
	wantWin(t, "current", w.Current, "2027-03-01", "2027-03-31")
	wantWin(t, "previous", w.Previous, "2027-02-01", "2027-03-01")
	// Leap year: clamp to 29.
	w = one(t, ts("2028-03-31T10:00:00Z"), 0, PeriodMonth)
	wantWin(t, "previous", w.Previous, "2028-02-01", "2028-03-01")

	// Settle hours crossing a month boundary: Dec 2 01:00 − 48 h = Nov 30 01:00 →
	// November's 29 settled days vs October's first 29.
	w = one(t, ts("2026-12-02T01:00:00Z"), 48*time.Hour, PeriodMonth)
	if w.SkippedReason != "" {
		t.Fatalf("unexpected skip: %s", w.SkippedReason)
	}
	wantWin(t, "current", w.Current, "2026-11-01", "2026-11-30")
	wantWin(t, "previous", w.Previous, "2026-10-01", "2026-10-30")
}

func TestSpanSkipsSkipped(t *testing.T) {
	ws := Windows(ts("2026-11-01T10:00:00Z"), 0, AllPeriods)
	s := Span(ws)
	// day prev starts Oct 30; week prev (2026-W42) starts Oct 12; month skipped.
	if !s.Start.Equal(day("2026-10-12")) || !s.End.Equal(day("2026-11-01")) {
		t.Errorf("span = %v..%v", s.Start, s.End)
	}
}

func TestBreach(t *testing.T) {
	cases := []struct {
		cur, prev, x, min float64
		want              bool
	}{
		{120, 100, 20, 0, false},   // exactly at threshold
		{120.01, 100, 20, 0, true}, // just over
		{150, 100, 20, 200, false}, // below min_amount
		{200, 100, 20, 200, true},  // min_amount is inclusive
		{50, 0, 20, 0, false},      // no previous spend: no basis
		{50, -3, 20, 0, false},     // credits-only previous
		{90, 100, 20, 0, false},    // decrease
	}
	for _, c := range cases {
		if got := Breach(c.cur, c.prev, c.x, c.min); got != c.want {
			t.Errorf("Breach(%v,%v,%v,%v) = %v, want %v", c.cur, c.prev, c.x, c.min, got, c.want)
		}
	}
}

func TestNewSpend(t *testing.T) {
	cases := []struct {
		cur, prev, min float64
		want           bool
	}{
		{1153, 0, 100, true},    // left the free tier: ₹0 → ₹1,153
		{100, 0, 100, true},     // min_amount is inclusive
		{99, 0, 100, false},     // below min_amount
		{500, 0.004, 100, true}, // rounding dust counts as none
		{500, 0.01, 100, false}, // real previous spend: Breach decides
		{500, -3, 100, false},   // credits-only previous: no basis
		{500, 0, 0, false},      // no min_amount: no sense of significant
	}
	for _, c := range cases {
		if got := NewSpend(c.cur, c.prev, c.min); got != c.want {
			t.Errorf("NewSpend(%v,%v,%v) = %v, want %v", c.cur, c.prev, c.min, got, c.want)
		}
	}
}

func TestEvaluateTotalsAndServices(t *testing.T) {
	ws := Windows(ts("2026-11-30T10:00:00Z"), 0, []string{PeriodDay})
	cur, prev := day("2026-11-29"), day("2026-11-28")
	costs := []DailyCost{
		{prev, "proj-a", "Cloud Run", 100}, {cur, "proj-a", "Cloud Run", 150}, // +50 %
		{prev, "proj-a", "Compute Engine", 1000}, {cur, "proj-a", "Compute Engine", 1000}, // flat
		{cur, "proj-a", "Gemini API", 500},                                  // new: no previous → new spend
		{prev, "proj-b", "Cloud Run", 10}, {cur, "proj-b", "Cloud Run", 30}, // +200 % but < min
		{day("2026-11-20"), "proj-a", "Cloud Run", 9999}, // outside both windows
	}
	f, checked := Evaluate(costs, ws, Options{ThresholdPct: 20, MinAmount: 100, Currency: "INR"})
	// compared: a/Cloud Run, a/Compute, a/Gemini (new), a total, b/Cloud Run, b total = 6
	if checked != 6 {
		t.Errorf("checked = %d", checked)
	}
	// New spend first: a/Gemini 500 vs none. Then proj-a total 1650 vs 1100 = +50 %; a/Cloud Run +50 %.
	if len(f) != 3 {
		t.Fatalf("findings = %+v", f)
	}
	g := f[0]
	if !g.New || g.Service != "Gemini API" || g.Current != 500 || g.Previous != 0 || g.IncreasePct != 0 {
		t.Errorf("new spend finding = %+v", g)
	}
	if g.Message != "Spend on Gemini API in proj-a started day-on-day: 500.00 INR vs none (2026-11-29 vs 2026-11-28)" {
		t.Errorf("new spend message = %q", g.Message)
	}
	f = f[1:]
	for _, x := range f {
		if x.Project != "proj-a" || x.IncreasePct != 50 || x.Period != "day" {
			t.Errorf("finding %+v", x)
		}
	}
	if f[0].Service != "" || f[0].Current != 1650 || f[0].Previous != 1100 {
		t.Errorf("total first (tie broken by service): %+v", f[0])
	}
	if !strings.HasPrefix(f[0].Message, "Total spend in proj-a rose 50.0% day-on-day: 1,650.00 INR vs 1,100.00 INR (2026-11-29 vs 2026-11-28)") {
		t.Errorf("message = %q", f[0].Message)
	}
	if f[1].Service != "Cloud Run" || !strings.HasPrefix(f[1].Message, "Spend on Cloud Run in proj-a rose 50.0%") {
		t.Errorf("service finding = %+v", f[1])
	}
	if f[0].WindowStart != "2026-11-29T00:00:00Z" || f[0].WindowEnd != "2026-11-30T00:00:00Z" {
		t.Errorf("window = %s..%s", f[0].WindowStart, f[0].WindowEnd)
	}
}

func TestWriteLogLines(t *testing.T) {
	f := []Finding{
		{Message: "m1", Event: EventName, Period: "week", Project: "p", Service: "", Current: 10, Previous: 5, IncreasePct: 100, ThresholdPct: 20, Currency: "INR", WindowStart: "a", WindowEnd: "b"},
		{Message: "m2", Event: EventName, Period: "day", Project: "p", Service: "Cloud Run", Current: 3, Previous: 2, IncreasePct: 50, ThresholdPct: 20, Currency: "INR", WindowStart: "c", WindowEnd: "d"},
	}
	var buf bytes.Buffer
	if err := WriteLogLines(&buf, f); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", buf.String())
	}
	want := `{"severity":"WARNING","message":"m1","cloud0_event":"spend_increase","period":"week","project":"p","service":"","current":10,"previous":5,"increase_pct":100,"threshold_pct":20,"currency":"INR","window_start":"a","window_end":"b"}`
	if lines[0] != want {
		t.Errorf("line = %s\nwant  %s", lines[0], want)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &m); err != nil || m["service"] != "Cloud Run" || m["severity"] != "WARNING" {
		t.Errorf("line 2 = %s (%v)", lines[1], err)
	}
}

func TestFormatMoney(t *testing.T) {
	for in, want := range map[float64]string{0: "0.00", 12.345: "12.35", 1234.5: "1,234.50", 1234567.891: "1,234,567.89", -1500: "-1,500.00", 999: "999.00"} {
		if got := FormatMoney(in); got != want {
			t.Errorf("FormatMoney(%v) = %q, want %q", in, got, want)
		}
	}
}

type fakeFetcher struct {
	costs      []DailyCost
	start, end time.Time
	projects   []string
	called     int
	err        error
}

func (f *fakeFetcher) DailyCosts(_ context.Context, start, end time.Time, projects []string) ([]DailyCost, error) {
	f.called++
	f.start, f.end, f.projects = start, end, projects
	return f.costs, f.err
}

func TestRunQueriesSpanOnce(t *testing.T) {
	ff := &fakeFetcher{}
	res, err := Run(context.Background(), ff, Request{Now: ts("2026-11-30T10:00:00Z"), Settle: 48 * time.Hour, Periods: AllPeriods, Projects: []string{"p"}, ThresholdPct: 20, Currency: "INR"})
	if err != nil {
		t.Fatal(err)
	}
	if ff.called != 1 || !ff.start.Equal(day("2026-10-01")) || !ff.end.Equal(day("2026-11-28")) {
		t.Errorf("fetch = %d %v..%v", ff.called, ff.start, ff.end)
	}
	if !res.SettledUntil.Equal(day("2026-11-28")) || len(res.Periods) != 3 || res.Findings == nil {
		t.Errorf("result = %+v", res)
	}
}

func TestBuildQuery(t *testing.T) {
	q := BuildQuery("p.d.t")
	for _, s := range []string{"`p.d.t`", "DATE(_PARTITIONTIME) BETWEEN @part_start AND @part_end", "UNNEST(credits)", "project.id IN UNNEST(@projects)", "DATE(usage_start_time)"} {
		if !strings.Contains(q, s) {
			t.Errorf("query lacks %q", s)
		}
	}
}
