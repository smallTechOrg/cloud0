package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/alerting"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// swSnoozes is an in-memory snooze writer.
type swSnoozes struct {
	created []alerting.SnoozeDraft
	ended   []string
	err     error
}

func (f *swSnoozes) List(context.Context, string) ([]alerting.Snooze, error) {
	return []alerting.Snooze{}, nil
}

func (f *swSnoozes) Create(_ context.Context, d alerting.SnoozeDraft) (alerting.Snooze, error) {
	if f.err != nil {
		return alerting.Snooze{}, f.err
	}
	f.created = append(f.created, d)
	return alerting.Snooze{Name: "projects/" + d.Project + "/snoozes/s1", Project: d.Project, DisplayName: d.DisplayName,
		PolicyNames: d.PolicyNames, StartTime: rdNow, EndTime: rdNow.Add(time.Duration(d.DurationSeconds) * time.Second), State: "active"}, nil
}

func (f *swSnoozes) End(_ context.Context, name string, now time.Time) (alerting.Snooze, error) {
	if f.err != nil {
		return alerting.Snooze{}, f.err
	}
	f.ended = append(f.ended, name)
	return alerting.Snooze{Name: name, Project: "proj-a", DisplayName: "x", PolicyNames: []string{polA1},
		StartTime: rdNow.Add(-time.Hour), EndTime: now, State: "expired"}, nil
}

// snoozeServer serves with one configured project (proj-a), a store and the fake writer.
func snoozeServer(t *testing.T, sz *swSnoozes, writable bool, eng alerting.Engine) (*httptest.Server, *rdEnv) {
	t.Helper()
	e := newRDEnv(t, false)
	s := e.withDeps(t, func(d *Deps) {
		d.Alerts = &AlertsDeps{Snoozes: sz, SnoozeWritable: writable, Engine: eng}
	})
	return s, e
}

func asPrincipal(t *testing.T, p *principal) {
	t.Helper()
	saved := testPrincipal
	testPrincipal = p
	t.Cleanup(func() { testPrincipal = saved })
}

func snoozePost(t *testing.T, base, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, base+"/api/v1"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("non-JSON body %q", raw)
	}
	return res.StatusCode, m
}

func snoozeHistory(t *testing.T, e *rdEnv) []store.ChangeEntry {
	t.Helper()
	list, err := store.ListChanges(context.Background(), e.store.DB, store.ChangeFilter{Kind: alerting.TargetSnooze}, 10)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestSnoozeCreate_WritesAndRecordsActor(t *testing.T) {
	asPrincipal(t, &principal{Method: "zer0", Sub: "sub-1", Email: "ops@example.com", Role: zer0.RoleEditor})
	sz := &swSnoozes{}
	s, e := snoozeServer(t, sz, true, nil)
	st, m := snoozePost(t, s.URL, "/alerts/snoozes",
		`{"policy_names":["`+polA1+`","`+polA1+`"],"duration_seconds":3600,"display_name":" cloud0: CPU ","reason":"deploy in progress"}`)
	if st != 200 {
		t.Fatalf("status %d: %v", st, m)
	}
	if len(sz.created) != 1 {
		t.Fatalf("created %v", sz.created)
	}
	d := sz.created[0]
	if d.Project != "proj-a" || d.DisplayName != "cloud0: CPU" || d.DurationSeconds != 3600 || len(d.PolicyNames) != 1 || d.PolicyNames[0] != polA1 {
		t.Fatalf("draft %+v", d)
	}
	sn, _ := m["snooze"].(map[string]any)
	if sn["name"] != "projects/proj-a/snoozes/s1" || m["change_history_id"].(float64) < 1 {
		t.Fatalf("body %v", m)
	}
	h := snoozeHistory(t, e)
	if len(h) != 1 || h[0].Actor != "ops@example.com" || h[0].Action != "create" || h[0].Target != "projects/proj-a/snoozes/s1" {
		t.Fatalf("history %+v", h)
	}
	after := string(h[0].After)
	for _, want := range []string{`"reason":"deploy in progress"`, `"duration_seconds":3600`, polA1} {
		if !strings.Contains(after, want) {
			t.Errorf("history after %s lacks %s", after, want)
		}
	}
}

func TestSnoozeCreate_DefaultDisplayNameAndUnknownActor(t *testing.T) {
	asPrincipal(t, &principal{Method: "zer0", Role: zer0.RoleEditor})
	sz := &swSnoozes{}
	s, e := snoozeServer(t, sz, true, nil)
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":300}`); st != 200 {
		t.Fatalf("status %d: %v", st, m)
	}
	if sz.created[0].DisplayName != defaultSnoozeDisplay {
		t.Fatalf("display name %q", sz.created[0].DisplayName)
	}
	if h := snoozeHistory(t, e); h[0].Actor != "unknown" {
		t.Fatalf("actor %q", h[0].Actor)
	}
}

