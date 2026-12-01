package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

var gateNow = time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)

// passThrough marks requests the gate let through.
var passThrough = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })

// gateConfig is the Zer0 sign-in configuration of the gate tests. No Zer0 is
// contacted: sessions are minted directly with sessionCookie.
func gateConfig(secret string) config.Config {
	return config.Config{Zer0Issuer: "https://zer0.test", Zer0Tenant: zer0test.Tenant, Zer0ClientID: zer0test.ClientID,
		Zer0ClientSecret: secret, PublicURL: webPublicURL}
}

func gateWeb(secret string, now time.Time) *zer0Web {
	cfg := gateConfig(secret)
	return newZer0Web(cfg, zer0.NewVerifier(cfg.Zer0Issuer, cfg.Zer0Tenant), func() time.Time { return now },
		slog.New(slog.NewJSONHandler(io.Discard, nil)))
}

// gateAt is the gate at a fixed time.
func gateAt(now time.Time) http.Handler {
	return (&authGate{web: gateWeb(zer0test.ClientSecret, now)}).wrap(passThrough)
}

// sessionCookie is a cloud0_user session for role, issued at gateNow.
func sessionCookie(role string) *http.Cookie { return sessionCookieAt(gateNow, role) }

// sessionCookieAt is a cloud0_user session for role, issued at now, for a
// server configured like gateConfig(zer0test.ClientSecret).
func sessionCookieAt(now time.Time, role string) *http.Cookie {
	z := gateWeb(zer0test.ClientSecret, now)
	return &http.Cookie{Name: userCookie, Value: z.seal("user", userSession{Sub: "u_gate", Email: "gate@example.com",
		Tenant: zer0test.Tenant, Role: role, Exp: now.Add(userTTL).Unix()})}
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) APIError {
	t.Helper()
	var body struct {
		Error APIError `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not the JSON envelope: %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

func TestGate_PageWithoutSessionRedirectsToLogin(t *testing.T) {
	rec := serve(gateAt(gateNow), httptest.NewRequest(http.MethodGet, "/alerts?week=2026-W45", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if got, want := rec.Header().Get("Location"), "/login?next=%2Falerts%3Fweek%3D2026-W45"; got != want {
		t.Errorf("Location = %q, want %q", got, want)
	}
	if v := rec.Header().Get("WWW-Authenticate"); v != "" {
		t.Errorf("WWW-Authenticate = %q: the browser would show its own dialog", v)
	}
}

func TestGate_APIWithoutSessionAnswersTheUnauthorizedEnvelope(t *testing.T) {
	rec := serve(gateAt(gateNow), httptest.NewRequest(http.MethodGet, "/api/v1/cost/table", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if e := errorCode(t, rec); e.Code != "unauthorized" || e.Hint == nil || !strings.Contains(*e.Hint, "Google") {
		t.Errorf("error = %+v, want code unauthorized with a sign-in hint", e)
	}
	if v := rec.Header().Get("WWW-Authenticate"); v != "" {
		t.Errorf("WWW-Authenticate = %q: the browser would show its own dialog", v)
	}
}

func TestGate_TheLoginPageAndItsAssetsArePublic(t *testing.T) {
	h := gateAt(gateNow)
	for _, p := range []string{"/login", "/login.html", "/login.txt", "/login/__next.login", "/_next/static/chunks/app.js"} {
		if rec := serve(h, httptest.NewRequest(http.MethodGet, p, nil)); rec.Code != http.StatusTeapot {
			t.Errorf("GET %s = %d, want it served without a session", p, rec.Code)
		}
	}
}

func TestGate_ASessionLetsRequestsThrough(t *testing.T) {
	h := gateAt(gateNow)
	for _, p := range []string{"/app", "/api/v1/health"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.AddCookie(sessionCookie(zer0.RoleViewer))
		if rec := serve(h, req); rec.Code != http.StatusTeapot {
			t.Errorf("GET %s with the session = %d, want it let through", p, rec.Code)
		}
	}
}

func TestGate_SessionsExpireAndCannotBeForged(t *testing.T) {
	c := sessionCookie(zer0.RoleAdmin)
	tampered := *c
	tampered.Value = c.Value[:len(c.Value)-2] + "xx"
	cases := []struct {
		name   string
		gate   http.Handler
		cookie *http.Cookie
	}{
		{"expired", gateAt(gateNow.Add(userTTL + time.Second)), c},
		{"client secret rotated", (&authGate{web: gateWeb("another-secret", gateNow)}).wrap(passThrough), c},
		{"tampered signature", gateAt(gateNow), &tampered},
		{"garbage", gateAt(gateNow), &http.Cookie{Name: userCookie, Value: "9999999999"}},
		{"old password session cookie", gateAt(gateNow), &http.Cookie{Name: "cloud0_session", Value: "9999999999.abc"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
			req.AddCookie(tc.cookie)
			if rec := serve(tc.gate, req); rec.Code != http.StatusUnauthorized {
				t.Errorf("status = %d, want 401", rec.Code)
			}
		})
	}
}

// The shared-password sign-in is gone: no /api/v1/login, no HTTP Basic.
func TestGate_NoPasswordWayIn(t *testing.T) {
	h := gateAt(gateNow)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", strings.NewReader(`{"password":"anything"}`))
	req.Header.Set("Content-Type", "application/json")
	if rec := serve(h, req); rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 {
		t.Errorf("POST /api/v1/login = %d (cookies %v), want 401 and no session", rec.Code, rec.Header()["Set-Cookie"])
	}
	for _, user := range []string{"", "admin"} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		req.SetBasicAuth(user, "anything")
		if rec := serve(h, req); rec.Code != http.StatusUnauthorized {
			t.Errorf("basic auth (user %q) = %d, want 401", user, rec.Code)
		}
	}
}

// A handler built without Zer0 sign-in lets nobody in (cloud0 serve refuses
// to start like that anyway).
func TestNewHandler_WithoutZer0NobodyGetsIn(t *testing.T) {
	saved := testPrincipal
	testPrincipal = nil
	t.Cleanup(func() { testPrincipal = saved })
	h := NewHandler(Deps{
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)),
		UI:     http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }),
	})
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/", nil)); rec.Code != http.StatusOK {
		t.Errorf("GET / = %d, want 200 (the public landing page)", rec.Code)
	}
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/app", nil)); rec.Code != http.StatusSeeOther {
		t.Errorf("GET /app = %d, want 303 to /login", rec.Code)
	}
	if rec := serve(h, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/health = %d, want 401", rec.Code)
	}
	rec := serve(h, httptest.NewRequest(http.MethodGet, sessionPath, nil))
	var s SessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || rec.Code != 200 || s.SignedIn || s.User != nil || s.SignIn.Zer0 {
		t.Errorf("GET %s = %d %s, want signed out and no sign-in offered", sessionPath, rec.Code, rec.Body.String())
	}
}

// testenv.Zer0Session (used by the tests that run the real binary) mints
// sessions this server accepts.
func TestGate_TestenvSessionsMatchTheServer(t *testing.T) {
	v := testenv.Zer0Session(zer0test.ClientSecret, zer0test.Tenant, zer0.RoleEditor, gateNow)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.AddCookie(&http.Cookie{Name: testenv.Zer0SessionCookie, Value: v})
	p := gateWeb(zer0test.ClientSecret, gateNow).session(req)
	if testenv.Zer0SessionCookie != userCookie || p == nil || p.Role != zer0.RoleEditor || p.Tenant != zer0test.Tenant {
		t.Fatalf("testenv session not accepted: %+v", p)
	}
}
