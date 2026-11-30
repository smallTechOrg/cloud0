// Package oidc verifies Google-signed OIDC ID tokens (for example the ones
// Cloud Scheduler attaches with --oidc-service-account-email): RS256
// signature against Google's JWKS, issuer, audience and expiry. Stdlib only.
package oidc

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

// GoogleJWKSURL serves Google's current ID-token signing keys.
const GoogleJWKSURL = "https://www.googleapis.com/oauth2/v3/certs"

// GoogleIssuers are the iss values Google uses for ID tokens.
var GoogleIssuers = []string{"https://accounts.google.com", "accounts.google.com"}

// ErrInvalidToken wraps every verification failure.
var ErrInvalidToken = errors.New("oidc: invalid token")

const (
	defaultSkew     = 60 * time.Second
	defaultKeyTTL   = time.Hour
	minRefetchDelay = 30 * time.Second
	maxJWKSBytes    = 1 << 20
)

// Claims are the verified fields of an ID token.
type Claims struct {
	Issuer        string
	Audience      string
	Subject       string
	Email         string
	EmailVerified bool
	IssuedAt      time.Time
	Expiry        time.Time
}

// Verifier checks ID tokens for a set of accepted audiences (a token is
// accepted when one of its "aud" values is one of them). Keys are cached for the
// Cache-Control max-age of the JWKS response (1 h when absent) and
// refetched early when a token names an unknown key id.
type Verifier struct {
	Audiences []string
	Issuers   []string
	JWKSURL   string
	HTTP      *http.Client
	Now       func() time.Time
	Skew      time.Duration

	mu        sync.Mutex
	keys      map[string]*rsa.PublicKey
	expires   time.Time
	lastFetch time.Time
}

// NewGoogle returns a Verifier for Google ID tokens accepting the given
// audiences (empty strings are ignored).
func NewGoogle(audiences ...string) *Verifier {
	return &Verifier{Audiences: audiences, Issuers: GoogleIssuers, JWKSURL: GoogleJWKSURL,
		HTTP: &http.Client{Timeout: 10 * time.Second}, Now: time.Now, Skew: defaultSkew}
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidToken, fmt.Sprintf(format, a...))
}

type header struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	Typ string `json:"typ"`
}

type rawClaims struct {
	Iss           string          `json:"iss"`
	Aud           json.RawMessage `json:"aud"`
	Sub           string          `json:"sub"`
	Email         string          `json:"email"`
	EmailVerified json.RawMessage `json:"email_verified"`
	Iat           json.Number     `json:"iat"`
	Exp           json.Number     `json:"exp"`
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Verify checks raw (a compact JWS) and returns its claims.
func (v *Verifier) Verify(ctx context.Context, raw string) (Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return Claims{}, invalid("not a JWT")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Claims{}, invalid("bad header encoding")
	}
	var h header
	if err := json.Unmarshal(hb, &h); err != nil {
		return Claims{}, invalid("bad header")
	}
	if h.Alg != "RS256" {
		return Claims{}, invalid("unsupported alg %q", h.Alg)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Claims{}, invalid("bad signature encoding")
	}
	key, err := v.key(ctx, h.Kid)
	if err != nil {
		return Claims{}, err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], sig); err != nil {
		return Claims{}, invalid("signature does not verify")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, invalid("bad payload encoding")
	}
	var rc rawClaims
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if err := dec.Decode(&rc); err != nil {
		return Claims{}, invalid("bad payload")
	}
	c := Claims{Issuer: rc.Iss, Subject: rc.Sub, Email: rc.Email}
	okIss := false
	for _, i := range v.Issuers {
		if rc.Iss == i {
			okIss = true
		}
	}
	if !okIss {
		return Claims{}, invalid("issuer %q is not accepted", rc.Iss)
	}
	auds, err := audiences(rc.Aud)
	if err != nil {
		return Claims{}, err
	}
	okAud := false
	for _, a := range auds {
		if a != "" && !okAud && slices.Contains(v.Audiences, a) {
			okAud, c.Audience = true, a
		}
	}
	if !okAud {
		return Claims{}, invalid("audience does not match")
	}
	exp, err1 := rc.Exp.Int64()
	iat, err2 := rc.Iat.Int64()
	if err1 != nil || err2 != nil {
		return Claims{}, invalid("exp/iat missing")
	}
	c.Expiry, c.IssuedAt = time.Unix(exp, 0).UTC(), time.Unix(iat, 0).UTC()
	skew := v.Skew
	now := v.now()
	if !now.Before(c.Expiry.Add(skew)) {
		return Claims{}, invalid("token expired")
	}
	if c.IssuedAt.After(now.Add(skew)) {
		return Claims{}, invalid("token issued in the future")
	}
	c.EmailVerified = boolish(rc.EmailVerified)
	return c, nil
}

func audiences(raw json.RawMessage) ([]string, error) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}, nil
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many, nil
	}
	return nil, invalid("aud missing")
}

func boolish(raw json.RawMessage) bool {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	var s string
	return json.Unmarshal(raw, &s) == nil && strings.EqualFold(s, "true")
}

// key returns the public key for kid, (re)fetching the JWKS when the cache
// expired or the kid is unknown (at most every minRefetchDelay).
func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if k, ok := v.keys[kid]; ok && now.Before(v.expires) {
		return k, nil
	}
	if v.keys == nil || !now.Before(v.expires) || now.Sub(v.lastFetch) >= minRefetchDelay {
		if err := v.fetch(ctx, now); err != nil && v.keys == nil {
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
		Alg string `json:"alg"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (v *Verifier) fetch(ctx context.Context, now time.Time) error {
	v.lastFetch = now
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.JWKSURL, nil)
	if err != nil {
		return fmt.Errorf("oidc: jwks request: %w", err)
	}
	client := v.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("oidc: fetch jwks: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("oidc: fetch jwks: HTTP %d", resp.StatusCode)
	}
	var set jwks
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJWKSBytes)).Decode(&set); err != nil {
		return fmt.Errorf("oidc: decode jwks: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(eb) == 0 || len(eb) > 4 {
			continue
		}
		e := 0
		for _, b := range eb {
			e = e<<8 | int(b)
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(nb), E: e}
	}
	v.keys = keys
	v.expires = now.Add(maxAge(resp.Header.Get("Cache-Control")))
	return nil
}

func maxAge(cc string) time.Duration {
	for _, part := range strings.Split(cc, ",") {
		part = strings.TrimSpace(strings.ToLower(part))
		if s, ok := strings.CutPrefix(part, "max-age="); ok {
			if n, err := strconv.Atoi(s); err == nil && n > 0 {
				return time.Duration(n) * time.Second
			}
		}
	}
	return defaultKeyTTL
}
