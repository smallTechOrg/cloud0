package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

var mcpWriteTools = map[string]bool{"set_week_note": true, "review_anomaly": true, "refresh_week": true, "propose_alert_change": true}

// writeFixture is the MCP fixture with identity verification on, two
// refreshed weeks (W42 is flagged against W41), a public URL for links and
// a controllable clock.
type writeFixture struct {
	*fixture
	is  *zer0test.Issuer
	now *time.Time
	src *fakeSource
}

func newWriteFixture(t *testing.T, alerts *AlertsDeps) *writeFixture {
	t.Helper()
	f, is, now := newIdentityFixture(t)
	f.refreshWeek(t, "2026-W41")
	// Low thresholds so W42 (and its bigger services) is flagged against W41.
	if _, err := store.PutThresholds(context.Background(), f.store.DB, 20, 10, *now); err != nil {
		t.Fatal(err)
	}
	f.deps.Config.PublicURL = "https://cloud0.example.com"
	f.deps.Alerts = alerts
	f.srv.Close()
	f.srv = httptest.NewServer(NewHandler(f.deps))
	t.Cleanup(f.srv.Close)
	return &writeFixture{fixture: f, is: is, now: now, src: f.deps.Refresh.Source.(*fakeSource)}
}

// call runs a tool as a person with roles (none = no identity header).
func (w *writeFixture) call(t *testing.T, name, args string, roles ...string) map[string]any {
	t.Helper()
	id := ""
	if len(roles) > 0 {
		id = w.is.Identity(roles...)
	}
	return w.mcpIdentity(t, id, rpc(9, "tools/call", `{"name":"`+name+`","arguments":`+args+`}`))
}

func (w *writeFixture) ok(t *testing.T, name, args string, roles ...string) map[string]any {
	t.Helper()
	r := w.call(t, name, args, roles...)
	if r["isError"] == true {
		t.Fatalf("%s %s: %s", name, args, toolText(r))
	}
	return r["structuredContent"].(map[string]any)
}

func (w *writeFixture) refused(t *testing.T, name, args string, roles ...string) string {
	t.Helper()
	r := w.call(t, name, args, roles...)
	if r["isError"] != true {
		t.Fatalf("%s %s as %v: want a refusal, got %v", name, args, roles, r)
	}
	return toolText(r)
}

// auditLines returns the "mcp write" log lines for tool.
func (w *writeFixture) auditLines(t *testing.T, tool string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(w.logs.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["msg"] == "mcp write" && m["tool"] == tool {
			out = append(out, m)
		}
	}
	return out
}

// Every write tool: no identity and viewer are refused before anything runs.
func TestMCPWrite_RolesRefused(t *testing.T) {
	w := newWriteFixture(t, nil)
	calls := map[string]string{
		"set_week_note":        `{"week":"2026-W42","note":"x"}`,
		"review_anomaly":       `{"week":"2026-W42","state":"acknowledged"}`,
		"refresh_week":         `{"week":"2026-W42"}`,
		"propose_alert_change": `{"policy":"projects/proj-a/alertPolicies/1","change":"disable"}`,
	}
	for name, args := range calls {
		if got := w.refused(t, name, args); got != mcpNoIdentity {
			t.Errorf("%s without identity: %q", name, got)
		}
		if got := w.refused(t, name, args, "viewer"); got != mcpNoAccess {
			t.Errorf("%s as viewer: %q", name, got)
		}
	}
	for _, name := range []string{"refresh_week", "propose_alert_change"} {
		if got := w.refused(t, name, calls[name], "editor"); got != mcpNoAccess {
			t.Errorf("%s as editor (admin only): %q", name, got)
		}
	}
	if a, err := store.GetAnnotation(context.Background(), w.store.DB, isoweek.MustParse("2026-W42")); err == nil {
		t.Fatalf("a refused call wrote a note: %+v", a)
	}
	if w.src.calls != 2 {
		t.Fatalf("a refused call ran BigQuery: %d fetches", w.src.calls)
	}
}

