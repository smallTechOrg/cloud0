package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

const webPublicURL = "https://cloud0.test"

type webFixture struct {
	*fixture
	is  *zer0test.Issuer
	now *time.Time
}

// newWebFixture runs cloud0 with Zer0 sign-in on against a fake Zer0.
func newWebFixture(t *testing.T, mut func(*config.Config)) *webFixture {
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
	is := zer0test.New(t)
	now := phase1Now
	is.Now = func() time.Time { return now }
	cfg := testConfig(t)
	cfg.Zer0Issuer, cfg.Zer0Tenant = is.URL(), zer0test.Tenant
	cfg.Zer0ClientID, cfg.Zer0ClientSecret = zer0test.ClientID, zer0test.ClientSecret
	cfg.PublicURL = webPublicURL
	if mut != nil {
		mut(&cfg)
	}
	f := newFixtureOn(t, st, cfg, &fakeSource{rows: phase1Rows}, &now)
	return &webFixture{fixture: f, is: is, now: &now}
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// req sends one request with the given cookies, without following redirects.
func (w *webFixture) req(t *testing.T, method, path, body string, cookies ...*http.Cookie) (*http.Response, []byte) {
	t.Helper()
	r, _ := http.NewRequest(method, w.srv.URL+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		if c != nil {
			r.AddCookie(c)
		}
	}
	res, err := noRedirect.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res, b
}

func cookieNamed(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// start opens /auth/zer0/login and returns the pending cookie and the
// authorization request's query.
func (w *webFixture) start(t *testing.T, next string) (*http.Cookie, url.Values) {
	t.Helper()
	res, _ := w.req(t, http.MethodGet, zer0StartPath+"?next="+url.QueryEscape(next), "")
	if res.StatusCode != http.StatusFound {
		t.Fatalf("start: %d", res.StatusCode)
	}
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), w.is.URL()+"/authorize?") {
		t.Fatalf("start redirected to %q", res.Header.Get("Location"))
	}
	c := cookieNamed(res, pendingCookie)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("pending cookie = %+v", c)
	}
	return c, loc.Query()
}

// authorize plays Zer0: it issues a code for the request q, minting an ID
// token with claims (nil = valid claims for roles, with q's nonce).
func (w *webFixture) authorize(q url.Values, claims map[string]any, roles ...string) string {
	if claims == nil {
		claims = w.is.IDTokenClaims(q.Get("nonce"), roles...)
	}
	code := "code-" + q.Get("state")[:8]
	w.is.IssueCode(code, zer0test.Grant{RedirectURI: q.Get("redirect_uri"), Challenge: q.Get("code_challenge"), Claims: claims})
	return code
}

func (w *webFixture) callback(t *testing.T, pending *http.Cookie, params url.Values) *http.Response {
	t.Helper()
	res, _ := w.req(t, http.MethodGet, zer0CallbackURL+"?"+params.Encode(), "", pending)
	return res
}

// signIn runs the whole flow and returns cloud0's session cookie.
func (w *webFixture) signIn(t *testing.T, roles ...string) *http.Cookie {
	t.Helper()
	pending, q := w.start(t, "/app#cost")
	code := w.authorize(q, nil, roles...)
	res := w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}})
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/app#cost" {
		t.Fatalf("callback: %d → %q", res.StatusCode, res.Header.Get("Location"))
	}
	c := cookieNamed(res, userCookie)
	if c == nil || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != int(userTTL/time.Second) {
		t.Fatalf("session cookie = %+v", c)
	}
	if p := cookieNamed(res, pendingCookie); p == nil || p.MaxAge >= 0 {
		t.Fatalf("pending cookie not cleared: %+v", p)
	}
	return c
}

func failedWith(t *testing.T, res *http.Response, reason string) {
	t.Helper()
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/login?error="+reason {
		t.Fatalf("got %d → %q, want /login?error=%s", res.StatusCode, res.Header.Get("Location"), reason)
	}
	if cookieNamed(res, userCookie) != nil {
		t.Fatal("a session cookie was set on a failed sign-in")
	}
}

func TestZer0Web_AuthorizationRequest(t *testing.T) {
	w := newWebFixture(t, nil)
	_, q := w.start(t, "/app")
	want := map[string]string{"response_type": "code", "client_id": "cloud0", "redirect_uri": webPublicURL + "/auth/zer0/callback",
		"scope": "openid email profile", "code_challenge_method": "S256", "tenant": "smalltech"}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(q.Get("state")) < 43 || len(q.Get("nonce")) < 43 || len(q.Get("code_challenge")) != 43 || q.Get("state") == q.Get("nonce") {
		t.Errorf("state/nonce/challenge = %q / %q / %q", q.Get("state"), q.Get("nonce"), q.Get("code_challenge"))
	}
	// Each start is fresh.
	_, q2 := w.start(t, "/app")
	if q2.Get("state") == q.Get("state") || q2.Get("nonce") == q.Get("nonce") || q2.Get("code_challenge") == q.Get("code_challenge") {
		t.Error("state, nonce or PKCE reused across sign-ins")
	}
}

