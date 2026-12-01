package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/billing"
	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/oidc/oidctest"
	"github.com/smallTechOrg/cloud0/internal/refresh"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

const jobsRefreshAud = "https://cloud0.example/api/jobs/refresh"

type jobRefreshEnv struct {
	h   http.Handler
	is  *oidctest.Issuer
	src *fakeSource
	st  *store.Store
}

// newJobRefreshEnv: jobsNow is Monday 2026-11-30 (2026-W49), settle 0 h.
func newJobRefreshEnv(t *testing.T, cfg config.Config) *jobRefreshEnv {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, testenv.TempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	is := oidctest.New()
	t.Cleanup(is.Close)
	v := oidc.NewGoogle(cfg.JobsAudiences...)
	v.JWKSURL = is.URL()
	v.Now = func() time.Time { return jobsNow }
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	src := &fakeSource{rows: []billing.Row{
		fakeRow("2026-W48", "project-a", "Compute Engine", "N1 Core", strp("projects/1/instances/vm-a"), 70, 0),
		fakeRow("2026-W49", "project-a", "Compute Engine", "N1 Core", strp("projects/1/instances/vm-a"), 10, 0),
	}}
	clock := func() time.Time { return jobsNow }
	runner := &refresh.Runner{Store: st, Source: src, Logger: logger, FirstWeek: cfg.FirstWeek, Now: clock}
	h := NewHandler(Deps{
		Config: cfg, Store: st, Logger: logger, Now: clock, Refresh: runner,
		Jobs: &JobsDeps{Verifier: v, Stdout: io.Discard},
		UI:   http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }),
	})
	return &jobRefreshEnv{h: h, is: is, src: src, st: st}
}

func (e *jobRefreshEnv) token(aud string) string {
	return e.is.Sign(map[string]any{
		"iss": "https://accounts.google.com", "aud": aud, "sub": "1",
		"email": jobsInvoker, "email_verified": true,
		"iat": jobsNow.Add(-time.Minute).Unix(), "exp": jobsNow.Add(time.Hour).Unix(),
	}, nil, "")
}

