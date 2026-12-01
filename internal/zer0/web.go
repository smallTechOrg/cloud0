package zer0

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// ErrExchange wraps every failure of the authorization-code exchange.
var ErrExchange = errors.New("zer0: code exchange failed")

// RandomToken is 32 random bytes, base64url: used for state, nonce and the
// PKCE code verifier (43 characters, within RFC 7636's 43–128).
func RandomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("zer0: crypto/rand: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Challenge is the PKCE S256 code challenge of verifier.
func Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// AuthRequest is one authorization request (contract section B, step 1).
type AuthRequest struct {
	ClientID, RedirectURI, State, Nonce, Verifier, Tenant string
}

// AuthURL is the authorization endpoint URL the browser is sent to.
func (v *Verifier) AuthURL(ctx context.Context, a AuthRequest) (string, error) {
	d, err := v.Discovery(ctx)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(d.AuthorizationEndpoint)
	if err != nil {
		return "", fmt.Errorf("%w: authorization_endpoint: %v", ErrUnavailable, err)
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", a.ClientID)
	q.Set("redirect_uri", a.RedirectURI)
	q.Set("scope", "openid email profile")
	q.Set("state", a.State)
	q.Set("nonce", a.Nonce)
	q.Set("code_challenge", Challenge(a.Verifier))
	q.Set("code_challenge_method", "S256")
	if a.Tenant != "" {
		q.Set("tenant", a.Tenant)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Exchange trades an authorization code for the ID token at the token
// endpoint (client_secret_basic, grant_type=authorization_code, PKCE
// code_verifier). It returns the raw id_token, still to be verified.
func (v *Verifier) Exchange(ctx context.Context, clientID, clientSecret, code, redirectURI, verifier string) (string, error) {
	d, err := v.Discovery(ctx)
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrExchange, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// RFC 6749 §2.3.1: both parts form-encoded before Basic.
	req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(clientSecret))
	resp, err := v.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrExchange, err)
	}
	defer resp.Body.Close()
	var body struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, maxBodyBytes)).Decode(&body)
	if resp.StatusCode != http.StatusOK {
		reason := body.Error
		if reason == "" {
			reason = "no error code"
		}
		return "", fmt.Errorf("%w: HTTP %d (%s)", ErrExchange, resp.StatusCode, reason)
	}
	if body.IDToken == "" {
		return "", fmt.Errorf("%w: no id_token in the response", ErrExchange)
	}
	return body.IDToken, nil
}
