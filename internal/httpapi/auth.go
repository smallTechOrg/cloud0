package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/smallTechOrg/cloud0/internal/zer0"
)

// Who may do what (spec/api.md → Access). Two ways in, both optional:
//
//   - Zer0 sign-in (auth_zer0.go), when CLOUD0_ZER0_ISSUER, _CLIENT_ID,
//     _CLIENT_SECRET and _TENANT are set: "Sign in with Google" through Zer0,
//     then cloud0's own session cookie carrying the person's cloud0 role
//     (viewer < editor < admin) from Zer0.
//   - The shared password (password.go): alone when Zer0 sign-in is off, else
//     only with CLOUD0_LEGACY_LOGIN=true. A password session is admin.
//
// With neither, there is no gate (local use) and everyone is admin.

const (
	authPrefix      = "/auth/"
	logoutPath      = "/auth/logout"
	zer0StartPath   = "/auth/zer0/login"
	zer0CallbackURL = "/auth/zer0/callback"
	sessionPath     = apiPrefix + "/session"
)

// principal is who a request is from.
type principal struct {
	Method string // "zer0", "password" or "none" (no gate)
	Sub    string
	Email  string
	Name   string
	Tenant string
	Role   string // viewer | editor | admin
}

type principalKey struct{}

func withPrincipal(r *http.Request, p *principal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalKey{}, p))
}

func principalFrom(ctx context.Context) *principal {
	p, _ := ctx.Value(principalKey{}).(*principal)
	return p
}

// requiredRole is the least cloud0 role a gated request needs: admin for
// refreshing BigQuery data, settings, limits and access requests (deciding
// who gets in); viewer for reads (GET/HEAD, and POST /attribution/explain,
// which only explains); editor for everything else that changes state
// (notes, rules, targets, alert and label changes, LLM proposals).
func requiredRole(r *http.Request) string {
	p := path.Clean(r.URL.Path)
	switch {
	case p == accessRequestsPath || strings.HasPrefix(p, accessRequestsPath+"/"):
		return zer0.RoleAdmin
	case p == apiPrefix+"/refresh" && r.Method == http.MethodPost,
		p == apiPrefix+"/settings" && r.Method == http.MethodPut,
		p == apiPrefix+"/limits" && r.Method == http.MethodPut:
		return zer0.RoleAdmin
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return zer0.RoleViewer
	}
	if p == apiPrefix+"/attribution/explain" && r.Method == http.MethodPost {
		return zer0.RoleViewer
	}
	return zer0.RoleEditor
}

// authGate puts everything except the public paths behind a session.
type authGate struct {
	pw  *passwordGate // nil = password sign-in off
	web *zer0Web      // nil = Zer0 sign-in off
}

// identify returns the session's principal, or nil.
func (g *authGate) identify(r *http.Request) *principal {
	if g.web != nil {
		if p := g.web.session(r); p != nil {
			return p
		}
	}
	if g.pw != nil && g.pw.validSession(r) {
		return &principal{Method: "password", Role: zer0.RoleAdmin}
	}
	return nil
}

func isAuthPath(p string) bool {
	return p == logoutPath || p == zer0StartPath || p == zer0CallbackURL
}

func (g *authGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPrefix+"/login" {
			if g.pw == nil { // password sign-in off: an unknown path, as without any gate
				next.ServeHTTP(w, r)
				return
			}
			if r.Method != http.MethodPost {
				writeError(w, r, nil, ErrMethodNotAllowed())
				return
			}
			g.pw.handleLogin(w, r)
			return
		}
		who := g.identify(r)
		// A signed-in browser opening the landing page goes straight to the app.
		if r.URL.Path == "/" && (r.Method == http.MethodGet || r.Method == http.MethodHead) && who != nil {
			http.Redirect(w, r, appPath, http.StatusFound)
			return
		}
		// Job endpoints authenticate with a Google OIDC token of their own.
		// /mcp has its own bearer-token check (mcp.go); it is never open.
		// POST /api/v1/access-requests is the landing page's public form.
		// /auth/* and GET /api/v1/session are how one signs in and out.
		if public(r) || isPublicAccessRequest(r) || isJobPath(r.URL.Path) || r.URL.Path == mcpPath ||
			isAuthPath(r.URL.Path) || r.URL.Path == sessionPath {
			next.ServeHTTP(w, withPrincipal(r, who))
			return
		}
		if who == nil && g.pw != nil && g.pw.basicOK(r) {
			who = &principal{Method: "password", Role: zer0.RoleAdmin}
		}
		if who == nil {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				e := &APIError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in to cloud0 first."}
				writeError(w, r, nil, e.WithHint(g.signInHint()))
				return
			}
			http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
			return
		}
		if need := requiredRole(r); !zer0.AtLeast(who.Role, need) {
			e := &APIError{Status: http.StatusForbidden, Code: "forbidden",
				Message: "This needs the " + need + " role for cloud0; you are " + who.Role + "."}
			writeError(w, r, nil, e.WithHint("Ask a Zer0 admin of your organisation to give you the "+need+" role for cloud0, then sign out and in again."))
			return
		}
		next.ServeHTTP(w, withPrincipal(r, who))
	})
}

func (g *authGate) signInHint() string {
	switch {
	case g.web != nil && g.pw != nil:
		return "Open cloud0 in a browser and sign in with Google, or send the break-glass password with HTTP Basic auth and no username (curl -u :PASSWORD)."
	case g.web != nil:
		return "Open cloud0 in a browser and sign in with Google."
	}
	return "Open cloud0 in a browser and enter the password, or send it with HTTP Basic auth and no username (curl -u :PASSWORD)."
}

// SessionResponse is the body of GET /api/v1/session.
type SessionResponse struct {
	// SignIn lists the ways in this server offers.
	SignIn struct {
		Zer0     bool `json:"zer0"`
		Password bool `json:"password"`
	} `json:"sign_in"`
	SignedIn bool         `json:"signed_in"`
	User     *SessionUser `json:"user"`
}

// SessionUser is the signed-in person ("none" = no gate on this server).
type SessionUser struct {
	Method string `json:"method"`
	Email  string `json:"email,omitempty"`
	Name   string `json:"name,omitempty"`
	Tenant string `json:"tenant,omitempty"`
	Role   string `json:"role"`
}

// handleSession is public: it tells the login page which sign-in to offer
// and the app who is signed in.
func (d Deps) handleSession(w http.ResponseWriter, r *http.Request) *APIError {
	var out SessionResponse
	out.SignIn.Zer0 = d.Config.Zer0WebConfigured()
	out.SignIn.Password = d.Config.PasswordLogin()
	p := principalFrom(r.Context())
	if p == nil && !out.SignIn.Zer0 && !out.SignIn.Password {
		p = &principal{Method: "none", Role: zer0.RoleAdmin}
	}
	if p != nil {
		out.SignedIn = true
		out.User = &SessionUser{Method: p.Method, Email: p.Email, Name: p.Name, Tenant: p.Tenant, Role: p.Role}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}

// handleLogout ends cloud0's own session (whichever kind) and goes to the
// landing page. Zer0's session is untouched: "sign out everywhere" is Zer0's
// /logout.
func (d Deps) handleLogout(w http.ResponseWriter, r *http.Request) *APIError {
	for _, name := range []string{sessionCookie, userCookie} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0),
			HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode})
	}
	if p := principalFrom(r.Context()); p != nil && p.Method == "zer0" {
		d.Logger.Info("zer0 sign-out", "sub", p.Sub, "tenant", p.Tenant)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