func TestZer0Web_SignInAndSession(t *testing.T) {
	w := newWebFixture(t, nil)
	// Not signed in: pages go to /login, the API answers 401, the landing page is public.
	if res, _ := w.req(t, http.MethodGet, "/app", ""); res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), "/login?next=") {
		t.Fatalf("/app: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res, b := w.req(t, http.MethodGet, "/api/v1/config", ""); res.StatusCode != 401 || !strings.Contains(string(b), "sign in with Google") {
		t.Fatalf("/config: %d %s", res.StatusCode, b)
	}
	if res, _ := w.req(t, http.MethodGet, "/", ""); res.StatusCode != 200 {
		t.Fatalf("/: %d", res.StatusCode)
	}
	res, b := w.req(t, http.MethodGet, sessionPath, "")
	var s SessionResponse
	_ = json.Unmarshal(b, &s)
	if res.StatusCode != 200 || !s.SignIn.Zer0 || s.SignIn.Password || s.SignedIn {
		t.Fatalf("session before: %d %s", res.StatusCode, b)
	}

	c := w.signIn(t, "viewer")
	_, b = w.req(t, http.MethodGet, sessionPath, "", c)
	s = SessionResponse{}
	_ = json.Unmarshal(b, &s)
	if !s.SignedIn || s.User == nil || s.User.Method != "zer0" || s.User.Email != "ada@smalltech.in" || s.User.Role != "viewer" || s.User.Tenant != "smalltech" {
		t.Fatalf("session after: %s", b)
	}
	if res, _ := w.req(t, http.MethodGet, "/", "", c); res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/app" {
		t.Fatalf("/ when signed in: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if res, _ := w.req(t, http.MethodGet, "/app", "", c); res.StatusCode != 200 {
		t.Fatalf("/app signed in: %d", res.StatusCode)
	}
	if !strings.Contains(w.logs.String(), `"sub":"u_test1"`) {
		t.Fatalf("sign-in not logged: %s", w.logs.String())
	}

	// A forged or tampered cookie is not a session.
	bad := *c
	bad.Value = strings.Replace(c.Value, ".", "x.", 1)
	if res, _ := w.req(t, http.MethodGet, "/api/v1/config", "", &bad); res.StatusCode != 401 {
		t.Fatalf("tampered cookie: %d", res.StatusCode)
	}
	// The session ends after its own lifetime.
	*w.now = w.now.Add(userTTL + time.Second)
	if res, _ := w.req(t, http.MethodGet, "/api/v1/config", "", c); res.StatusCode != 401 {
		t.Fatalf("expired session: %d", res.StatusCode)
	}
}

func TestZer0Web_Logout(t *testing.T) {
	w := newWebFixture(t, nil)
	c := w.signIn(t, "editor")
	res, _ := w.req(t, http.MethodPost, logoutPath, "", c)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/" {
		t.Fatalf("logout: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	if cl := cookieNamed(res, userCookie); cl == nil || cl.MaxAge >= 0 {
		t.Fatalf("session cookie not cleared: %+v", cl)
	}
	if res, _ := w.req(t, http.MethodGet, logoutPath, ""); res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET logout: %d", res.StatusCode)
	}
}