func (e *jobRefreshEnv) do(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token == "session" {
		req.AddCookie(sessionCookieAt(jobsNow, zer0.RoleAdmin))
	} else if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func TestJobRefresh_RefreshesCurrentAndPreviousWeekAndMonth(t *testing.T) {
	env := newJobRefreshEnv(t, jobsConfig(t, jobsAud+", "+jobsRefreshAud, jobsInvoker))
	rec := env.do(http.MethodPost, "/api/jobs/refresh", env.token(jobsRefreshAud), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var got jobRefreshResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := [][2]string{{"week", "2026-W49"}, {"week", "2026-W48"}, {"month", "2026-11"}}
	if len(got.Refreshed) != len(want) {
		t.Fatalf("refreshed = %+v", got.Refreshed)
	}
	for i, s := range got.Refreshed {
		if s.Mode != want[i][0] || s.Period != want[i][1] || s.RunID == nil || s.Status == "skipped" || s.Status == "failed" {
			t.Errorf("step %d = %+v", i, s)
		}
	}
	if got.Refreshed[0].Snapshots != 1 || got.Refreshed[1].Snapshots != 1 {
		t.Errorf("week snapshots: %+v", got.Refreshed)
	}
	// Both weeks now have a stored snapshot, as after two dashboard refreshes.
	latest, err := store.LatestPerWeek(context.Background(), env.st.DB, isoweek.MustParse("2026-W48"), isoweek.MustParse("2026-W49"))
	if err != nil || len(latest) != 2 {
		t.Errorf("latest snapshots: %v %v", latest, err)
	}
	// The same deployment still accepts the spend-check audience (comma list).
	if rec := env.do(http.MethodPost, "/api/jobs/refresh", env.token(jobsAud), ""); rec.Code != http.StatusOK {
		t.Errorf("spend-check audience: %d %s", rec.Code, rec.Body)
	}
}

func TestJobRefresh_AuthAndBody(t *testing.T) {
	off := newJobRefreshEnv(t, jobsConfig(t, "", ""))
	if rec := off.do(http.MethodPost, "/api/jobs/refresh", off.token(jobsRefreshAud), ""); rec.Code != http.StatusServiceUnavailable || errorCode(t, rec).Code != "jobs_not_configured" {
		t.Fatalf("not configured: %d %s", rec.Code, rec.Body)
	}
	env := newJobRefreshEnv(t, jobsConfig(t, jobsRefreshAud, jobsInvoker))
	for name, tok := range map[string]string{"missing": "", "wrong audience": env.token("https://evil.example"), "other secret": "placeholder-password"} {
		if rec := env.do(http.MethodPost, "/api/jobs/refresh", tok, ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if rec := env.do(http.MethodPost, "/api/jobs/refresh", env.token(jobsRefreshAud), `{"mode":"all"}`); rec.Code != http.StatusBadRequest || errorCode(t, rec).Code != "invalid_request" {
		t.Errorf("unknown field: %d %s", rec.Code, rec.Body)
	}
	if rec := env.do(http.MethodGet, "/api/jobs/refresh", env.token(jobsRefreshAud), ""); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d %s", rec.Code, rec.Body)
	}
	if env.src.calls != 0 {
		t.Fatalf("rejected requests must not refresh: %d fetches", env.src.calls)
	}
	if rec := env.do(http.MethodPost, "/api/jobs/refresh", env.token(jobsRefreshAud), `{}`); rec.Code != http.StatusOK {
		t.Errorf("{}: %d %s", rec.Code, rec.Body)
	}
}

func TestJobRefresh_BusyIs409(t *testing.T) {
	env := newJobRefreshEnv(t, jobsConfig(t, jobsRefreshAud, jobsInvoker))
	env.src.block, env.src.entered = make(chan struct{}), make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// a dashboard refresh holding the lock
		if rec := env.do(http.MethodPost, "/api/v1/refresh", "session", `{"mode":"week","week":"2026-W49"}`); rec.Code != http.StatusOK {
			t.Errorf("dashboard refresh: %d %s", rec.Code, rec.Body)
		}
	}()
	<-env.src.entered
	rec := env.do(http.MethodPost, "/api/jobs/refresh", env.token(jobsRefreshAud), "")
	close(env.src.block)
	<-done
	if rec.Code != http.StatusConflict || errorCode(t, rec).Code != "refresh_in_progress" {
		t.Fatalf("busy: %d %s", rec.Code, rec.Body)
	}
}

func TestJobRefreshPlan(t *testing.T) {
	first := isoweek.MustParse("2026-W18")
	str := func(rs []refresh.Request) string {
		var p []string
		for _, r := range rs {
			if r.Mode == refresh.ModeMonth {
				p = append(p, "m:"+r.Month.String())
			} else {
				p = append(p, "w:"+r.Week.String())
			}
		}
		return strings.Join(p, ",")
	}
	cases := []struct {
		name   string
		now    time.Time
		first  isoweek.Week
		settle time.Duration
		want   string
	}{
		{"mid month", time.Date(2026, 11, 18, 6, 0, 0, 0, time.UTC), first, 48 * time.Hour, "w:2026-W47,w:2026-W46,m:2026-11"},
		{"previous month still settling", time.Date(2026, 12, 1, 6, 0, 0, 0, time.UTC), first, 48 * time.Hour, "w:2026-W49,w:2026-W48,m:2026-12,m:2026-11"},
		{"previous month settled", time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC), first, 48 * time.Hour, "w:2026-W49,w:2026-W48,m:2026-12"},
		{"first week has no previous", time.Date(2026, 4, 28, 6, 0, 0, 0, time.UTC), first, 0, "w:2026-W18,m:2026-04"},
		{"year boundary", time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC), first, 48 * time.Hour, "w:2026-W53,w:2026-W52,m:2027-01,m:2026-12"},
	}
	for _, c := range cases {
		if got := str(jobRefreshPlan(c.now, c.first, c.settle)); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