func TestSnoozeCreate_Validation(t *testing.T) {
	sz := &swSnoozes{}
	s, _ := snoozeServer(t, sz, true, nil)
	long := strings.Repeat("x", 501)
	cases := map[string]string{
		"no policies":       `{"policy_names":[],"duration_seconds":3600}`,
		"bad name":          `{"policy_names":["alertPolicies/1"],"duration_seconds":3600}`,
		"other project":     `{"policy_names":["projects/proj-z/alertPolicies/1"],"duration_seconds":3600}`,
		"too short":         `{"policy_names":["` + polA1 + `"],"duration_seconds":299}`,
		"too long":          `{"policy_names":["` + polA1 + `"],"duration_seconds":2592001}`,
		"long reason":       `{"policy_names":["` + polA1 + `"],"duration_seconds":3600,"reason":"` + long + `"}`,
		"long display name": `{"policy_names":["` + polA1 + `"],"duration_seconds":3600,"display_name":"` + long[:101] + `"}`,
	}
	for name, body := range cases {
		st, m := snoozePost(t, s.URL, "/alerts/snoozes", body)
		if st != 400 || rtErrCode(m) != "invalid_params" {
			t.Errorf("%s: %d %v", name, st, m)
		}
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = fmt.Sprintf(`"projects/proj-a/alertPolicies/%d"`, i)
	}
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":[`+strings.Join(many, ",")+`],"duration_seconds":3600}`); st != 400 {
		t.Errorf("17 policies: %d %v", st, m)
	}
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":3600,"bogus":1}`); st != 400 || rtErrCode(m) != "invalid_request" {
		t.Errorf("unknown field: %d %v", st, m)
	}
	if len(sz.created) != 0 {
		t.Fatalf("invalid requests reached GCP: %v", sz.created)
	}
}

func TestSnoozeCreate_PermissionDeniedNamesSnoozeEditor(t *testing.T) {
	sz := &swSnoozes{err: fmt.Errorf("%w: grant roles/monitoring.snoozeEditor to the service account on proj-a: denied", alerting.ErrPermissionDenied)}
	s, e := snoozeServer(t, sz, true, nil)
	st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":3600}`)
	if st != 403 || rtErrCode(m) != "permission_denied" {
		t.Fatalf("%d %v", st, m)
	}
	body, _ := json.Marshal(m)
	if !strings.Contains(string(body), "roles/monitoring.snoozeEditor") || strings.Contains(string(body), "monitoring.viewer") {
		t.Fatalf("message/hint should name the snooze editor role: %s", body)
	}
	if len(snoozeHistory(t, e)) != 0 {
		t.Fatal("a failed snooze was recorded")
	}
}

func TestSnoozeWrites_NotWritable(t *testing.T) {
	s, _ := snoozeServer(t, &swSnoozes{}, false, nil)
	st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":3600}`)
	if st != 503 || rtErrCode(m) != "alerts_not_configured" {
		t.Fatalf("%d %v", st, m)
	}
	// The client's own ErrNotConfigured maps the same way.
	s2, _ := snoozeServer(t, &swSnoozes{err: alerting.ErrNotConfigured}, true, nil)
	if st, m := snoozePost(t, s2.URL, "/alerts/snoozes/proj-a/s1/end", ""); st != 503 || rtErrCode(m) != "alerts_not_configured" {
		t.Fatalf("%d %v", st, m)
	}
}