func TestZer0Web_RoleGates(t *testing.T) {
	w := newWebFixture(t, nil)
	viewer, editor, admin := w.signIn(t, "viewer"), w.signIn(t, "editor"), w.signIn(t, "viewer", "admin")
	note := `{"body":"spike"}`
	cases := []struct {
		method, path, body string
		need               string
	}{
		{http.MethodGet, "/api/v1/config", "", "viewer"},
		{http.MethodGet, "/api/v1/cost/table?from=2026-W41&to=2026-W42", "", "viewer"},
		{http.MethodGet, "/app", "", "viewer"},
		{http.MethodPost, "/api/v1/attribution/explain", `{}`, "viewer"},
		{http.MethodPut, "/api/v1/annotations/2026-W42", note, "editor"},
		{http.MethodPut, "/api/v1/attribution/rules", `{}`, "editor"},
		{http.MethodPost, "/api/v1/refresh", `{"mode":"week","week":"2026-W42"}`, "admin"},
		{http.MethodPut, "/api/v1/settings", `{}`, "admin"},
		{http.MethodPut, "/api/v1/limits", `{}`, "admin"},
		{http.MethodGet, "/api/v1/access-requests", "", "admin"},
		{http.MethodPatch, "/api/v1/access-requests/1", `{"status":"approved"}`, "admin"},
	}
	who := map[string]*http.Cookie{"viewer": viewer, "editor": editor, "admin": admin}
	for _, tc := range cases {
		for _, role := range []string{"viewer", "editor", "admin"} {
			res, b := w.req(t, tc.method, tc.path, tc.body, who[role])
			allowed := RoleRankForTest(role) >= RoleRankForTest(tc.need)
			if allowed && (res.StatusCode == 401 || res.StatusCode == 403) {
				t.Errorf("%s %s as %s: %d %s", tc.method, tc.path, role, res.StatusCode, b)
			}
			if !allowed {
				if res.StatusCode != 403 {
					t.Errorf("%s %s as %s: %d, want 403", tc.method, tc.path, role, res.StatusCode)
					continue
				}
				var env struct{ Error APIError }
				if json.Unmarshal(b, &env) != nil || env.Error.Code != "forbidden" || !strings.Contains(env.Error.Message, tc.need) {
					t.Errorf("%s %s as %s: body %s", tc.method, tc.path, role, b)
				}
			}
		}
	}
	// The public form stays public.
	if res, b := w.req(t, http.MethodPost, accessRequestsPath, `{"name":"Grace","email":"grace@example.com"}`); res.StatusCode != 202 {
		t.Fatalf("public access request: %d %s", res.StatusCode, b)
	}
}

func RoleRankForTest(r string) int { return map[string]int{"viewer": 1, "editor": 2, "admin": 3}[r] }

func TestZer0Web_Failures(t *testing.T) {
	w := newWebFixture(t, nil)

	t.Run("state mismatch", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		code := w.authorize(q, nil, "viewer")
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {"forged"}}), "state")
		if n := w.is.TokenCalls.Load(); n != 0 {
			t.Fatalf("code exchanged despite bad state (%d calls)", n)
		}
	})
	t.Run("state from another sign-in", func(t *testing.T) {
		pendingA, _ := w.start(t, "/app")
		_, qB := w.start(t, "/app")
		code := w.authorize(qB, nil, "viewer")
		failedWith(t, w.callback(t, pendingA, url.Values{"code": {code}, "state": {qB.Get("state")}}), "state")
	})
	t.Run("no pending cookie", func(t *testing.T) {
		_, q := w.start(t, "/app")
		code := w.authorize(q, nil, "viewer")
		failedWith(t, w.callback(t, nil, url.Values{"code": {code}, "state": {q.Get("state")}}), "expired")
	})
	t.Run("pending login expired", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		code := w.authorize(q, nil, "viewer")
		*w.now = w.now.Add(pendingTTL + time.Second)
		defer func() { *w.now = phase1Now }()
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}}), "expired")
	})
	t.Run("nonce mismatch", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		code := w.authorize(q, w.is.IDTokenClaims("some-other-nonce", "viewer"))
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}}), "token")
	})
	t.Run("PKCE verifier does not match the challenge", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		q2 := url.Values{}
		for k, v := range q {
			q2[k] = v
		}
		q2.Set("code_challenge", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") // Zer0 saw a different challenge
		code := w.authorize(q2, nil, "viewer")
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}}), "exchange")
	})
	t.Run("code exchange fails", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		code := w.authorize(q, nil, "viewer")
		w.is.FailTokenEndpoint(true)
		defer w.is.FailTokenEndpoint(false)
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}}), "exchange")
	})
	t.Run("unknown code", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		failedWith(t, w.callback(t, pending, url.Values{"code": {"never-issued"}, "state": {q.Get("state")}}), "exchange")
	})
	t.Run("Zer0 answered an error", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		failedWith(t, w.callback(t, pending, url.Values{"error": {"access_denied"}, "state": {q.Get("state")}}), "denied")
	})
	t.Run("wrong tenant", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		c := w.is.IDTokenClaims(q.Get("nonce"), "admin")
		c["tenant"] = "acme"
		failedWith(t, w.callback(t, pending, url.Values{"code": {w.authorize(q, c)}, "state": {q.Get("state")}}), "tenant")
	})
	t.Run("wrong audience", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		c := w.is.IDTokenClaims(q.Get("nonce"), "admin")
		c["aud"] = "sales0"
		failedWith(t, w.callback(t, pending, url.Values{"code": {w.authorize(q, c)}, "state": {q.Get("state")}}), "token")
	})
	t.Run("expired ID token", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		c := w.is.IDTokenClaims(q.Get("nonce"), "admin")
		c["iat"], c["exp"] = phase1Now.Add(-20*time.Minute).Unix(), phase1Now.Add(-11*time.Minute).Unix()
		failedWith(t, w.callback(t, pending, url.Values{"code": {w.authorize(q, c)}, "state": {q.Get("state")}}), "token")
	})
	t.Run("no cloud0 role", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		failedWith(t, w.callback(t, pending, url.Values{"code": {w.authorize(q, nil)}, "state": {q.Get("state")}}), "no_access")
	})
	t.Run("pending cookie is single-use", func(t *testing.T) {
		pending, q := w.start(t, "/app")
		code := w.authorize(q, nil, "viewer")
		res := w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}})
		if cookieNamed(res, userCookie) == nil {
			t.Fatalf("first callback failed: %q", res.Header.Get("Location"))
		}
		// The browser drops the cleared cookie; replaying the old one still fails at Zer0 (one-time code).
		failedWith(t, w.callback(t, pending, url.Values{"code": {code}, "state": {q.Get("state")}}), "exchange")
	})
	for _, line := range strings.Split(w.logs.String(), "\n") {
		if strings.Contains(line, "eyJ") {
			t.Fatalf("a JWT was logged: %s", line)
		}
	}
}

