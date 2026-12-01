package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/config"
	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// "Sign in with Google" through Zer0 (Zer0 identity contract v1, section B):
// OIDC authorization code + PKCE S256, state and nonce, the code exchanged
// with client_secret_basic, the ID token verified like an identity token plus
// nonce, then cloud0's own session cookie. Logging out ends that session only.

const (
	userCookie    = "cloud0_user"       // the Zer0 session
	pendingCookie = "cloud0_zer0_login" // state, nonce, PKCE verifier between start and callback
	userTTL       = 12 * time.Hour      // role changes in Zer0 apply at the next sign-in, within this
	pendingTTL    = 10 * time.Minute
)

type zer0Web struct {
	cfg      config.Config
	verifier *zer0.Verifier
	key      []byte // signs both cookies; derived from the client secret, so rotating it signs everyone out
	now      func() time.Time
	logger   *slog.Logger
}

func newZer0Web(cfg config.Config, v *zer0.Verifier, now func() time.Time, logger *slog.Logger) *zer0Web {
	key := sha256.Sum256([]byte("cloud0 zer0 session key\x00" + cfg.Zer0ClientSecret))
	return &zer0Web{cfg: cfg, verifier: v, key: key[:], now: now, logger: logger}
}

func (z *zer0Web) redirectURI() string { return z.cfg.PublicURL + zer0CallbackURL }

// seal is base64url(JSON) + "." + base64url(HMAC(purpose|payload)).
func (z *zer0Web) seal(purpose string, v any) string {
	b, _ := json.Marshal(v)
	payload := base64.RawURLEncoding.EncodeToString(b)
	return payload + "." + z.mac(purpose, payload)
}

func (z *zer0Web) mac(purpose, payload string) string {
	m := hmac.New(sha256.New, z.key)
	m.Write([]byte("cloud0-" + purpose + "|" + payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (z *zer0Web) open(purpose, value string, v any) bool {
	payload, sig, ok := strings.Cut(value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(z.mac(purpose, payload))) {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(payload)
	return err == nil && json.Unmarshal(b, v) == nil
}

type userSession struct {
	Sub    string `json:"sub"`
	Email  string `json:"email"`
	Name   string `json:"name"`
	Tenant string `json:"tenant"`
	Role   string `json:"role"`
	Exp    int64  `json:"exp"`
}

// session returns the principal of a valid Zer0 session cookie, or nil.
func (z *zer0Web) session(r *http.Request) *principal {
	c, err := r.Cookie(userCookie)
	if err != nil {
		return nil
	}
	var s userSession
	if !z.open("user", c.Value, &s) || !z.now().Before(time.Unix(s.Exp, 0)) ||
		s.Tenant != z.cfg.Zer0Tenant || zer0.RoleRank(s.Role) == 0 || s.Sub == "" {
		return nil
	}
	return &principal{Method: "zer0", Sub: s.Sub, Email: s.Email, Name: s.Name, Tenant: s.Tenant, Role: s.Role}
}

type pendingLogin struct {
	State    string `json:"state"`
	Nonce    string `json:"nonce"`
	Verifier string `json:"verifier"`
	Next     string `json:"next"`
	Exp      int64  `json:"exp"`
}

func (z *zer0Web) setCookie(w http.ResponseWriter, r *http.Request, name, value, path string, ttl time.Duration) {
	c := &http.Cookie{Name: name, Value: value, Path: path, HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode}
	if ttl > 0 {
		c.Expires, c.MaxAge = z.now().Add(ttl), int(ttl/time.Second)
	} else {
		c.Expires, c.MaxAge = time.Unix(0, 0), -1
	}
	http.SetCookie(w, c)
}

// handleStart (GET /auth/zer0/login?next=/app%23cost) sends the browser to
// Zer0's authorization endpoint.
func (z *zer0Web) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, r, nil, ErrMethodNotAllowed())
		return
	}
	p := pendingLogin{State: zer0.RandomToken(), Nonce: zer0.RandomToken(), Verifier: zer0.RandomToken(),
		Next: safeNextPath(r.URL.Query().Get("next")), Exp: z.now().Add(pendingTTL).Unix()}
	u, err := z.verifier.AuthURL(r.Context(), zer0.AuthRequest{ClientID: z.cfg.Zer0ClientID, RedirectURI: z.redirectURI(),
		State: p.State, Nonce: p.Nonce, Verifier: p.Verifier, Tenant: z.cfg.Zer0Tenant})
	if err != nil {
		z.fail(w, r, "unavailable", err)
		return
	}
	z.setCookie(w, r, pendingCookie, z.seal("pending", p), "/auth/zer0/", pendingTTL)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, u, http.StatusFound)
}

