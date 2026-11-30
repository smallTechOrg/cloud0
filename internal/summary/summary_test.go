package summary

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/errorsrc"
	"github.com/smallTechOrg/cloud0/internal/runhealth"
	"github.com/smallTechOrg/cloud0/internal/spendcheck"
)

var now = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func fptr(v float64) *float64 { return &v }

func ok(t *testing.T, c Check, want Status, contains ...string) {
	t.Helper()
	if c.Status != want {
		t.Errorf("%s: status = %s, want %s (detail %q)", c.ID, c.Status, want, c.Detail)
	}
	if c.Items == nil {
		t.Errorf("%s: items must be [] not nil", c.ID)
	}
	if c.Title == "" || c.Link == "" {
		t.Errorf("%s: title %q link %q", c.ID, c.Title, c.Link)
	}
	for _, s := range contains {
		if !strings.Contains(c.Detail, s) {
			t.Errorf("%s: detail %q lacks %q", c.ID, c.Detail, s)
		}
	}
}

func TestRun_ConcurrentOrderedAndFailuresBecomeUnknown(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	checkers := []Checker{
		{ID: "a", Title: "A", Link: "#a", Run: func(context.Context) (Check, error) { return Check{ID: "a", Status: StatusOK}, nil }},
		{ID: "b", Title: "B", Link: "#b", Run: func(context.Context) (Check, error) { return Check{}, errors.New("source down") }},
		{ID: "c", Title: "C", Link: "#c", Run: func(context.Context) (Check, error) { return Check{ID: "c", Status: StatusCritical}, nil }},
		{ID: "d", Title: "D", Link: "#d", Run: func(context.Context) (Check, error) { panic("boom") }},
		{ID: "e", Title: "E", Link: "#e", Run: func(ctx context.Context) (Check, error) { <-block; return Check{}, nil }},
		{ID: "f", Title: "F", Link: "#f", Run: func(context.Context) (Check, error) { return Check{ID: "f", Status: StatusWarning}, nil }},
	}
	start := time.Now()
	resp := Run(context.Background(), now, "USD", 100*time.Millisecond, checkers)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("a hung check must not block the summary")
	}
	var ids []string
	for _, c := range resp.Checks {
		ids = append(ids, c.ID+":"+string(c.Status))
	}
	if got := strings.Join(ids, ","); got != "c:critical,f:warning,b:unknown,d:unknown,e:unknown,a:ok" {
		t.Fatalf("order = %s", got)
	}
	if resp.Counts != (Counts{Critical: 1, Warning: 1, Unknown: 3, OK: 1}) || resp.Currency != "USD" || !resp.GeneratedAt.Equal(now) {
		t.Fatalf("resp = %+v", resp)
	}
	for _, c := range resp.Checks {
		if c.Status == StatusUnknown && (c.Error == "" || c.Title == "" || c.Link == "" || !strings.HasPrefix(c.Detail, "Could not be checked")) {
			t.Errorf("unknown check = %+v", c)
		}
	}
	if e := resp.Checks[4]; !strings.Contains(e.Error, "timed out") {
		t.Errorf("timeout check = %+v", e)
	}
}