func TestZer0Web_LegacyPassword(t *testing.T) {
	// Zer0 sign-in on, CLOUD0_LEGACY_LOGIN unset: the password no longer works.
	off := newWebFixture(t, func(c *config.Config) { c.Password = testPassword })
	if res, _ := off.req(t, http.MethodPost, "/api/v1/login", `{"password":"`+testPassword+`"}`); res.StatusCode != 404 {
		t.Fatalf("password login with legacy off: %d, want 404", res.StatusCode)
	}
	r, _ := http.NewRequest(http.MethodGet, off.srv.URL+"/api/v1/config", nil)
	r.SetBasicAuth("", testPassword)
	if res, err := noRedirect.Do(r); err != nil || res.StatusCode != 401 {
		t.Fatalf("basic auth with legacy off: %v %v", res.StatusCode, err)
	}

	// CLOUD0_LEGACY_LOGIN=true: break-glass password, as admin.
	on := newWebFixture(t, func(c *config.Config) { c.Password, c.LegacyLogin = testPassword, true })
	res, _ := on.req(t, http.MethodPost, "/api/v1/login", `{"password":"`+testPassword+`"}`)
	pw := cookieNamed(res, sessionCookie)
	if res.StatusCode != 200 || pw == nil {
		t.Fatalf("legacy login: %d", res.StatusCode)
	}
	_, b := on.req(t, http.MethodGet, sessionPath, "", pw)
	var s SessionResponse
	_ = json.Unmarshal(b, &s)
	if !s.SignIn.Zer0 || !s.SignIn.Password || s.User == nil || s.User.Method != "password" || s.User.Role != "admin" {
		t.Fatalf("session: %s", b)
	}
	if res, _ := on.req(t, http.MethodPut, "/api/v1/settings", `{}`, pw); res.StatusCode == 401 || res.StatusCode == 403 {
		t.Fatalf("legacy admin refused settings: %d", res.StatusCode)
	}
	// Zer0 sign-in still works next to it.
	if c := on.signIn(t, "viewer"); c == nil {
		t.Fatal("no zer0 session")
	}
}

func TestSessionWithoutAnyGate(t *testing.T) {
	f := newFixture(t, true, phase1Now)
	_, m := f.do(t, http.MethodGet, sessionPath)
	user, _ := m["user"].(map[string]any)
	if m["signed_in"] != true || user["method"] != "none" || user["role"] != "admin" {
		t.Fatalf("session = %v", m)
	}
}

func TestSafeNextPath(t *testing.T) {
	for in, want := range map[string]string{
		"":                         "/app",
		"/":                        "/app",
		"/#cost":                   "/app#cost",
		"/app#cost":                "/app#cost",
		"/app?x=1#alerts":          "/app?x=1#alerts",
		"//evil.example":           "/app",
		"/\\evil.example":          "/app",
		"https://evil.example/app": "/app",
		"/login?next=/app":         "/app",
		"/auth/zer0/login":         "/app",
		"/app\n":                   "/app",
		"javascript:alert(1)":      "/app",
		"/api/v1/config":           "/api/v1/config",
	} {
		if got := safeNextPath(in); got != want {
			t.Errorf("safeNextPath(%q) = %q, want %q", in, got, want)
		}
	}
}
