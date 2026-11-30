package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// tokenRefreshMargin: a cached installation token is replaced when it has
// less than this left.
const tokenRefreshMargin = 5 * time.Minute

// parseKey decodes a PKCS#1 or PKCS#8 RSA private key. Errors never include key bytes.
func parseKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("github: app private key is not PEM")
	}
	switch block.Type {
	case "RSA PRIVATE KEY":
		k, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("github: app private key is not a valid PKCS#1 RSA key")
		}
		return k, nil
	case "PRIVATE KEY":
		k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("github: app private key is not a valid PKCS#8 key")
		}
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("github: app private key is not an RSA key")
		}
		return rk, nil
	}
	return nil, fmt.Errorf("github: unsupported PEM block %q (want RSA PRIVATE KEY or PRIVATE KEY)", block.Type)
}

// appJWT signs the App JWT (RS256): iat = now-60s, exp = now+9min, iss = app id.
func appJWT(key *rsa.PrivateKey, appID int64, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{
		"iat": now.Add(-60 * time.Second).Unix(),
		"exp": now.Add(9 * time.Minute).Unix(),
		"iss": strconv.FormatInt(appID, 10),
	})
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("github: sign app JWT failed")
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

type tokenSource struct {
	c              *Client
	appID          int64
	installationID int64
	key            *rsa.PrivateKey

	mu      sync.Mutex
	tok     string
	expires time.Time
}

// token returns a cached installation token, minting a new one when it is
// missing or within tokenRefreshMargin of expiry.
func (t *tokenSource) token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.c.now()
	if t.tok != "" && now.Add(tokenRefreshMargin).Before(t.expires) {
		return t.tok, nil
	}
	jwt, err := appJWT(t.key, t.appID, now)
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	path := "/app/installations/" + strconv.FormatInt(t.installationID, 10) + "/access_tokens"
	if err := t.c.send(ctx, http.MethodPost, path, "Bearer "+jwt, nil, &out); err != nil {
		return "", fmt.Errorf("github: installation token: %w", err)
	}
	if out.Token == "" {
		return "", errors.New("github: installation token: empty token in response")
	}
	if out.ExpiresAt.IsZero() {
		out.ExpiresAt = now.Add(time.Hour)
	}
	t.tok, t.expires = out.Token, out.ExpiresAt
	return t.tok, nil
}