func TestMCPWrite_SetWeekNote(t *testing.T) {
	w := newWriteFixture(t, nil)
	ctx := context.Background()
	sc := w.ok(t, "set_week_note", `{"week":"2026-W42","note":"Load test","asker_slack_id":"U123"}`, "editor")
	if sc["action"] != "created" || sc["note"] != "Load test" || sc["previous_note"] != "" || sc["url"] != "https://cloud0.example.com/#cost" {
		t.Fatalf("create = %v", sc)
	}
	sc = w.ok(t, "set_week_note", `{"week":"2026-W42","note":"Rolled back Friday","append":true}`, "admin")
	if sc["action"] != "updated" || sc["note"] != "Load test\n\nRolled back Friday" || sc["previous_note"] != "Load test" {
		t.Fatalf("append = %v", sc)
	}
	sc = w.ok(t, "set_week_note", `{"week":"2026-W42","note":"Replaced"}`, "editor")
	if a, _ := store.GetAnnotation(ctx, w.store.DB, isoweek.MustParse("2026-W42")); a.Body != "Replaced" || sc["action"] != "updated" {
		t.Fatalf("replace: %+v %v", a, sc)
	}
	sc = w.ok(t, "set_week_note", `{"week":"2026-W42","note":""}`, "editor")
	if _, err := store.GetAnnotation(ctx, w.store.DB, isoweek.MustParse("2026-W42")); !errors.Is(err, store.ErrNotFound) || sc["action"] != "deleted" {
		t.Fatalf("delete: %v %v", err, sc)
	}
	for args, want := range map[string]string{
		`{"week":"2026-W42"}`:                           "note is required",
		`{"note":"x"}`:                                  "week is required",
		`{"week":"2026-W99","note":"x"}`:                "",
		`{"week":"2026-W42","note":7}`:                  "note must be a string",
		`{"week":"2026-W42","note":"x","append":"yes"}`: "append must be true or false",
		`{"week":"2026-W42","note":"  ","append":true}`: "nothing to append",
		`{"week":"2026-W42","note":"` + strings.Repeat("x", store.MaxAnnotationLen+1) + `"}`: "longer than 10,000",
	} {
		if got := w.refused(t, "set_week_note", args, "editor"); !strings.Contains(got, want) {
			t.Errorf("%.60s: %q, want %q", args, got, want)
		}
	}
	lines := w.auditLines(t, "set_week_note")
	if len(lines) < 4 || lines[0]["sub"] != "u_test1" || lines[0]["asker_slack_id"] != "U123" || lines[0]["week"] != "2026-W42" ||
		lines[0]["action"] != "created" || lines[0]["outcome"] != "ok" {
		t.Fatalf("audit = %v", lines)
	}
	if strings.Contains(w.logs.String(), "Rolled back Friday") || strings.Contains(w.logs.String(), w.is.Identity("editor")[:40]) {
		t.Fatal("note text or identity token in the log")
	}
}

