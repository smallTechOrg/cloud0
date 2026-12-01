// Package zer0test is a fake Zer0 issuer for tests: an RSA key generated in
// the test, OIDC discovery, JWKS and a token endpoint served from an httptest
// server, and helpers to mint identity and ID tokens.
package zer0test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"time"
)

const (
	ClientID     = "cloud0"
	ClientSecret = "test-client-secret"
	Tenant       = "smalltech"
)

// Grant is what an authorization code stands for at the fake token endpoint.
type Grant struct {
	RedirectURI string
	Challenge   string // PKCE S256 challenge from the authorization request
	Claims      map[string]any
}

// Issuer is the fake Zer0.
type Issuer struct {
	Server *httptest.Server
	// Now is the clock tokens are minted with (default time.Now).
	Now func() time.Time

	mu     sync.Mutex
	keys   map[string]*rsa.PrivateKey // kid -> key, all published
	kid    string                     // current signing kid
	codes  map[string]Grant
	failOn bool // token endpoint answers 500

	JWKSFetches      atomic.Int64
	DiscoveryFetches atomic.Int64
	TokenCalls       atomic.Int64
}

// New starts the fake issuer; it is closed when the test ends.
func New(t interface{ Cleanup(func()) }) *Issuer {
	is := &Issuer{keys: map[string]*rsa.PrivateKey{}, codes: map[string]Grant{}, Now: time.Now}
	is.Rotate()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		is.DiscoveryFetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 is.URL(),
			"authorization_endpoint": is.URL() + "/authorize",
			"token_endpoint":         is.URL() + "/token",
			"jwks_uri":               is.URL() + "/.well-known/jwks.json",
		})
	})
	mux.HandleFunc("GET /.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		is.JWKSFetches.Add(1)
		is.mu.Lock()
		var keys []map[string]string
		for kid, k := range is.keys {
			keys = append(keys, map[string]string{"kid": kid, "kty": "RSA", "alg": "RS256", "use": "sig",
				"n": base64.RawURLEncoding.EncodeToString(k.PublicKey.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.PublicKey.E)).Bytes())})
		}
		is.mu.Unlock()
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	})
	mux.HandleFunc("POST /token", is.token)
	is.Server = httptest.NewServer(mux)
	t.Cleanup(is.Server.Close)
	return is
}

// URL is the issuer (`iss`).
func (is *Issuer) URL() string { return is.Server.URL }

// Rotate adds a new signing key (published in the JWKS) and makes it current.
// It returns the new kid.
func (is *Issuer) Rotate() string {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	is.mu.Lock()
	defer is.mu.Unlock()
	is.kid = fmt.Sprintf("kid-%d", len(is.keys)+1)
	is.keys[is.kid] = k
	return is.kid
}

// FailTokenEndpoint makes the token endpoint answer 500.
func (is *Issuer) FailTokenEndpoint(fail bool) {
	is.mu.Lock()
	is.failOn = fail
	is.mu.Unlock()
}

// Sign signs claims with the current key, or with key/kid when given.
func (is *Issuer) Sign(claims map[string]any, key *rsa.PrivateKey, kid string) string {
	is.mu.Lock()
	if key == nil {
		key = is.keys[is.kid]
	}
	if kid == "" {
		kid = is.kid
	}
	is.mu.Unlock()
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	p, _ := json.Marshal(claims)
	in := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p)
	d := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
	if err != nil {
		panic(err)
	}
	return in + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// IdentityClaims are valid X-Zer0-Identity claims for roles; override fields
// in the returned map to make them invalid.
func (is *Issuer) IdentityClaims(roles ...string) map[string]any {
	now := is.Now()
	return map[string]any{
		"iss": is.URL(), "aud": "cloud0", "sub": "u_test1", "email": "ada@smalltech.in", "name": "Ada Lovelace",
		"tenant": Tenant, "roles": roles, "typ": "zer0-identity",
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": "j-" + fmt.Sprint(now.UnixNano()),
	}
}

// IDTokenClaims are valid ID-token claims for nonce and roles.
func (is *Issuer) IDTokenClaims(nonce string, roles ...string) map[string]any {
	now := is.Now()
	return map[string]any{
		"iss": is.URL(), "aud": ClientID, "sub": "u_test1", "email": "ada@smalltech.in", "email_verified": true,
		"name": "Ada Lovelace", "picture": "", "nonce": nonce, "tenant": Tenant, "roles": roles,
		"iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(),
	}
}

// Identity mints a valid identity token for roles.
func (is *Issuer) Identity(roles ...string) string {
	return is.Sign(is.IdentityClaims(roles...), nil, "")
}

// IssueCode registers a one-time authorization code.
func (is *Issuer) IssueCode(code string, g Grant) {
	is.mu.Lock()
	is.codes[code] = g
	is.mu.Unlock()
}

func tokenError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func (is *Issuer) token(w http.ResponseWriter, r *http.Request) {
	is.TokenCalls.Add(1)
	is.mu.Lock()
	fail := is.failOn
	is.mu.Unlock()
	if fail {
		tokenError(w, http.StatusInternalServerError, "server_error")
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok || id != ClientID || secret != ClientSecret {
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "authorization_code" {
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	code := r.PostForm.Get("code")
	is.mu.Lock()
	g, found := is.codes[code]
	delete(is.codes, code) // one-time
	is.mu.Unlock()
	if !found || r.PostForm.Get("redirect_uri") != g.RedirectURI {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	h := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(h[:]) != g.Challenge {
		tokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id_token": is.Sign(g.Claims, nil, ""), "token_type": "Bearer", "expires_in": 600})
}
