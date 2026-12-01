package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/logging"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/webui"
	"github.com/smallTechOrg/cloud0/internal/zer0"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

// ---- sign-in gate: public vs private paths ---------------------------------

func TestGate_LandingPageAndItsFilesArePublic(t *testing.T) {
	h := gateAt(gateNow)
	for _, p := range []string{"/", "/index.html", "/index.txt", "/__next.__PAGE__.txt", "/__next._tree.txt", "/__next._full.txt",
		"/robots.txt", "/favicon.ico", "/icon.svg", "/login", "/login.txt", "/_next/static/chunks/app.js"} {
		if rec := serve(h, httptest.NewRequest(http.MethodGet, p, nil)); rec.Code != http.StatusTeapot {
			t.Errorf("GET %s = %d, want it served without a session", p, rec.Code)
		}
	}
}

func TestGate_TheAppAndEverythingElseStayPrivate(t *testing.T) {
	h := gateAt(gateNow)
	for _, p := range []string{"/app", "/app.html", "/app.txt", "/app/", "/app/__next.app.__PAGE__.txt", "/alerts", "/404.html",
		"/_not-found", "/some/page", "/_next/../app", "/login/../app", "/__next.x/../app.html", "/index.html/../app"} {
		rec := serve(h, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
			t.Errorf("GET %s = %d (Location %q), want 303 to /login", p, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// Every registered /api/v1 route except the public ones (login, POST
// access-requests, GET session) still answers 401 without a session, whatever the method.
func TestGate_EveryAPIRouteStillNeedsASession(t *testing.T) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	mux := http.NewServeMux()
	rt := registerRoutes(mux, Deps{Logger: logger})
	g := &authGate{web: gateWeb(zer0test.ClientSecret, gateNow)}
	h := g.wrap(mux)
	gets := 0
	for pattern, methods := range rt.methods {
		p := strings.NewReplacer("{id}", "1", "{week}", "2026-W45", "{project}", "p", "{kind}", "k").Replace(pattern)
		if strings.Contains(p, "{") {
			t.Fatalf("pattern %s has a wildcard this test does not fill", pattern)
		}
		for _, m := range methods {
			if !strings.HasPrefix(p, apiPrefix+"/") {
				continue // /api/jobs/* authenticate with OIDC, outside the gate (covered in jobs_test.go)
			}
			if (m == http.MethodPost && p == accessRequestsPath) || (m == http.MethodGet && p == sessionPath) {
				continue
			}
			if m == http.MethodGet {
				gets++
			}
			rec := serve(h, httptest.NewRequest(m, p, strings.NewReader(`{}`)))
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s without a session = %d, want 401", m, p, rec.Code)
			}
		}
	}
	if gets < 30 {
		t.Fatalf("only %d GET routes checked; the route table was not enumerated", gets)
	}
	// An admin's Zer0 session gets through.
	req := httptest.NewRequest(http.MethodGet, accessRequestsPath, nil)
	req.AddCookie(sessionCookie(zer0.RoleAdmin))
	if rec := serve(g.wrap(passThrough), req); rec.Code != http.StatusTeapot {
		t.Errorf("GET %s with an admin session = %d, want it let through", accessRequestsPath, rec.Code)
	}
}

func TestGate_OnlyPOSTAccessRequestsIsPublic(t *testing.T) {
	h := gateAt(gateNow)
	if rec := serve(h, httptest.NewRequest(http.MethodPost, accessRequestsPath, strings.NewReader(`{}`))); rec.Code != http.StatusTeapot {
		t.Errorf("POST %s = %d, want it let through without a session", accessRequestsPath, rec.Code)
	}
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		if rec := serve(h, httptest.NewRequest(m, accessRequestsPath, nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401", m, accessRequestsPath, rec.Code)
		}
	}
	if rec := serve(h, httptest.NewRequest(http.MethodPatch, accessRequestsPath+"/1", strings.NewReader(`{"status":"approved"}`))); rec.Code != http.StatusUnauthorized {
		t.Errorf("PATCH = %d, want 401", rec.Code)
	}
	if rec := serve(h, httptest.NewRequest(http.MethodPost, accessRequestsPath+"/1", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("POST to a sub-path = %d, want 401", rec.Code)
	}
}

func TestGate_SignedInLandingRedirectsToTheApp(t *testing.T) {
	h := gateAt(gateNow)
	c := sessionCookie(zer0.RoleViewer)
	for _, m := range []string{http.MethodGet, http.MethodHead} {
		req := httptest.NewRequest(m, "/", nil)
		req.AddCookie(c)
		rec := serve(h, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/app" {
			t.Errorf("%s / with a session = %d %q, want 302 /app", m, rec.Code, rec.Header().Get("Location"))
		}
	}
	// Without a session, or with an expired one, / is the landing page.
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusTeapot {
		t.Errorf("GET / without a session = %d, want the landing page", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(c)
	if rec := serve(gateAt(gateNow.Add(userTTL+time.Second)), req); rec.Code != http.StatusTeapot {
		t.Errorf("GET / with an expired session = %d, want the landing page", rec.Code)
	}
}

// ---- POST /api/v1/access-requests -------------------------------------------

type arFixture struct {
	h     http.Handler
	store *store.Store
	logs  *bytes.Buffer
	now   time.Time
}

// newARFixture is the full handler with Zer0 sign-in on and a migrated database.
func newARFixture(t *testing.T) *arFixture {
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
	cfg := testConfig(t)
	g := gateConfig(zer0test.ClientSecret)
	cfg.Zer0Issuer, cfg.Zer0Tenant, cfg.Zer0ClientID, cfg.Zer0ClientSecret, cfg.PublicURL =
		g.Zer0Issuer, g.Zer0Tenant, g.Zer0ClientID, g.Zer0ClientSecret, g.PublicURL
	f := &arFixture{store: st, logs: &bytes.Buffer{}, now: gateNow}
	f.h = NewHandler(Deps{
		Config: cfg, Store: st, Logger: logging.NewWriter(f.logs, "info"), Version: "test",
		Now:    func() time.Time { return f.now },
		UI:     http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
		UIMode: webui.ModeReal,
	})
	return f
}

func (f *arFixture) post(ip, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, accessRequestsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "test-agent/1.0")
	if ip != "" {
		req.Header.Set("X-Forwarded-For", "203.0.113.9, "+ip)
	}
	return serve(f.h, req)
}

func (f *arFixture) rows(t *testing.T) []store.AccessRequest {
	t.Helper()
	rows, err := store.ListAccessRequests(context.Background(), f.store.DB, "", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

const validAR = `{"name":"Ada Lovelace","email":"Ada@Example.com","company":"Example Co","role":"CTO","message":"We run 4 projects.","website":""}`

func TestAccessRequests_CreateStoresTheRequestAndEchoesNothing(t *testing.T) {
	f := newARFixture(t)
	rec := f.post("203.0.113.7", validAR)
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("POST = %d %q, want 202 {\"ok\":true}", rec.Code, rec.Body.String())
	}
	rows := f.rows(t)
	if len(rows) != 1 {
		t.Fatalf("%d rows, want 1", len(rows))
	}
	r := rows[0]
	if r.Name != "Ada Lovelace" || r.Email != "ada@example.com" || *r.Company != "Example Co" || *r.Role != "CTO" || *r.Message != "We run 4 projects." ||
		r.Status != store.AccessRequestNew || *r.UserAgent != "test-agent/1.0" || !r.CreatedAt.Equal(gateNow) {
		t.Fatalf("stored %+v", r)
	}
	if len(r.IPHash) != 64 || strings.Contains(r.IPHash, "203.0.113.7") {
		t.Fatalf("ip_hash %q is not a sha256 hex of the IP", r.IPHash)
	}
	logs := f.logs.String()
	if !strings.Contains(logs, `"msg":"access_request.created"`) {
		t.Fatalf("no access_request.created log line: %s", logs)
	}
	for _, secret := range []string{"ada@example.com", "Ada@Example.com", "We run 4 projects", "203.0.113.7"} {
		if strings.Contains(logs, secret) {
			t.Errorf("logs contain %q", secret)
		}
	}
}

func TestAccessRequests_Validation(t *testing.T) {
	f := newARFixture(t)
	long := func(n int) string { return strings.Repeat("a", n) }
	cases := map[string]struct {
		body   string
		status int
		code   string
	}{
		"missing name":    {`{"email":"a@example.com"}`, 400, "invalid_access_request"},
		"blank name":      {`{"name":"  ","email":"a@example.com"}`, 400, "invalid_access_request"},
		"missing email":   {`{"name":"A"}`, 400, "invalid_access_request"},
		"bad email":       {`{"name":"A","email":"not-an-email"}`, 400, "invalid_access_request"},
		"no domain dot":   {`{"name":"A","email":"a@localhost"}`, 400, "invalid_access_request"},
		"two ats":         {`{"name":"A","email":"a@b@example.com"}`, 400, "invalid_access_request"},
		"spaces":          {`{"name":"A","email":"a b@example.com"}`, 400, "invalid_access_request"},
		"long name":       {`{"name":"` + long(201) + `","email":"a@example.com"}`, 400, "invalid_access_request"},
		"long message":    {`{"name":"A","email":"a@example.com","message":"` + long(2001) + `"}`, 400, "invalid_access_request"},
		"control in name": {`{"name":"A\u0007","email":"a@example.com"}`, 400, "invalid_access_request"},
		"unknown field":   {`{"name":"A","email":"a@example.com","phone":"1"}`, 400, "invalid_request"},
		"not json":        {`name=A`, 400, "invalid_request"},
		"two objects":     {`{"name":"A","email":"a@example.com"}{}`, 400, "invalid_request"},
		"wrong type":      {`{"name":1,"email":"a@example.com"}`, 400, "invalid_request"},
		"too large":       {`{"name":"A","email":"a@example.com","message":"` + long(17<<10) + `"}`, 413, "body_too_large"},
	}
	i := 0
	for name, c := range cases {
		i++
		// A fresh IP per case keeps the per-IP limit out of this test.
		rec := f.post("198.51.100."+strconv.Itoa(i), c.body)
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d: %s", name, rec.Code, c.status, rec.Body.String())
			continue
		}
		if e := errorCode(t, rec); e.Code != c.code {
			t.Errorf("%s: code %q, want %q", name, e.Code, c.code)
		}
	}
	if n := len(f.rows(t)); n != 0 {
		t.Fatalf("invalid requests stored %d rows", n)
	}
	// A multi-line message at the limit is fine.
	if rec := f.post("198.51.100.200", `{"name":"A","email":"a@example.com","message":"line 1\nline 2`+long(1980)+`"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("multi-line message: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAccessRequests_HoneypotPretendsSuccessAndStoresNothing(t *testing.T) {
	f := newARFixture(t)
	rec := f.post("203.0.113.8", `{"name":"Bot","email":"bot@example.com","website":"http://spam.example"}`)
	if rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("honeypot = %d %q, want the normal 202", rec.Code, rec.Body.String())
	}
	if n := len(f.rows(t)); n != 0 {
		t.Fatalf("honeypot stored %d rows", n)
	}
	if strings.Contains(f.logs.String(), "access_request.created") {
		t.Error("honeypot logged a created request")
	}
}

func TestAccessRequests_DuplicateEmailWithin24hStoresOnce(t *testing.T) {
	f := newARFixture(t)
	for i, body := range []string{validAR, strings.Replace(validAR, "Ada@Example.com", "ada@example.COM", 1)} {
		if rec := f.post("203.0.113."+strconv.Itoa(10+i), body); rec.Code != http.StatusAccepted || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
			t.Fatalf("POST %d = %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if n := len(f.rows(t)); n != 1 {
		t.Fatalf("%d rows after a duplicate, want 1", n)
	}
	f.now = gateNow.Add(accessRequestDedupe + time.Minute)
	if rec := f.post("203.0.113.20", validAR); rec.Code != http.StatusAccepted {
		t.Fatalf("after 24 h = %d", rec.Code)
	}
	if n := len(f.rows(t)); n != 2 {
		t.Fatalf("%d rows a day later, want 2", n)
	}
}

func TestAccessRequests_PerIPRateLimit(t *testing.T) {
	f := newARFixture(t)
	for i := 0; i < accessRequestPerIPLimit; i++ {
		body := `{"name":"N","email":"n` + strconv.Itoa(i) + `@example.com"}`
		if rec := f.post("203.0.113.50", body); rec.Code != http.StatusAccepted {
			t.Fatalf("request %d = %d %s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := f.post("203.0.113.50", `{"name":"N","email":"over@example.com"}`)
	if rec.Code != http.StatusTooManyRequests || errorCode(t, rec).Code != "rate_limited" || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("6th request = %d %s (Retry-After %q), want 429 rate_limited", rec.Code, rec.Body.String(), rec.Header().Get("Retry-After"))
	}
	// Honeypot and invalid requests count too, so they cannot be used to probe.
	if rec := f.post("203.0.113.50", `{"name":"Bot","email":"b@example.com","website":"x"}`); rec.Code != http.StatusTooManyRequests {
		t.Errorf("honeypot over the limit = %d, want 429", rec.Code)
	}
	// Another client (last X-Forwarded-For hop) is unaffected.
	if rec := f.post("203.0.113.51", `{"name":"N","email":"other@example.com"}`); rec.Code != http.StatusAccepted {
		t.Errorf("another IP = %d, want 202", rec.Code)
	}
	// The window slides: an hour later the first IP may send again.
	f.now = gateNow.Add(accessRequestPerIPWindow + time.Second)
	if rec := f.post("203.0.113.50", `{"name":"N","email":"later@example.com"}`); rec.Code != http.StatusAccepted {
		t.Errorf("an hour later = %d, want 202", rec.Code)
	}
	if n := len(f.rows(t)); n != accessRequestPerIPLimit+2 {
		t.Errorf("%d rows, want %d", n, accessRequestPerIPLimit+2)
	}
}

func TestAccessRequests_DailyCapAcrossAllSenders(t *testing.T) {
	f := newARFixture(t)
	ctx := context.Background()
	for i := 0; i < accessRequestDailyCap; i++ {
		if _, err := store.InsertAccessRequest(ctx, f.store.DB, store.NewAccessRequest{CreatedAt: gateNow.Add(-time.Duration(i) * time.Minute),
			Name: "N", Email: "seed" + strconv.Itoa(i) + "@example.com", IPHash: "h"}); err != nil {
			t.Fatal(err)
		}
	}
	rec := f.post("203.0.113.60", `{"name":"N","email":"capped@example.com"}`)
	if rec.Code != http.StatusTooManyRequests || errorCode(t, rec).Code != "rate_limited" {
		t.Fatalf("over the daily cap = %d %s, want 429", rec.Code, rec.Body.String())
	}
	f.now = gateNow.Add(24 * time.Hour)
	if rec := f.post("203.0.113.61", `{"name":"N","email":"capped@example.com"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("a day later = %d %s, want 202", rec.Code, rec.Body.String())
	}
}

// ---- GET / PATCH /api/v1/access-requests ------------------------------------

func TestAccessRequests_ListAndPatchNeedAnAdminAndWork(t *testing.T) {
	f := newARFixture(t)
	for i := 0; i < 3; i++ {
		f.now = gateNow.Add(time.Duration(i) * time.Minute)
		if rec := f.post("203.0.113.70", `{"name":"N`+strconv.Itoa(i)+`","email":"n`+strconv.Itoa(i)+`@example.com"}`); rec.Code != http.StatusAccepted {
			t.Fatal(rec.Body.String())
		}
	}
	// Unauthenticated: 401, nothing leaks.
	if rec := serve(f.h, httptest.NewRequest(http.MethodGet, accessRequestsPath, nil)); rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "example.com") {
		t.Fatalf("GET without a session = %d %s", rec.Code, rec.Body.String())
	}
	if rec := serve(f.h, httptest.NewRequest(http.MethodPatch, accessRequestsPath+"/1", strings.NewReader(`{"status":"approved"}`))); rec.Code != http.StatusUnauthorized {
		t.Fatalf("PATCH without a session = %d", rec.Code)
	}

	authed := func(method, target, body string) *httptest.ResponseRecorder {
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rd)
		req.AddCookie(sessionCookie(zer0.RoleAdmin))
		return serve(f.h, req)
	}
	type listResp struct {
		AccessRequests []map[string]any `json:"access_requests"`
		NextBefore     *int64           `json:"next_before"`
		Counts         map[string]int   `json:"counts"`
	}
	decode := func(rec *httptest.ResponseRecorder) listResp {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var l listResp
		if err := json.Unmarshal(rec.Body.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	page := decode(authed(http.MethodGet, accessRequestsPath+"?limit=2", ""))
	if len(page.AccessRequests) != 2 || page.AccessRequests[0]["name"] != "N2" || page.NextBefore == nil || page.Counts["new"] != 3 {
		t.Fatalf("first page = %+v", page)
	}
	if _, ok := page.AccessRequests[0]["ip_hash"]; ok {
		t.Error("ip_hash must not be sent")
	}
	rest := decode(authed(http.MethodGet, accessRequestsPath+"?limit=2&before="+strconv.FormatInt(*page.NextBefore, 10), ""))
	if len(rest.AccessRequests) != 1 || rest.AccessRequests[0]["name"] != "N0" || rest.NextBefore != nil {
		t.Fatalf("second page = %+v", rest)
	}

	id := strconv.FormatInt(int64(page.AccessRequests[0]["id"].(float64)), 10)
	f.now = gateNow.Add(time.Hour)
	rec := authed(http.MethodPatch, accessRequestsPath+"/"+id, `{"status":"approved"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body.String())
	}
	var patched map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &patched)
	if patched["status"] != "approved" || patched["handled_at"] != "2026-11-12T11:00:00Z" {
		t.Fatalf("patched = %v", patched)
	}
	approved := decode(authed(http.MethodGet, accessRequestsPath+"?status=approved", ""))
	if len(approved.AccessRequests) != 1 || approved.Counts["approved"] != 1 || approved.Counts["new"] != 2 {
		t.Fatalf("approved filter = %+v", approved)
	}

	for _, c := range []struct {
		method, target, body string
		status               int
	}{
		{http.MethodPatch, accessRequestsPath + "/" + id, `{"status":"maybe"}`, 400},
		{http.MethodPatch, accessRequestsPath + "/" + id, `{}`, 400},
		{http.MethodPatch, accessRequestsPath + "/" + id, `{"status":"declined","note":"x"}`, 400},
		{http.MethodPatch, accessRequestsPath + "/abc", `{"status":"declined"}`, 400},
		{http.MethodPatch, accessRequestsPath + "/9999", `{"status":"declined"}`, 404},
		{http.MethodGet, accessRequestsPath + "?status=maybe", "", 400},
		{http.MethodGet, accessRequestsPath + "?limit=0", "", 400},
		{http.MethodGet, accessRequestsPath + "?limit=201", "", 400},
		{http.MethodGet, accessRequestsPath + "?before=-1", "", 400},
		{http.MethodDelete, accessRequestsPath, "", 405},
	} {
		if rec := authed(c.method, c.target, c.body); rec.Code != c.status {
			t.Errorf("%s %s %s = %d, want %d: %s", c.method, c.target, c.body, rec.Code, c.status, rec.Body.String())
		}
	}
}

func TestClientIP_LastForwardedHop(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, accessRequestsPath, nil)
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.7")
	if got := clientIP(r); got != "198.51.100.7" {
		t.Fatalf("clientIP = %q, want the hop Cloud Run appended", got)
	}
}