func TestCloudRun(t *testing.T) {
	since := now.Add(-time.Hour)
	rep := runhealth.Report{Services: 24, Jobs: 14, Problems: []runhealth.Problem{
		{Project: "proj-a", Region: "us-central1", Kind: "job", Name: "cli", Severity: runhealth.SeverityCritical, Message: "Image 'x' not found.", Since: &since, ConsoleURL: "https://console.example/cli"},
		{Project: "proj-a", Region: "us-central1", Kind: "job", Name: "dbinit", Severity: runhealth.SeverityWarning, Message: "The latest execution failed."},
	}}
	c := CloudRun(rep, "https://console.example")
	ok(t, c, StatusCritical, "1 resource cannot run", "1 had its latest revision or execution fail", "24 services and 14 jobs checked")
	if len(c.Items) != 2 || c.Items[0].Label != "job cli" || c.Items[0].Link != "https://console.example/cli" || !strings.Contains(c.Items[0].Detail, "not found") || *c.Value != 2 {
		t.Errorf("items = %+v value %v", c.Items, *c.Value)
	}
	ok(t, CloudRun(runhealth.Report{Services: 3, Problems: rep.Problems[1:]}, "x"), StatusWarning)
	ok(t, CloudRun(runhealth.Report{Services: 3, Jobs: 1}, "x"), StatusOK, "Every service and job is ready")
	ok(t, CloudRun(runhealth.Report{ProjectsFailed: []runhealth.ProjectFailure{{Project: "proj-b", Error: "denied"}}}, "x"), StatusUnknown, "Could not list proj-b")
}

func TestIncidents(t *testing.T) {
	incs := []alerting.Incident{
		{Project: "proj-a", PolicyDisplayName: "CPU high", Severity: "WARNING", OpenedAt: now.Add(-2 * time.Hour), URL: "https://console.example/i1"},
		{Project: "proj-a", PolicyDisplayName: "5xx burst", Severity: "CRITICAL", ResourceName: "web", OpenedAt: now.Add(-time.Hour)},
	}
	c := Incidents(incs, nil, now)
	ok(t, c, StatusCritical, "2 alerts are open, 1 critical or error")
	if c.Items[0].Label != "5xx burst" || !strings.Contains(c.Items[0].Detail, "opened 1 h ago") || *c.Value != 2 {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, Incidents(incs[:1], nil, now), StatusWarning, "1 alert is open")
	ok(t, Incidents(nil, nil, now), StatusOK, "Nothing firing")
	ok(t, Incidents(nil, []string{"proj-b"}, now), StatusUnknown, "Could not read proj-b")
}

func TestSpendIncreases(t *testing.T) {
	ok(t, SpendIncreases(nil, now), StatusUnknown, "No spend check has run yet")
	run := &SpendRun{RanAt: now.Add(-3 * time.Hour), ThresholdPct: 20, Checked: 12, Findings: []spendcheck.Finding{
		{Period: "week", Project: "proj-a", Service: "Cloud Run", Current: 1234.5, Previous: 800, IncreasePct: 54.3, Currency: "USD", WindowStart: "2026-11-23T00:00:00Z"},
		{Period: "day", Project: "proj-a", Current: 300, Previous: 200, IncreasePct: 50, Currency: "USD"},
	}}
	c := SpendIncreases(run, now)
	ok(t, c, StatusWarning, "2 increases over 20%", "ran 3 h ago")
	if c.Items[0].Label != "Cloud Run in proj-a" || c.Items[0].Detail != "week-on-week +54.3%: 1,234.50 USD vs 800.00 USD (from 2026-11-23)" || c.Items[1].Label != "proj-a total" {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, SpendIncreases(&SpendRun{RanAt: now.Add(-time.Hour), ThresholdPct: 20, Checked: 12}, now), StatusOK, "12 pairs compared")
	ok(t, SpendIncreases(&SpendRun{RanAt: now.Add(-72 * time.Hour), ThresholdPct: 20}, now), StatusUnknown, "may have stopped")
}

func TestBudgetForecast(t *testing.T) {
	lines := []BudgetLine{
		{Label: "Account target", Kind: "target", Amount: 1000, Projected: 1300, Link: LinkTargets},
		{Label: "product-a target", Kind: "target", Amount: 100, Projected: 90, Link: LinkTargets},
		{Label: "Budget example", Kind: "budget", Amount: 1200, Projected: 1300, Link: LinkBudgets},
	}
	c := BudgetForecast("2026-12", lines, true, "USD", nil)
	ok(t, c, StatusWarning, "exceeds 2 budgets or targets of 3")
	if len(c.Items) != 2 || c.Items[0].Label != "Account target" || c.Items[0].Detail != "+30%: forecast 1,300.00 USD vs target 1,000.00 USD" || c.Items[1].Link != LinkBudgets {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, BudgetForecast("2026-12", lines[1:2], true, "USD", nil), StatusOK, "within 1 budget or target")
	ok(t, BudgetForecast("2026-12", nil, true, "USD", []string{"1 budget filters services and is not compared."}), StatusOK, "No budget or monthly target", "filters services")
	ok(t, BudgetForecast("2026-12", lines, false, "USD", nil), StatusUnknown, "No cost data for 2026-12")
}

