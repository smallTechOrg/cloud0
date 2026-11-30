package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/attribution"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/runhealth"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/summary"
)

type fakeRunHealth struct {
	rep runhealth.Report
	err error
}

func (f fakeRunHealth) Report(context.Context) (runhealth.Report, error) { return f.rep, f.err }

func getSummary(t *testing.T, base string) summary.Response {
	t.Helper()
	res, err := http.Get(base + "/api/v1/summary")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d", res.StatusCode)
	}
	var out summary.Response
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func byID(resp summary.Response) map[string]summary.Check {
	m := map[string]summary.Check{}
	for _, c := range resp.Checks {
		m[c.ID] = c
	}
	return m
}

func TestSummary_OneFailingSourceIsUnknownNotA500(t *testing.T) {
	e := newRDEnv(t, false)
	ctx := context.Background()
	// A spend check with one breach, and a refresh that finished an hour ago.
	if _, err := store.InsertSpendCheckRun(ctx, e.store.DB, store.SpendCheckRun{RanAt: rdNow.Add(-2 * time.Hour), SettledUntil: rdNow, ThresholdPct: 20, Currency: "USD", Checked: 4,
		Findings: json.RawMessage(`[{"period":"week","project":"proj-a","service":"Cloud Run","current":300,"previous":100,"increase_pct":200,"currency":"USD"}]`)}); err != nil {
		t.Fatal(err)
	}
	w := isoweek.MustParse("2026-W43")
	run, err := store.CreateRun(ctx, e.store.DB, store.NewRun{Trigger: store.TriggerRefreshWeek, From: w, To: w, StartedAt: rdNow.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishRun(ctx, e.store.DB, run.ID, store.RunOK, rdNow.Add(-59*time.Minute), nil); err != nil {
		t.Fatal(err)
	}

	since := rdNow.Add(-24 * time.Hour)
	srv := e.withDeps(t, func(d *Deps) {
		d.Alerts = &AlertsDeps{
			Incidents: &rdIncidents{errs: map[string]error{"proj-a": fmt.Errorf("%w: grant roles/monitoring.viewer", alerting.ErrPermissionDenied)}},
			Coverage: rdCoverage{rows: []alerting.CoverageRow{{Project: "proj-a", ResourceType: "vm", Resource: "vm-1",
				Signals: []alerting.CoverageSignal{{Signal: "cpu"}}}}},
		}
		d.Attribution = &AttributionDeps{NewEngine: attribution.NewEngine}
		d.CloudRun = fakeRunHealth{rep: runhealth.Report{Services: 2, Jobs: 3, Problems: []runhealth.Problem{{Project: "proj-a", Region: "us-central1", Kind: runhealth.KindJob,
			Name: "example-job", Severity: runhealth.SeverityCritical, Reason: "ContainerMissing", Message: "Image 'example' not found.", Since: &since, ConsoleURL: "https://console.example/job"}}}}
	})
	resp := getSummary(t, srv.URL)
	if len(resp.Checks) != 10 {
		t.Fatalf("checks = %d, want 10", len(resp.Checks))
	}
	c := resp.Counts
	if c.Critical+c.Warning+c.Unknown+c.OK != 10 {
		t.Fatalf("counts = %+v", c)
	}
	if resp.Checks[0].ID != summary.IDCloudRun || resp.Checks[0].Status != summary.StatusCritical || resp.Checks[0].Items[0].Label != "job example-job" {
		t.Fatalf("first check = %+v", resp.Checks[0])
	}
	m := byID(resp)
	inc := m[summary.IDIncidents]
	if inc.Status != summary.StatusUnknown || !strings.Contains(inc.Error, "monitoring.viewer") || inc.Link != "#incidents" {
		t.Errorf("incidents = %+v", inc)
	}
	if s := m[summary.IDSpendIncreases]; s.Status != summary.StatusWarning || len(s.Items) != 1 || s.Items[0].Label != "Cloud Run in proj-a" {
		t.Errorf("spend = %+v", s)
	}
	if s := m[summary.IDCoverage]; s.Status != summary.StatusWarning || s.Value == nil || *s.Value != 1 {
		t.Errorf("coverage = %+v", s)
	}
	if s := m[summary.IDFreshness]; s.Status != summary.StatusOK || !strings.Contains(s.Detail, fmt.Sprintf("run %d", run.ID)) {
		t.Errorf("freshness = %+v", s)
	}
	if s := m[summary.IDInfraChanges]; s.Status != summary.StatusOK {
		t.Errorf("infra changes without the GitHub App = %+v", s)
	}
	// No snapshots stored: cost-based checks say what to refresh instead of failing.
	if s := m[summary.IDUnattributed]; s.Status != summary.StatusUnknown || !strings.Contains(s.Detail, "No cost snapshot") {
		t.Errorf("unattributed = %+v", s)
	}
	if s := m[summary.IDErrors]; s.Status != summary.StatusUnknown || !strings.Contains(s.Detail, "No error data") {
		t.Errorf("errors = %+v", s)
	}
	// Ordered critical, warning, unknown, ok.
	rank := map[summary.Status]int{summary.StatusCritical: 0, summary.StatusWarning: 1, summary.StatusUnknown: 2, summary.StatusOK: 3}
	for i := 1; i < len(resp.Checks); i++ {
		if rank[resp.Checks[i-1].Status] > rank[resp.Checks[i].Status] {
			t.Fatalf("not ordered by status at %d: %s before %s", i, resp.Checks[i-1].Status, resp.Checks[i].Status)
		}
	}
}

func TestSummary_NothingConfiguredStillAnswers(t *testing.T) {
	e := newRDEnv(t, false)
	srv := e.withDeps(t, func(d *Deps) {
		d.CloudRun = fakeRunHealth{err: fmt.Errorf("run.services.list on proj-a: permission denied; grant %s", runhealth.RoleViewer)}
	})
	resp := getSummary(t, srv.URL)
	m := byID(resp)
	if len(m) != 10 {
		t.Fatalf("checks = %+v", resp.Checks)
	}
	for _, id := range []string{summary.IDCloudRun, summary.IDIncidents, summary.IDCoverage, summary.IDUnattributed, summary.IDRightsizing} {
		if c := m[id]; c.Status != summary.StatusUnknown || c.Error == "" || c.Items == nil {
			t.Errorf("%s = %+v", id, c)
		}
	}
	if c := m[summary.IDCloudRun]; !strings.Contains(c.Error, "roles/run.viewer") {
		t.Errorf("cloud run error = %q", c.Error)
	}
	if c := m[summary.IDFreshness]; c.Status != summary.StatusWarning || !strings.Contains(c.Detail, "No refresh has succeeded") {
		t.Errorf("freshness = %+v", c)
	}
	if c := m[summary.IDSpendIncreases]; c.Status != summary.StatusUnknown || !strings.Contains(c.Detail, "No spend check has run yet") {
		t.Errorf("spend = %+v", c)
	}
}