// fail logs why sign-in failed (never a token or code) and shows the reason
// on /login.
func (z *zer0Web) fail(w http.ResponseWriter, r *http.Request, reason string, err error) {
	attrs := []any{"reason", reason}
	if err != nil {
		attrs = append(attrs, "err", err.Error())
	}
	z.logger.Warn("zer0 sign-in failed", attrs...)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/login?error="+url.QueryEscape(reason), http.StatusSeeOther)
}

// handleCallback (GET /auth/zer0/callback?code&state) finishes sign-in.
func (z *zer0Web) handleCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, r, nil, ErrMethodNotAllowed())
		return
	}
	var p pendingLogin
	c, cerr := r.Cookie(pendingCookie)
	z.setCookie(w, r, pendingCookie, "", "/auth/zer0/", 0) // one attempt per start
	if cerr != nil || !z.open("pending", c.Value, &p) || !z.now().Before(time.Unix(p.Exp, 0)) {
		z.fail(w, r, "expired", nil)
		return
	}
	q := r.URL.Query()
	if st := q.Get("state"); st == "" || !hmac.Equal([]byte(st), []byte(p.State)) {
		z.fail(w, r, "state", nil)
		return
	}
	if e := q.Get("error"); e != "" {
		z.fail(w, r, "denied", errors.New("zer0 answered error="+truncate(e, 64)))
		return
	}
	code := q.Get("code")
	if code == "" {
		z.fail(w, r, "state", errors.New("no code"))
		return
	}
	raw, err := z.verifier.Exchange(r.Context(), z.cfg.Zer0ClientID, z.cfg.Zer0ClientSecret, code, z.redirectURI(), p.Verifier)
	if err != nil {
		z.fail(w, r, "exchange", err)
		return
	}
	id, err := z.verifier.VerifyIDToken(r.Context(), raw, z.cfg.Zer0ClientID, p.Nonce)
	switch {
	case errors.Is(err, zer0.ErrWrongTenant):
		z.fail(w, r, "tenant", err)
		return
	case err != nil:
		z.fail(w, r, "token", err)
		return
	}
	role := id.Role()
	if role == "" {
		z.logger.Info("zer0 sign-in", "sub", id.Subject, "tenant", id.Tenant, "decision", "refused: no cloud0 role")
		z.fail(w, r, "no_access", nil)
		return
	}
	exp := z.now().Add(userTTL)
	z.setCookie(w, r, userCookie, z.seal("user", userSession{Sub: id.Subject, Email: id.Email, Name: id.Name,
		Tenant: id.Tenant, Role: role, Exp: exp.Unix()}), "/", userTTL)
	z.logger.Info("zer0 sign-in", "sub", id.Subject, "tenant", id.Tenant, "role", role, "decision", "allowed")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, p.Next, http.StatusSeeOther)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// safeNextPath keeps a post-sign-in target on this site: a path starting
// with one "/" (no "//", no backslash, no control characters), not /login or
// /auth/*; "/" and anything else mean the app. Mirrors web/src/lib/login.ts.
func safeNextPath(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsAny(next, "\\") {
		return appPath
	}
	for _, c := range next {
		if c < 0x20 || c == 0x7f {
			return appPath
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return appPath
	}
	if u.Path == "/" || u.Path == "" {
		u.Path = appPath
	}
	if u.Path == "/login" || strings.HasPrefix(u.Path, "/login/") || strings.HasPrefix(u.Path, authPrefix) {
		return appPath
	}
	return u.String()
}