func TestUnattributed(t *testing.T) {
	name := "vm-1"
	in := UnattributedInput{Week: "2026-W48", HasSnapshot: true, TotalNet: 1000, UnattributedNet: 150, SharedNet: 200, Currency: "USD",
		Items: []attribution.UnattributedItem{
			{Kind: "resource", Key: name, ResourceName: &name, ProjectID: "proj-a", Net: 100, SharePct: 10},
			{Kind: "sku", Key: "Storage", Service: "Cloud Storage", ProjectID: "proj-a", Net: 30, SharePct: 3},
			{Kind: "resource", Key: "b", ProjectID: "proj-a", Net: 10, SharePct: 1},
			{Kind: "resource", Key: "c", ProjectID: "proj-a", Net: 10, SharePct: 1},
		}}
	c := Unattributed(in)
	ok(t, c, StatusWarning, "15.0% of 2026-W48 (150.00 USD of 1,000.00 USD) has no product", "common or shared")
	if len(c.Items) != 3 || c.Items[0].Label != "vm-1" || c.Items[1].Label != "Cloud Storage · Storage" || *c.Value != 15 || c.Unit != UnitPercent {
		t.Errorf("items = %+v", c.Items)
	}
	in.UnattributedNet = 50
	ok(t, Unattributed(in), StatusOK, "5.0%")
	ok(t, Unattributed(UnattributedInput{Week: "2026-W48"}), StatusUnknown, "No cost snapshot for 2026-W48")
}

func TestCoverageGaps(t *testing.T) {
	rows := []alerting.CoverageRow{
		{Project: "proj-a", ResourceType: "vm", Resource: "vm-1", Signals: []alerting.CoverageSignal{{Signal: "cpu", Covered: true}, {Signal: "memory", Reason: "Ops Agent not installed"}, {Signal: "disk"}}},
		{Project: "proj-a", ResourceType: "cloud_run", Resource: "web", Signals: []alerting.CoverageSignal{{Signal: "errors", Covered: true}}},
	}
	c := CoverageGaps(rows)
	ok(t, c, StatusWarning, "1 of 2 resources has a signal no alert covers")
	if len(c.Items) != 1 || c.Items[0].Label != "vm vm-1" || c.Items[0].Detail != "proj-a · no alert for memory, disk (Ops Agent not installed)" {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, CoverageGaps(rows[1:]), StatusOK, "1 resource is covered")
}

func TestInfraChanges(t *testing.T) {
	ok(t, InfraChanges(alerting.ChangesResult{}), StatusOK, "not configured")
	res := alerting.ChangesResult{Configured: true, Repo: "example-org/infra",
		Open: []alerting.ChangeView{
			{Number: 12, Title: "cloud0: policy", Status: alerting.ChangePlanFailed, Reason: "terraform plan failed", URL: "https://github.example/pr/12", ChecksURL: "https://github.example/checks/1"},
			{Number: 13, Title: "cloud0: budget", Status: alerting.ChangeMergeBlocked, Reason: "plan destroys a resource", URL: "https://github.example/pr/13"},
			{Number: 14, Title: "cloud0: ok", Status: alerting.ChangePlanning},
		},
		Recent: []alerting.ChangeView{{Number: 10, Title: "cloud0: old", Status: alerting.ChangeApplyFailed, URL: "https://github.example/pr/10"}, {Number: 9, Status: alerting.ChangeApplied}},
	}
	c := InfraChanges(res)
	ok(t, c, StatusWarning, "3 pull requests need a human on example-org/infra")
	if len(c.Items) != 3 || c.Items[0].Link != "https://github.example/checks/1" || c.Items[1].Link != "https://github.example/pr/13" || c.Items[2].Detail != "apply failed" {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, InfraChanges(alerting.ChangesResult{Configured: true, Repo: "example-org/infra", Error: "HTTP 502"}), StatusUnknown, "HTTP 502")
	ok(t, InfraChanges(alerting.ChangesResult{Configured: true, Repo: "example-org/infra"}), StatusOK, "No stuck pull requests")
}

