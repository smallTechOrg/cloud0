package oidc_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/oidc"
	"github.com/smallTechOrg/cloud0/internal/oidc/oidctest"
)

var now = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

func claims(mod func(map[string]any)) map[string]any {
	c := map[string]any{
		"iss": "https://accounts.google.com", "aud": "https://cloud0.example/api/jobs/spend-check",
		"sub": "123", "email": "scheduler@proj.iam.gserviceaccount.com", "email_verified": true,
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(59 * time.Minute).Unix(),
	}
	if mod != nil {
		mod(c)
	}
	return c
}

func verifier(is *oidctest.Issuer) *oidc.Verifier {
	v := oidc.NewGoogle("https://cloud0.example/api/jobs/spend-check")
	v.JWKSURL = is.URL()
	v.Now = func() time.Time { return now }
	return v
}

func TestVerify(t *testing.T) {
	is := oidctest.New()
	defer is.Close()
	v := verifier(is)
	ctx := context.Background()

	c, err := v.Verify(ctx, is.Sign(claims(nil), nil, ""))
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	if c.Email != "scheduler@proj.iam.gserviceaccount.com" || !c.EmailVerified {
		t.Errorf("claims = %+v", c)
	}
	// Short issuer form and array audience are accepted.
	if _, err := v.Verify(ctx, is.Sign(claims(func(m map[string]any) {
		m["iss"] = "accounts.google.com"
		m["aud"] = []string{"other", "https://cloud0.example/api/jobs/spend-check"}
	}), nil, "")); err != nil {
		t.Errorf("short iss/array aud: %v", err)
	}

	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	bad := map[string]string{
		"wrong audience": is.Sign(claims(func(m map[string]any) { m["aud"] = "https://evil.example" }), nil, ""),
		"wrong issuer":   is.Sign(claims(func(m map[string]any) { m["iss"] = "https://evil.example" }), nil, ""),
		"expired":        is.Sign(claims(func(m map[string]any) { m["exp"] = now.Add(-2 * time.Minute).Unix() }), nil, ""),
		"future iat":     is.Sign(claims(func(m map[string]any) { m["iat"] = now.Add(10 * time.Minute).Unix() }), nil, ""),
		"bad signature":  is.Sign(claims(nil), other, ""),
		"unknown kid":    is.Sign(claims(nil), other, "nope"),
		"garbage":        "a.b.c",
		"not a jwt":      "abc",
		"tampered":       strings.Replace(is.Sign(claims(nil), nil, ""), ".", ".x", 1),
	}
	for name, tok := range bad {
		if _, err := v.Verify(ctx, tok); !errors.Is(err, oidc.ErrInvalidToken) {
			t.Errorf("%s: err = %v, want ErrInvalidToken", name, err)
		}
	}
	// An empty audience never matches, even when configured as "".
	if _, err := oidc.NewGoogle("").Verify(ctx, is.Sign(claims(func(m map[string]any) { m["aud"] = "" }), nil, "")); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Errorf("empty audience accepted: %v", err)
	}
	// Keys are cached: the unknown-kid refetch is rate limited, so only a
	// couple of fetches happen for all the checks above.
	if n := is.Fetches.Load(); n < 1 || n > 2 {
		t.Errorf("jwks fetched %d times", n)
	}
}

func TestVerifyAudienceList(t *testing.T) {
	is := oidctest.New()
	defer is.Close()
	v := oidc.NewGoogle("https://cloud0.example/api/jobs/spend-check", "https://cloud0.example/api/jobs/refresh")
	v.JWKSURL = is.URL()
	v.Now = func() time.Time { return now }
	ctx := context.Background()
	for _, aud := range []string{"https://cloud0.example/api/jobs/spend-check", "https://cloud0.example/api/jobs/refresh"} {
		c, err := v.Verify(ctx, is.Sign(claims(func(m map[string]any) { m["aud"] = aud }), nil, ""))
		if err != nil || c.Audience != aud {
			t.Errorf("%s: %+v %v", aud, c, err)
		}
	}
	if _, err := v.Verify(ctx, is.Sign(claims(func(m map[string]any) { m["aud"] = "https://cloud0.example/api/jobs/other" }), nil, "")); !errors.Is(err, oidc.ErrInvalidToken) {
		t.Errorf("unlisted audience: %v", err)
	}
}
