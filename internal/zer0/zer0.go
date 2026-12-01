// Package zer0 verifies the tokens Zer0 (the identity hub) issues for cloud0,
// following the Zer0 identity contract v1: the X-Zer0-Identity JWT on MCP
// calls (section A) and the OIDC ID token of web sign-in (section B). Both are
// RS256 JWTs signed with a key published at the issuer's JWKS, found through
// OIDC discovery. Stdlib only. Tokens are never logged.
package zer0

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Contract constants.
const (
	// Agent is cloud0's name in Zer0: the `aud` of identity tokens.
	Agent = "cloud0"
	// IdentityHeader carries the identity JWT on MCP calls.
	IdentityHeader = "X-Zer0-Identity"
	// IdentityType is the `typ` claim of identity tokens.
	IdentityType = "zer0-identity"

	Skew            = 60 * time.Second
	maxIdentityLife = 300 * time.Second
	maxIDTokenLife  = 10 * time.Minute
	maxKeyTTL       = time.Hour
	discoveryTTL    = time.Hour
	maxBodyBytes    = 1 << 20
	// DefaultMinRefetch spaces JWKS refetches caused by unknown key ids, so a
	// stream of tokens with made-up kids cannot hammer the issuer.
	DefaultMinRefetch = 10 * time.Second
)

// Roles, lowest first.
const (
	RoleViewer = "viewer"
	RoleEditor = "editor"
	RoleAdmin  = "admin"
)

// RoleRank orders roles (viewer < editor < admin); unknown roles are 0.
func RoleRank(role string) int {
	switch role {
	case RoleViewer:
		return 1
	case RoleEditor:
		return 2
	case RoleAdmin:
		return 3
	}
	return 0
}

// Highest is the highest known role in roles, or "" when there is none.
func Highest(roles []string) string {
	best := ""
	for _, r := range roles {
		if RoleRank(r) > RoleRank(best) {
			best = r
		}
	}
	return best
}

// AtLeast reports whether role is min or higher.
func AtLeast(role, min string) bool { return RoleRank(role) > 0 && RoleRank(role) >= RoleRank(min) }