func TestFreshness(t *testing.T) {
	ok(t, Freshness(nil, now, FreshnessMaxAge), StatusWarning, "No refresh has succeeded yet")
	c := Freshness(&LastRun{ID: 7, FinishedAt: now.Add(-5 * time.Hour), Status: "ok", From: "2026-W48", To: "2026-W49"}, now, FreshnessMaxAge)
	ok(t, c, StatusOK, "run 7, 2026-W48 → 2026-W49", "5 h ago")
	if *c.Value != 5 || c.Unit != UnitHours {
		t.Errorf("value = %v %s", *c.Value, c.Unit)
	}
	ok(t, Freshness(&LastRun{ID: 7, FinishedAt: now.Add(-40 * time.Hour), Status: "partial", From: "2026-W48", To: "2026-W48"}, now, FreshnessMaxAge), StatusWarning, "stale", "Some sources failed")
}

func TestTopErrors(t *testing.T) {
	ok(t, TopErrors(ErrorsInput{Week: "2026-W49"}), StatusUnknown, "No error data fetched for 2026-W49")
	c := TopErrors(ErrorsInput{Week: "2026-W49", Fetched: true, Summary: errorsrc.TriageSummary{NeedsAttention: 2, Watch: 1, Headline: "web: 5xx up."},
		Top: []Item{{Label: "web", Detail: "120 5xx"}, {Label: "api", Detail: "8 5xx"}}})
	ok(t, c, StatusWarning, "2 services need attention, 1 to watch", "web: 5xx up.")
	if len(c.Items) != 2 || *c.Value != 2 {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, TopErrors(ErrorsInput{Week: "2026-W49", Fetched: true, Summary: errorsrc.TriageSummary{Watch: 3}}), StatusOK, "no service needs attention (3 to watch)")
}

func TestRightsizing(t *testing.T) {
	cands := []attribution.Candidate{
		{Kind: "idle_disk", ResourceName: "disk-1", ProjectID: "proj-a", EstimatedMonthlySaving: fptr(40)},
		{Kind: "low_cpu_vm", ResourceName: "vm-1", ProjectID: "proj-a", EstimatedMonthlySaving: fptr(160)},
		{Kind: "unused_ip", ResourceName: "ip-1", ProjectID: "proj-a"},
	}
	c := Rightsizing(RightsizingInput{Week: "2026-W48", Total: 200, Count: 3, MonthlyCost: 5000, Currency: "USD", Candidates: cands})
	ok(t, c, StatusWarning, "≈ 200.00 USD / month could be saved across 3 candidates")
	if len(c.Items) != 2 || c.Items[0].Label != "low cpu vm vm-1" || *c.Value != 200 || c.Unit != UnitCurrency {
		t.Errorf("items = %+v", c.Items)
	}
	ok(t, Rightsizing(RightsizingInput{Week: "2026-W48", Total: 20, Count: 1, MonthlyCost: 5000, Currency: "USD"}), StatusOK, "under 1% of the monthly run-rate")
	ok(t, Rightsizing(RightsizingInput{Week: "2026-W48"}), StatusOK, "No rightsizing candidates")
}
