// Package oidctest signs fake Google ID tokens and serves their JWKS from an
// httptest server, for tests of code that verifies them.
package oidctest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
)

// Issuer is a fake key pair plus a JWKS endpoint serving its public key.
type Issuer struct {
	Key    *rsa.PrivateKey
	Kid    string
	Server *httptest.Server
	// Fetches counts JWKS requests.
	Fetches atomic.Int64
}

// New starts the JWKS server; call Close when done.
func New() *Issuer {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	is := &Issuer{Key: k, Kid: "test-kid"}
	is.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		is.Fetches.Add(1)
		e := big.NewInt(int64(k.PublicKey.E)).Bytes()
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": is.Kid, "kty": "RSA", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(k.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(e),
		}}})
	}))
	return is
}

// Close stops the JWKS server.
func (is *Issuer) Close() { is.Server.Close() }

// URL is the JWKS URL.
func (is *Issuer) URL() string { return is.Server.URL }

// Sign returns a compact RS256 JWT of claims signed with key (nil = is.Key)
// under kid (empty = is.Kid).
func (is *Issuer) Sign(claims map[string]any, key *rsa.PrivateKey, kid string) string {
	if key == nil {
		key = is.Key
	}
	if kid == "" {
		kid = is.Kid
	}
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