// Failure kinds. Every verification error wraps exactly one of them.
var (
	// ErrInvalid: malformed, badly signed, wrong issuer/audience/type, expired, ...
	ErrInvalid = errors.New("zer0: invalid token")
	// ErrWrongTenant: a valid token for another tenant than this deployment serves.
	ErrWrongTenant = errors.New("zer0: wrong tenant")
	// ErrUnavailable: discovery or JWKS could not be fetched.
	ErrUnavailable = errors.New("zer0: issuer unavailable")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Identity is the verified person behind a token.
type Identity struct {
	Subject     string
	Email       string
	Name        string
	Tenant      string
	Roles       []string
	SlackUserID string
	IssuedAt    time.Time
	Expiry      time.Time
}

// Role is the person's highest role for cloud0 ("" = none).
func (id Identity) Role() string { return Highest(id.Roles) }

// Has reports whether the person holds min or a higher role.
func (id Identity) Has(min string) bool { return AtLeast(id.Role(), min) }

// Discovery is the part of the OIDC discovery document cloud0 uses.
type Discovery struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

// Verifier checks Zer0 tokens for one issuer and one tenant. The discovery
// document and the JWKS are cached (keys for the response's max-age, at most
// 1 h); a token naming an unknown key id triggers one refetch, at most every
// MinRefetch. Safe for concurrent use.
type Verifier struct {
	Issuer     string // exact `iss`, no trailing slash
	Tenant     string // the only tenant accepted
	HTTP       *http.Client
	Now        func() time.Time
	MinRefetch time.Duration

	mu        sync.Mutex
	disc      *Discovery
	discAt    time.Time
	keys      map[string]*rsa.PublicKey
	keysUntil time.Time
	lastFetch time.Time
}

// NewVerifier returns a Verifier with production defaults.
func NewVerifier(issuer, tenant string) *Verifier {
	return &Verifier{Issuer: strings.TrimRight(issuer, "/"), Tenant: tenant,
		HTTP: &http.Client{Timeout: 10 * time.Second}, Now: time.Now, MinRefetch: DefaultMinRefetch}
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

func (v *Verifier) client() *http.Client {
	if v.HTTP != nil {
		return v.HTTP
	}
	return http.DefaultClient
}

// Discovery returns the issuer's discovery document (cached for an hour).
func (v *Verifier) Discovery(ctx context.Context) (Discovery, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.discoveryLocked(ctx)
}

func (v *Verifier) discoveryLocked(ctx context.Context) (Discovery, error) {
	now := v.now()
	if v.disc != nil && now.Sub(v.discAt) < discoveryTTL {
		return *v.disc, nil
	}
	var d Discovery
	if _, err := v.getJSON(ctx, v.Issuer+"/.well-known/openid-configuration", &d); err != nil {
		if v.disc != nil { // keep serving the last good document
			return *v.disc, nil
		}
		return Discovery{}, err
	}
	if strings.TrimRight(d.Issuer, "/") != v.Issuer {
		return Discovery{}, fmt.Errorf("%w: discovery issuer %q does not match %q", ErrUnavailable, d.Issuer, v.Issuer)
	}
	if d.JWKSURI == "" || d.AuthorizationEndpoint == "" || d.TokenEndpoint == "" {
		return Discovery{}, fmt.Errorf("%w: discovery document is incomplete", ErrUnavailable)
	}
	v.disc, v.discAt = &d, now
	return d, nil
}

func (v *Verifier) getJSON(ctx context.Context, url string, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: GET %s: HTTP %d", ErrUnavailable, url, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(out); err != nil {
		return nil, fmt.Errorf("%w: decode %s: %v", ErrUnavailable, url, err)
	}
	return resp.Header, nil
}

// key returns the public key for kid, fetching the JWKS when the cache is
// empty or expired, or once (rate-limited) when kid is unknown.
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if k, ok := v.keys[kid]; ok && now.Before(v.keysUntil) {
		return k, nil
	}
	expired := v.keys == nil || !now.Before(v.keysUntil)
	if expired || now.Sub(v.lastFetch) >= v.MinRefetch {
		if err := v.fetchKeys(ctx, now); err != nil && v.keys == nil {
			return nil, err
		}
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	return nil, invalid("unknown signing key")
}

type jwks struct {
	Keys []struct {
		Kid string `json:"kid"`
		Kty string `json:"kty"`
		Use string `json:"use"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (v *Verifier) fetchKeys(ctx context.Context, now time.Time) error {
	v.lastFetch = now
	d, err := v.discoveryLocked(ctx)
	if err != nil {
		return err
	}
	var set jwks
	hdr, err := v.getJSON(ctx, d.JWKSURI, &set)
	if err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(eb) == 0 || len(eb) > 4 || len(nb) < 256 {
			continue // malformed, or an RSA key under 2048 bits
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}
	}
	v.keys = keys
	v.keysUntil = now.Add(maxAge(hdr.Get("Cache-Control")))
	return nil
}

func maxAge(cc string) time.Duration {
	for _, part := range strings.Split(cc, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if s, ok := strings.CutPrefix(part, "max-age="); ok {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				return min(time.Duration(n)*time.Second, maxKeyTTL)
			}
		}
	}
	return maxKeyTTL
}

type claims struct {
	Iss         string          `json:"iss"`
	Aud         json.RawMessage `json:"aud"`
	Sub         string          `json:"sub"`
	Email       string          `json:"email"`
	Name        string          `json:"name"`
	Tenant      string          `json:"tenant"`
	Roles       []string        `json:"roles"`
	SlackUserID string          `json:"slack_user_id"`
	Typ         string          `json:"typ"`
	Nonce       string          `json:"nonce"`
	Iat         json.Number     `json:"iat"`
	Exp         json.Number     `json:"exp"`
}

// parse checks the signature and the claims both token kinds share (iss, aud,
// exp, iat, lifetime, sub, tenant) and returns the claims.
func (v *Verifier) parse(ctx context.Context, raw, audience string, maxLife time.Duration) (claims, Identity, error) {
	var c claims
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return c, Identity{}, invalid("not a JWT")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return c, Identity{}, invalid("bad header encoding")
	}
	var h struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &h); err != nil {
		return c, Identity{}, invalid("bad header")
	}
	if h.Alg != "RS256" {
		return c, Identity{}, invalid("unsupported alg %q", h.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return c, Identity{}, invalid("bad signature encoding")
	}
	key, err := v.key(ctx, h.Kid)
	if err != nil {
		return c, Identity{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig); err != nil {
		return c, Identity{}, invalid("signature does not verify")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c, Identity{}, invalid("bad payload encoding")
	}
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if err := dec.Decode(&c); err != nil {
		return c, Identity{}, invalid("bad payload")
	}
	if strings.TrimRight(c.Iss, "/") != v.Issuer || c.Iss == "" {
		return c, Identity{}, invalid("issuer %q is not accepted", c.Iss)
	}
	auds, ok := audiences(c.Aud)
	if !ok || !slices.Contains(auds, audience) {
		return c, Identity{}, invalid("audience is not %q", audience)
	}
	exp, err1 := c.Exp.Int64()
	iat, err2 := c.Iat.Int64()
	if err1 != nil || err2 != nil {
		return c, Identity{}, invalid("exp/iat missing")
	}
	id := Identity{Subject: c.Sub, Email: c.Email, Name: c.Name, Tenant: c.Tenant, Roles: c.Roles,
		SlackUserID: c.SlackUserID, IssuedAt: time.Unix(iat, 0).UTC(), Expiry: time.Unix(exp, 0).UTC()}
	now := v.now()
	if !now.Before(id.Expiry.Add(Skew)) {
		return c, Identity{}, invalid("token expired")
	}
	if id.IssuedAt.After(now.Add(Skew)) {
		return c, Identity{}, invalid("token issued in the future")
	}
	if id.Expiry.Sub(id.IssuedAt) > maxLife || id.Expiry.Before(id.IssuedAt) {
		return c, Identity{}, invalid("token lifetime longer than %s", maxLife)
	}
	if c.Sub == "" {
		return c, Identity{}, invalid("sub missing")
	}
	if c.Tenant != v.Tenant {
		return c, Identity{}, fmt.Errorf("%w: token is for tenant %q, this cloud0 serves %q", ErrWrongTenant, c.Tenant, v.Tenant)
	}
	return c, id, nil
}

// VerifyIdentity checks an X-Zer0-Identity token (contract section A):
// signature, iss, aud = cloud0, exp/iat (60 s skew, lifetime ≤ 300 s),
// typ = zer0-identity and tenant. Roles are returned, not enforced.
func (v *Verifier) VerifyIdentity(ctx context.Context, raw string) (Identity, error) {
	c, id, err := v.parse(ctx, raw, Agent, maxIdentityLife)
	if err != nil {
		return Identity{}, err
	}
	if c.Typ != IdentityType {
		return Identity{}, invalid("typ is not %q", IdentityType)
	}
	return id, nil
}

// VerifyIDToken checks a web sign-in ID token (contract section B): as
// VerifyIdentity but aud = clientID, lifetime ≤ 10 min, no typ, and the nonce
// must equal the one sent with the authorization request.
func (v *Verifier) VerifyIDToken(ctx context.Context, raw, clientID, nonce string) (Identity, error) {
	c, id, err := v.parse(ctx, raw, clientID, maxIDTokenLife)
	if err != nil {
		return Identity{}, err
	}
	if c.Typ == IdentityType {
		return Identity{}, invalid("an identity token is not an ID token")
	}
	if nonce == "" || c.Nonce != nonce {
		return Identity{}, invalid("nonce does not match")
	}
	return id, nil
}

func audiences(raw json.RawMessage) ([]string, bool) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, true
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many, true
	}
	return nil, false
}