func TestMCPWrite_ReviewAnomaly(t *testing.T) {
	w := newWriteFixture(t, nil)
	an := w.ok(t, "get_anomalies", `{"from":"2026-W41","to":"2026-W42"}`, "viewer")
	weeks := an["flagged_weeks"].([]any)
	if len(weeks) != 1 {
		t.Fatalf("fixture: want W42 flagged, got %v", an)
	}
	wk := weeks[0].(map[string]any)
	svcs := wk["flagged_services"].([]any)
	if wk["review"] != nil || len(svcs) == 0 || svcs[0].(map[string]any)["review"] != nil {
		t.Fatalf("open flags = %v", wk)
	}
	svc := svcs[0].(map[string]any)["service"].(string)

	sc := w.ok(t, "review_anomaly", `{"week":"2026-W42","state":"acknowledged","asker_slack_id":"U1"}`, "editor")
	if sc["service"] != nil || sc["review"].(map[string]any)["state"] != "acknowledged" || sc["review"].(map[string]any)["by"] != "ada@smalltech.in" || sc["url"] != "https://cloud0.example.com/#cost" {
		t.Fatalf("week review = %v", sc)
	}
	sc = w.ok(t, "review_anomaly", `{"week":"2026-W42","service":"`+strings.ToUpper(svc)+`","state":"dismissed","reason":"planned"}`, "admin")
	if sc["service"] != svc || sc["review"].(map[string]any)["reason"] != "planned" {
		t.Fatalf("service review = %v", sc)
	}
	wk = w.ok(t, "get_anomalies", `{"from":"2026-W41","to":"2026-W42"}`, "viewer")["flagged_weeks"].([]any)[0].(map[string]any)
	if wk["review"].(map[string]any)["state"] != "acknowledged" {
		t.Fatalf("week review not shown: %v", wk)
	}
	for _, s := range wk["flagged_services"].([]any) {
		s := s.(map[string]any)
		if s["service"] == svc && s["review"].(map[string]any)["state"] != "dismissed" {
			t.Fatalf("service review not shown: %v", s)
		}
	}
	w.ok(t, "review_anomaly", `{"week":"2026-W42","state":"open"}`, "editor")
	wk = w.ok(t, "get_anomalies", `{"from":"2026-W41","to":"2026-W42"}`, "viewer")["flagged_weeks"].([]any)[0].(map[string]any)
	if wk["review"] != nil {
		t.Fatalf("reopened week still reviewed: %v", wk)
	}

	for args, want := range map[string]string{
		`{"week":"2026-W41","state":"dismissed"}`:                                             "not flagged",
		`{"week":"2026-W42","service":"Nope","state":"dismissed"}`:                            "flagged services: ",
		`{"week":"2026-W42","state":"fixed"}`:                                                 "state must be",
		`{"state":"dismissed"}`:                                                               "week is required",
		`{"week":"2026-W42","state":"dismissed","scope":"nope"}`:                              "",
		`{"week":"2026-W42","state":"dismissed","reason":"` + strings.Repeat("r", 501) + `"}`: "reason is longer",
	} {
		if got := w.refused(t, "review_anomaly", args, "editor"); !strings.Contains(got, want) {
			t.Errorf("%.60s: %q, want %q", args, got, want)
		}
	}
	if l := w.auditLines(t, "review_anomaly"); len(l) == 0 || l[0]["sub"] != "u_test1" || l[0]["state"] != "acknowledged" || l[0]["week"] != "2026-W42" {
		t.Fatalf("audit = %v", l)
	}
}

func TestMCPWrite_RefreshWeek(t *testing.T) {
	w := newWriteFixture(t, nil)
	// The fixture's own refreshes just ran: the cooldown refuses.
	if got := w.refused(t, "refresh_week", `{"week":"2026-W42"}`, "admin"); !strings.Contains(got, "at most once every 15 minutes") || !strings.Contains(got, "Try again after") {
		t.Fatalf("cooldown: %q", got)
	}
	if w.src.calls != 2 {
		t.Fatalf("cooldown still fetched: %d", w.src.calls)
	}
	*w.now = w.now.Add(16 * time.Minute)
	sc := w.ok(t, "refresh_week", `{"week":"2026-W42","asker_slack_id":"U9"}`, "admin")
	if sc["week"] != "2026-W42" || sc["status"] != "ok" || sc["run_id"] == nil || len(sc["snapshots"].([]any)) != 1 ||
		!strings.Contains(sc["rate_limit"].(string), "15 minutes") || sc["next_refresh_allowed_at"] == nil || sc["url"] != "https://cloud0.example.com/#cost" {
		t.Fatalf("refresh = %v", sc)
	}
	if w.src.calls != 3 {
		t.Fatalf("fetches = %d, want 3", w.src.calls)
	}
	if got := w.refused(t, "refresh_week", `{}`, "admin"); !strings.Contains(got, "Not refreshed") {
		t.Fatalf("second refresh: %q", got)
	}
	*w.now = w.now.Add(16 * time.Minute)
	if got := w.refused(t, "refresh_week", `{"week":"2030-W01"}`, "admin"); got == "" {
		t.Fatal("future week accepted")
	}
	if got := w.refused(t, "refresh_week", `{"week":"W42"}`, "admin"); got == "" {
		t.Fatal("bad week accepted")
	}
	l := w.auditLines(t, "refresh_week")
	var ok map[string]any
	for _, x := range l {
		if x["outcome"] == "ok" {
			ok = x
		}
	}
	if ok == nil || ok["run_id"] == nil || ok["asker_slack_id"] != "U9" || ok["sub"] != "u_test1" || ok["role"] != "admin" {
		t.Fatalf("audit = %v", l)
	}
}

