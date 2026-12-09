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

// Who may do what (spec/api.md → Access). There is one way in: "Sign in with
// Google" through Zer0 (auth_zer0.go), then cloud0's own session cookie
// carrying the person's cloud0 role (viewer < editor < admin) from Zer0.
// cloud0 serve refuses to start without the Zer0 settings; a handler built
// without them lets nobody in. Service callers authenticate on their own
// paths: Cloud Scheduler on /api/jobs/* (Google OIDC, jobs.go) and Zer0 on
// /mcp (bearer token plus X-Zer0-Identity, mcp.go).

const (
	authPrefix      = "/auth/"
	logoutPath      = "/auth/logout"
	zer0StartPath   = "/auth/zer0/login"
	zer0CallbackURL = "/auth/zer0/callback"
	sessionPath     = apiPrefix + "/session"
	// appPath is where the dashboard lives; / is the public landing page.
	appPath = "/app"
)

// principal is who a request is from.
type principal struct {
	Method string // "zer0"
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

// authGate puts everything except the public paths behind a Zer0 session.
type authGate struct {
	web *zer0Web // nil = Zer0 sign-in not configured: nobody signs in
}

// testPrincipal, when set, is who every request is from on a handler built
// without Zer0 sign-in. Only this package's tests set it (TestMain),
// so handler tests need no Zer0 session; it is nil in every binary.
var testPrincipal *principal

// identify returns the session's principal, or nil.
func (g *authGate) identify(r *http.Request) *principal {
	if g.web != nil {
		return g.web.session(r)
	}
	return testPrincipal
}

func isAuthPath(p string) bool {
	return p == logoutPath || p == zer0StartPath || p == zer0CallbackURL
}

// public is what needs no session: the landing page at / (index.html, its
// RSC payloads index.txt and the root-level __next.*.txt files), the sign-in
// page (login.html, login.txt, login/*), the static assets, the icon and
// robots.txt. The app itself (/app) and everything else stay gated.
func public(r *http.Request) bool {
	p := r.URL.Path
	if path.Clean(p) != p {
		return false // "/_next/../app" and the like: the mux redirects to the clean path first
	}
	switch p {
	case "/", "/index.html", "/index.txt", "/login", "/login.html", "/login.txt", "/robots.txt", "/favicon.ico", "/icon.svg":
		return true
	}
	if strings.HasPrefix(p, "/__next.") && !strings.Contains(p[1:], "/") {
		return true
	}
	return strings.HasPrefix(p, "/login/") || strings.HasPrefix(p, "/_next/")
}

// isJobPath reports whether p is under /api/jobs/ (handled by jobs.go, which
// verifies a Google OIDC ID token instead of a sign-in session).
func isJobPath(p string) bool { return strings.HasPrefix(path.Clean(p), jobsPrefix+"/") }

func (g *authGate) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		// GET /health is the public probe (status and deployed commit only).
		if public(r) || isPublicAccessRequest(r) || isJobPath(r.URL.Path) || r.URL.Path == mcpPath ||
			isAuthPath(r.URL.Path) || r.URL.Path == sessionPath || r.URL.Path == healthPath {
			next.ServeHTTP(w, withPrincipal(r, who))
			return
		}
		if who == nil {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				e := &APIError{Status: http.StatusUnauthorized, Code: "unauthorized", Message: "Sign in to cloud0 first."}
				writeError(w, r, nil, e.WithHint("Open cloud0 in a browser and sign in with Google."))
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

// SessionResponse is the body of GET /api/v1/session.
type SessionResponse struct {
	// SignIn lists the ways in this server offers: only "Sign in with
	// Google" through Zer0, true on every server that is serving.
	SignIn struct {
		Zer0 bool `json:"zer0"`
	} `json:"sign_in"`
	SignedIn bool         `json:"signed_in"`
	User     *SessionUser `json:"user"`
}

// SessionUser is the signed-in person.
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
	if p := principalFrom(r.Context()); p != nil {
		out.SignedIn = true
		out.User = &SessionUser{Method: p.Method, Email: p.Email, Name: p.Name, Tenant: p.Tenant, Role: p.Role}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
	return nil
}

// handleLogout ends cloud0's own session and goes to the
// landing page. Zer0's session is untouched: "sign out everywhere" is Zer0's
// /logout.
func (d Deps) handleLogout(w http.ResponseWriter, r *http.Request) *APIError {
	http.SetCookie(w, &http.Cookie{Name: userCookie, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0),
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode})
	if p := principalFrom(r.Context()); p != nil && p.Method == "zer0" {
		d.Logger.Info("zer0 sign-out", "sub", p.Sub, "tenant", p.Tenant)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
	return nil
}

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}