func TestSnoozeEnd_EndsAndRecords(t *testing.T) {
	asPrincipal(t, &principal{Method: "zer0", Email: "ops@example.com", Role: zer0.RoleEditor})
	sz := &swSnoozes{}
	s, e := snoozeServer(t, sz, true, nil)
	st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-a/s1/end", `{"reason":"fixed"}`)
	if st != 200 {
		t.Fatalf("%d %v", st, m)
	}
	if len(sz.ended) != 1 || sz.ended[0] != "projects/proj-a/snoozes/s1" {
		t.Fatalf("ended %v", sz.ended)
	}
	h := snoozeHistory(t, e)
	if len(h) != 1 || h[0].Action != "end" || h[0].Actor != "ops@example.com" || !strings.Contains(string(h[0].After), `"reason":"fixed"`) {
		t.Fatalf("history %+v", h)
	}
	// An empty body is fine too.
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-a/s2/end", ""); st != 200 {
		t.Fatalf("empty body: %d %v", st, m)
	}
}

func TestSnoozeEnd_Validation(t *testing.T) {
	sz := &swSnoozes{}
	s, _ := snoozeServer(t, sz, true, nil)
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-z/s1/end", ""); st != 404 {
		t.Errorf("unconfigured project: %d %v", st, m)
	}
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-a/bad.id/end", ""); st != 400 {
		t.Errorf("bad id: %d %v", st, m)
	}
	sz.err = fmt.Errorf("%w: snooze projects/proj-a/snoozes/s1 has already ended", alerting.ErrInvalidParams)
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-a/s1/end", ""); st != 400 || rtErrCode(m) != "invalid_params" {
		t.Errorf("expired: %d %v", st, m)
	}
	if len(sz.ended) != 0 {
		t.Fatalf("ended %v", sz.ended)
	}
}

func TestSnoozeWrites_AuthRequired(t *testing.T) {
	sz := &swSnoozes{}
	s, _ := snoozeServer(t, sz, true, nil)
	asPrincipal(t, nil)
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":3600}`); st != 401 {
		t.Errorf("signed out create: %d %v", st, m)
	}
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes/proj-a/s1/end", ""); st != 401 {
		t.Errorf("signed out end: %d %v", st, m)
	}
	asPrincipal(t, &principal{Method: "zer0", Email: "v@example.com", Role: zer0.RoleViewer})
	if st, m := snoozePost(t, s.URL, "/alerts/snoozes", `{"policy_names":["`+polA1+`"],"duration_seconds":3600}`); st != 403 || rtErrCode(m) != "forbidden" {
		t.Errorf("viewer create: %d %v", st, m)
	}
	if len(sz.created)+len(sz.ended) != 0 {
		t.Fatal("unauthorised request reached GCP")
	}
}

// Preview/apply still refuses snoozes and channels (they never become pull
// requests); the message points at the direct snooze endpoints.
func TestSnoozePreviewStillReadOnly(t *testing.T) {
	eng := alerting.NewEngine(alerting.EngineDeps{Builder: alerting.NewBuilder()})
	s, _ := snoozeServer(t, &swSnoozes{}, true, eng)
	st, m := snoozePost(t, s.URL, "/alerts/preview", `{"kind":"snooze","action":"create","project":"proj-a","params":{"project":"proj-a"}}`)
	if st != 409 || rtErrCode(m) != "read_only" {
		t.Fatalf("snooze preview: %d %v", st, m)
	}
	if b, _ := json.Marshal(m); !strings.Contains(string(b), "/api/v1/alerts/snoozes") {
		t.Fatalf("message should point at the snooze endpoints: %s", b)
	}
	st, m = snoozePost(t, s.URL, "/alerts/preview", `{"kind":"channel","action":"create","project":"proj-a","params":{"project":"proj-a"}}`)
	if st != 409 || rtErrCode(m) != "read_only" {
		t.Fatalf("channel preview: %d %v", st, m)
	}
}