// alertEngine is a fake alerting engine whose policy is enabled or not.
type alertEngine struct {
	fakeEngine
	enabled bool
}

func (e *alertEngine) Preview(ctx context.Context, req alerting.PreviewRequest) (alerting.Preview, error) {
	p, err := e.fakeEngine.Preview(ctx, req)
	cur, _ := json.Marshal(map[string]any{"name": req.Target, "displayName": "API 5xx", "enabled": e.enabled})
	p.Current = cur
	return p, err
}

func (e *alertEngine) Apply(ctx context.Context, req alerting.ApplyRequest) (alerting.ApplyResult, error) {
	res, err := e.fakeEngine.Apply(ctx, req)
	res.Files = []alerting.IaCFile{{Path: "alerting/proj-a/api_5xx.tf", Action: "update", Content: "secret-ish content"}}
	return res, err
}

func TestMCPWrite_ProposeAlertChange(t *testing.T) {
	eng := &alertEngine{enabled: true}
	w := newWriteFixture(t, &AlertsDeps{Writable: true, Engine: eng})
	sc := w.ok(t, "propose_alert_change", `{"policy":"projects/proj-a/alertPolicies/123","change":"disable","asker_slack_id":"U7"}`, "admin")
	if sc["pr_url"] != "https://github.com/acme/infra/pull/7" || sc["change"] != "disable" || sc["display_name"] != "API 5xx" ||
		sc["url"] != "https://cloud0.example.com/#alerts" || sc["files"].([]any)[0] != "alerting/proj-a/api_5xx.tf" {
		t.Fatalf("propose = %v", sc)
	}
	if eng.prevReq.Kind != "policy" || eng.prevReq.Action != "disable" || eng.prevReq.Target != "projects/proj-a/alertPolicies/123" || eng.applyReq.PreviewToken != "pv_abc" {
		t.Fatalf("engine got %+v / %+v", eng.prevReq, eng.applyReq)
	}
	calls := eng.calls
	if got := w.refused(t, "propose_alert_change", `{"policy":"projects/proj-a/alertPolicies/123","change":"enable"}`, "admin"); !strings.Contains(got, "already enabled") {
		t.Fatalf("no-op: %q", got)
	}
	if eng.calls != calls+1 { // preview only, no apply
		t.Fatalf("no-op opened a PR: calls %d -> %d", calls, eng.calls)
	}
	for args, want := range map[string]string{
		`{"policy":"123","change":"disable"}`:                                  "full alert policy name",
		`{"policy":"projects/proj-a/alertPolicies/1","change":"delete"}`:       "enable or disable",
		`{"change":"disable"}`:                                                 "full alert policy name",
		`{"policy":"projects/proj-a/alertPolicies/1/../x","change":"disable"}`: "full alert policy name",
	} {
		if got := w.refused(t, "propose_alert_change", args, "admin"); !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", args, got, want)
		}
	}
	eng.prevErr = alerting.ErrReadOnly
	if got := w.refused(t, "propose_alert_change", `{"policy":"projects/proj-a/alertPolicies/9","change":"disable"}`, "admin"); got == "" || strings.Contains(got, "internal") {
		t.Fatalf("unmanaged: %q", got)
	}
	l := w.auditLines(t, "propose_alert_change")
	if len(l) == 0 || l[0]["pr_number"] != float64(7) || l[0]["policy"] != "projects/proj-a/alertPolicies/123" || l[0]["asker_slack_id"] != "U7" {
		t.Fatalf("audit = %v", l)
	}
}

func TestMCPWrite_ProposeAlertChangeNotConfigured(t *testing.T) {
	for name, deps := range map[string]*AlertsDeps{"no alerts": nil, "read only": {Writable: false, Engine: &alertEngine{}}} {
		w := newWriteFixture(t, deps)
		if got := w.refused(t, "propose_alert_change", `{"policy":"projects/proj-a/alertPolicies/1","change":"disable"}`, "admin"); !strings.Contains(got, "not") {
			t.Errorf("%s: %q", name, got)
		}
	}
}
