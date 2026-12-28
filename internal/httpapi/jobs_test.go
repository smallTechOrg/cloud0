package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/oidc/oidctest"
	"github.com/smallTechOrg/cloud0/internal/spendcheck"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

const (
	jobsAud     = "https://cloud0.example/api/jobs/spend-check"
	jobsInvoker = "scheduler@proj.iam.gserviceaccount.com"
)

var jobsNow = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

type fakeSpend struct {
	costs  []spendcheck.DailyCost
	err    error
	called int
}

func (f *fakeSpend) DailyCosts(context.Context, time.Time, time.Time, []string) ([]spendcheck.DailyCost, error) {
	f.called++
	return f.costs, f.err
}

func jobsConfig(t *testing.T, audience, invokers string) config.Config {
	t.Helper()
	cfg, err := config.Load(func(k string) string {
		return map[string]string{
			"CLOUD0_GCP_PROJECTS":         "project-a",
			"CLOUD0_BILLING_EXPORT_TABLE": "my-project.my_dataset.my_table",
			"CLOUD0_BIGQUERY_PROJECT":     "my-project",
			"CLOUD0_SETTLE_HOURS":         "0",
			"CLOUD0_ZER0_ISSUER":          "https://zer0.test",
			"CLOUD0_ZER0_TENANT":          zer0test.Tenant,
			"CLOUD0_ZER0_CLIENT_ID":       zer0test.ClientID,
			"CLOUD0_ZER0_CLIENT_SECRET":   zer0test.ClientSecret,
			"CLOUD0_PUBLIC_URL":           webPublicURL,
			"CLOUD0_JOBS_AUDIENCE":        audience,
			"CLOUD0_JOBS_INVOKERS":        invokers,
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type jobsEnv struct {
	h      http.Handler
	is     *oidctest.Issuer
	stdout *bytes.Buffer
	fetch  *fakeSpend
}

func newJobsEnv(t *testing.T, cfg config.Config, withFetcher bool) *jobsEnv {
	t.Helper()
	is := oidctest.New()
	t.Cleanup(is.Close)
	v := oidc.NewGoogle(cfg.JobsAudiences...)
	v.JWKSURL = is.URL()
	v.Now = func() time.Time { return jobsNow }
	env := &jobsEnv{is: is, stdout: &bytes.Buffer{}, fetch: &fakeSpend{}}
	jd := &JobsDeps{Verifier: v, Stdout: env.stdout}
	if withFetcher {
		jd.Fetcher = env.fetch
	}
	env.h = NewHandler(Deps{
		Config: cfg, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return jobsNow }, Jobs: jd,
		UI: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	return env
}

func (e *jobsEnv) token(mod func(map[string]any)) string {
	c := map[string]any{
		"iss": "https://accounts.google.com", "aud": jobsAud, "sub": "1",
		"email": jobsInvoker, "email_verified": true,
		"iat": jobsNow.Add(-time.Minute).Unix(), "exp": jobsNow.Add(time.Hour).Unix(),
	}
	if mod != nil {
		mod(c)
	}
	return e.is.Sign(c, nil, "")
}

func (e *jobsEnv) post(token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/jobs/spend-check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestSpendCheck_NotConfigured(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, "", ""), true)
	rec := env.post(env.token(nil), "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	e := errorCode(t, rec)
	if e.Code != "jobs_not_configured" || e.Hint == nil || !strings.Contains(*e.Hint, "CLOUD0_JOBS_AUDIENCE") || !strings.Contains(*e.Hint, "CLOUD0_JOBS_INVOKERS") {
		t.Errorf("error = %+v", e)
	}
}

func TestSpendCheck_Auth(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, "other@x.iam.gserviceaccount.com, "+strings.ToUpper(jobsInvoker)), true)
	cases := map[string]string{
		"missing bearer":   "",
		"wrong audience":   env.token(func(m map[string]any) { m["aud"] = "https://evil.example" }),
		"wrong issuer":     env.token(func(m map[string]any) { m["iss"] = "https://evil.example" }),
		"expired":          env.token(func(m map[string]any) { m["exp"] = jobsNow.Add(-5 * time.Minute).Unix() }),
		"unknown email":    env.token(func(m map[string]any) { m["email"] = "intruder@x.iam.gserviceaccount.com" }),
		"unverified email": env.token(func(m map[string]any) { m["email_verified"] = false }),
		"bad signature":    env.token(nil)[:len(env.token(nil))-4] + "AAAA",
		"other secret":     "placeholder-password",
	}
	for name, tok := range cases {
		rec := env.post(tok, "")
		if rec.Code != http.StatusUnauthorized || errorCode(t, rec).Code != "unauthorized" {
			t.Errorf("%s: status %d %s", name, rec.Code, rec.Body)
		}
	}
	// HTTP Basic auth does not open the job endpoint.
	req := httptest.NewRequest(http.MethodPost, "/api/jobs/spend-check", nil)
	req.SetBasicAuth("", "placeholder-password")
	rec := httptest.NewRecorder()
	env.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("basic auth: %d", rec.Code)
	}
	if env.fetch.called != 0 {
		t.Errorf("BigQuery called %d times for rejected requests", env.fetch.called)
	}
	// The valid token passes (case-insensitive invoker match) without the password.
	if rec := env.post(env.token(nil), ""); rec.Code != http.StatusOK {
		t.Errorf("valid token: %d %s", rec.Code, rec.Body)
	}
}

func TestSpendCheck_FindingsAndLogLines(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	env.fetch.costs = []spendcheck.DailyCost{
		{Date: d("2026-11-28"), Project: "project-a", Service: "Cloud Run", Net: 100},
		{Date: d("2026-11-29"), Project: "project-a", Service: "Cloud Run", Net: 300},
	}
	rec := env.post(env.token(nil), `{"threshold_pct": 50, "min_amount": 100, "periods": ["day"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var res spendcheck.Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	// Cloud Run and the project total both rose 200 %.
	if len(res.Findings) != 2 || res.ThresholdPct != 50 || res.MinAmount != 100 || len(res.Periods) != 1 || res.Checked != 2 {
		t.Fatalf("result = %+v", res)
	}
	// One alert line for both day-on-day findings (no store: nothing to dedupe with, so both alert).
	lines := strings.Split(strings.TrimSpace(env.stdout.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("stdout = %q", env.stdout.String())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil || m["severity"] != "WARNING" || m["cloud0_event"] != "cloud0_alert" ||
		m["kind"] != "spend_day" || m["count"] != 2.0 || !strings.HasPrefix(m["message"].(string), "Spend up day-on-day (2): ") {
		t.Errorf("log line = %s", lines[0])
	}
	if items, _ := m["items"].([]any); len(items) != 2 {
		t.Errorf("items = %v", m["items"])
	}
}

func TestSpendCheck_AlertsOncePerWindow(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	st := ftStore(t)
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC) // settle 0 h: November up to 11-28 is compared
	build := func() {
		env.h = NewHandler(Deps{
			Config: jobsConfig(t, jobsAud, jobsInvoker), Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Now: func() time.Time { return now }, Jobs: &JobsDeps{Verifier: func() *oidc.Verifier {
				v := oidc.NewGoogle(jobsAud)
				v.JWKSURL = env.is.URL()
				v.Now = func() time.Time { return jobsNow }
				return v
			}(), Fetcher: env.fetch, Stdout: env.stdout},
			UI: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
		})
	}
	build()
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	env.fetch.costs = nil
	for i := 1; i <= 30; i++ { // October: 10 a day; November: 30 a day of Secret Manager.
		env.fetch.costs = append(env.fetch.costs,
			spendcheck.DailyCost{Date: d(fmt.Sprintf("2026-10-%02d", i)), Project: "project-a", Service: "Secret Manager", Net: 10},
			spendcheck.DailyCost{Date: d(fmt.Sprintf("2026-11-%02d", i)), Project: "project-a", Service: "Secret Manager", Net: 30})
	}
	run := func() ([]map[string]any, spendCheckResponse) {
		t.Helper()
		env.stdout.Reset()
		rec := env.post(env.token(nil), `{"threshold_pct": 20, "min_amount": 100, "min_increase": {"month": 300}, "periods": ["month"], "limits": false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d %s", rec.Code, rec.Body)
		}
		var res spendCheckResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		var out []map[string]any
		for _, l := range strings.Split(strings.TrimSpace(env.stdout.String()), "\n") {
			if l == "" {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(l), &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		return out, res
	}
	// 28 days: 840 vs 280 (+560) for the service and the total.
	lines, res := run()
	if len(lines) != 1 || lines[0]["kind"] != "spend_month" || lines[0]["count"] != 2.0 || len(res.Alerts) != 1 || res.MinIncrease["month"] != 300 {
		t.Fatalf("first run: lines %v alerts %+v", lines, res.Alerts)
	}
	for _, f := range res.Findings {
		if !f.Alerted {
			t.Errorf("finding not alerted on its first run: %+v", f)
		}
	}
	// The next day the month-to-date rise is still there: found, not alerted again.
	now = now.Add(24 * time.Hour)
	lines, res = run()
	if len(lines) != 0 || len(res.Findings) != 2 || res.Findings[0].Alerted || len(res.Alerts) != 0 {
		t.Fatalf("second run: lines %v findings %+v", lines, res.Findings)
	}
	// A new month is a new window.
	for i := 1; i <= 5; i++ {
		env.fetch.costs = append(env.fetch.costs, spendcheck.DailyCost{Date: d(fmt.Sprintf("2026-12-%02d", i)), Project: "project-a", Service: "Secret Manager", Net: 200})
	}
	now = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) // December 1-6: 1,000 vs 180
	lines, _ = run()
	if len(lines) != 1 || lines[0]["count"] != 2.0 {
		t.Fatalf("new month: lines %v", lines)
	}
}

func TestSpendCheck_BodyValidation(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	for _, body := range []string{
		`{"threshold_pct": 0}`, `{"threshold_pct": -5}`, `{"threshold_pct": 20000}`,
		`{"min_amount": -1}`, `{"periods": ["year"]}`, `{"periods": []}`,
		`{"min_increase": {"year": 1}}`, `{"min_increase": {"day": -1}}`, `{"min_increase": 100}`,
		`{"unknown": 1}`, `{"threshold_pct": 20} {}`, `not json`,
		`{"periods": ["` + strings.Repeat("x", 70<<10) + `"]}`,
	} {
		rec := env.post(env.token(nil), body)
		if rec.Code != http.StatusBadRequest || errorCode(t, rec).Code != "invalid_request" {
			t.Errorf("body %.40q: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := env.post(env.token(nil), `{"periods": ["week", "week"]}`); rec.Code != http.StatusOK {
		t.Errorf("duplicate periods: %d", rec.Code)
	}
}

func TestSpendCheck_BigQueryUnavailableAndFailing(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), false)
	rec := env.post(env.token(nil), "")
	if rec.Code != http.StatusServiceUnavailable || errorCode(t, rec).Code != "bigquery_unavailable" {
		t.Errorf("nil fetcher: %d %s", rec.Code, rec.Body)
	}
	env = newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	env.fetch.err = errors.New("boom")
	if rec := env.post(env.token(nil), ""); rec.Code != http.StatusBadGateway {
		t.Errorf("failing fetcher: %d %s", rec.Code, rec.Body)
	}
}

func TestJobsRouting(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/api/jobs/spend-check", http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/jobs/nope", http.StatusNotFound},
		{http.MethodGet, "/api/v1/health", http.StatusUnauthorized}, // the rest stays behind Zer0 sign-in
	} {
		rec := httptest.NewRecorder()
		env.h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}
	if !isJobPath("/api/jobs/spend-check") || isJobPath("/api/jobs/../v1/cost/table") || isJobPath("/api/jobsx") {
		t.Error("isJobPath")
	}
}

func TestSpendCheck_StoresTheRunForTheSummary(t *testing.T) {
	env := newJobsEnv(t, jobsConfig(t, jobsAud, jobsInvoker), true)
	st, err := store.Open(context.Background(), testenv.TempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	env.h = NewHandler(Deps{
		Config: jobsConfig(t, jobsAud, jobsInvoker), Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return jobsNow }, Jobs: &JobsDeps{Verifier: func() *oidc.Verifier {
			v := oidc.NewGoogle(jobsAud)
			v.JWKSURL = env.is.URL()
			v.Now = func() time.Time { return jobsNow }
			return v
		}(), Fetcher: env.fetch, Stdout: env.stdout},
		UI: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	d := func(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }
	env.fetch.costs = []spendcheck.DailyCost{
		{Date: d("2026-11-28"), Project: "project-a", Service: "Cloud Run", Net: 100},
		{Date: d("2026-11-29"), Project: "project-a", Service: "Cloud Run", Net: 300},
	}
	if rec := env.post(env.token(nil), `{"threshold_pct": 50, "periods": ["day"]}`); rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	run, err := store.LatestSpendCheckRun(context.Background(), st.DB)
	if err != nil {
		t.Fatal(err)
	}
	var fs []spendcheck.Finding
	if err := json.Unmarshal(run.Findings, &fs); err != nil || len(fs) != 2 || run.FindingCount != 2 || run.Caller != jobsInvoker || !run.RanAt.Equal(jobsNow) || run.ThresholdPct != 50 {
		t.Fatalf("stored run = %+v findings %+v err %v", run, fs, err)
	}
}
