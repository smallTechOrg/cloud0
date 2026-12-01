package zer0_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/zer0"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func setup(t *testing.T) (*zer0test.Issuer, *zer0.Verifier, *time.Time) {
	t.Helper()
	is := zer0test.New(t)
	now := t0
	is.Now = func() time.Time { return now }
	v := zer0.NewVerifier(is.URL(), zer0test.Tenant)
	v.Now = func() time.Time { return now }
	v.MinRefetch = 0
	return is, v, &now
}

func TestVerifyIdentity(t *testing.T) {
	ctx := context.Background()
	is, v, _ := setup(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)

	cases := []struct {
		name   string
		token  func() string
		reject error // nil = accepted
	}{
		{"valid", func() string { return is.Identity("viewer") }, nil},
		{"aud as array", func() string {
			c := is.IdentityClaims("viewer")
			c["aud"] = []string{"sales0", "cloud0"}
			return is.Sign(c, nil, "")
		}, nil},
		{"wrong aud", func() string { c := is.IdentityClaims("viewer"); c["aud"] = "sales0"; return is.Sign(c, nil, "") }, zer0.ErrInvalid},
		{"wrong iss", func() string {
			c := is.IdentityClaims("viewer")
			c["iss"] = "https://evil.example"
			return is.Sign(c, nil, "")
		}, zer0.ErrInvalid},
		{"expired beyond skew", func() string {
			c := is.IdentityClaims("viewer")
			c["iat"], c["exp"] = t0.Add(-5*time.Minute).Unix(), t0.Add(-61*time.Second).Unix()
			return is.Sign(c, nil, "")
		}, zer0.ErrInvalid},
		{"expired within skew", func() string {
			c := is.IdentityClaims("viewer")
			c["iat"], c["exp"] = t0.Add(-4*time.Minute).Unix(), t0.Add(-30*time.Second).Unix()
			return is.Sign(c, nil, "")
		}, nil},
		{"issued in the future", func() string {
			c := is.IdentityClaims("viewer")
			c["iat"], c["exp"] = t0.Add(2*time.Minute).Unix(), t0.Add(6*time.Minute).Unix()
			return is.Sign(c, nil, "")
		}, zer0.ErrInvalid},
		{"lifetime over 300 s", func() string {
			c := is.IdentityClaims("viewer")
			c["exp"] = t0.Add(301 * time.Second).Unix()
			return is.Sign(c, nil, "")
		}, zer0.ErrInvalid},
		{"bad signature (other key, known kid)", func() string { return is.Sign(is.IdentityClaims("viewer"), other, "") }, zer0.ErrInvalid},
		{"tampered signature", func() string {
			tok := is.Identity("viewer")
			return tok[:len(tok)-4] + "AAAA"
		}, zer0.ErrInvalid},
		{"unknown kid", func() string { return is.Sign(is.IdentityClaims("viewer"), other, "kid-nobody") }, zer0.ErrInvalid},
		{"wrong typ", func() string { c := is.IdentityClaims("viewer"); c["typ"] = "JWT"; return is.Sign(c, nil, "") }, zer0.ErrInvalid},
		{"missing typ", func() string { c := is.IdentityClaims("viewer"); delete(c, "typ"); return is.Sign(c, nil, "") }, zer0.ErrInvalid},
		{"wrong tenant", func() string { c := is.IdentityClaims("viewer"); c["tenant"] = "acme"; return is.Sign(c, nil, "") }, zer0.ErrWrongTenant},
		{"missing sub", func() string { c := is.IdentityClaims("viewer"); c["sub"] = ""; return is.Sign(c, nil, "") }, zer0.ErrInvalid},
		{"not a JWT", func() string { return "abc.def" }, zer0.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, err := v.VerifyIdentity(ctx, tc.token())
			if tc.reject == nil {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				if id.Subject != "u_test1" || id.Tenant != zer0test.Tenant || id.Role() != "viewer" || id.Email != "ada@smalltech.in" {
					t.Fatalf("identity = %+v", id)
				}
				return
			}
			if !errors.Is(err, tc.reject) {
				t.Fatalf("err = %v, want %v", err, tc.reject)
			}
		})
	}
}

func TestVerify_RolesViewerEditorAdmin(t *testing.T) {
	ctx := context.Background()
	is, v, _ := setup(t)
	for _, tc := range []struct {
		roles               []string
		viewer, editor, adm bool
	}{
		{nil, false, false, false},
		{[]string{"owner"}, false, false, false}, // tenant roles are not agent roles
		{[]string{"viewer"}, true, false, false},
		{[]string{"editor"}, true, true, false},
		{[]string{"viewer", "admin"}, true, true, true},
	} {
		id, err := v.VerifyIdentity(ctx, is.Identity(tc.roles...))
		if err != nil {
			t.Fatal(err)
		}
		if id.Has("viewer") != tc.viewer || id.Has("editor") != tc.editor || id.Has("admin") != tc.adm {
			t.Errorf("roles %v: viewer=%v editor=%v admin=%v", tc.roles, id.Has("viewer"), id.Has("editor"), id.Has("admin"))
		}
	}
}

func TestVerify_CachesKeysAndRefetchesOnUnknownKid(t *testing.T) {
	ctx := context.Background()
	is, v, now := setup(t)
	for i := 0; i < 3; i++ {
		if _, err := v.VerifyIdentity(ctx, is.Identity("viewer")); err != nil {
			t.Fatal(err)
		}
	}
	if n := is.JWKSFetches.Load(); n != 1 {
		t.Fatalf("JWKS fetched %d times for 3 tokens, want 1 (cached)", n)
	}
	if n := is.DiscoveryFetches.Load(); n != 1 {
		t.Fatalf("discovery fetched %d times, want 1", n)
	}
	// Zer0 rotates its key: the new kid is unknown, so cloud0 refetches once.
	is.Rotate()
	if _, err := v.VerifyIdentity(ctx, is.Identity("viewer")); err != nil {
		t.Fatalf("after rotation: %v", err)
	}
	if n := is.JWKSFetches.Load(); n != 2 {
		t.Fatalf("JWKS fetched %d times after rotation, want 2", n)
	}
	// Keys expire after at most an hour.
	*now = now.Add(61 * time.Minute)
	if _, err := v.VerifyIdentity(ctx, is.Identity("viewer")); err != nil {
		t.Fatal(err)
	}
	if n := is.JWKSFetches.Load(); n != 3 {
		t.Fatalf("JWKS fetched %d times after an hour, want 3", n)
	}
}

func TestVerify_UnknownKidRefetchIsRateLimited(t *testing.T) {
	ctx := context.Background()
	is, v, _ := setup(t)
	v.MinRefetch = time.Minute
	if _, err := v.VerifyIdentity(ctx, is.Identity("viewer")); err != nil {
		t.Fatal(err)
	}
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	for i := 0; i < 5; i++ {
		if _, err := v.VerifyIdentity(ctx, is.Sign(is.IdentityClaims("viewer"), other, "made-up")); !errors.Is(err, zer0.ErrInvalid) {
			t.Fatalf("err = %v", err)
		}
	}
	if n := is.JWKSFetches.Load(); n != 1 {
		t.Fatalf("JWKS fetched %d times, want 1 (made-up kids must not hammer Zer0)", n)
	}
}

func TestVerify_IssuerDown(t *testing.T) {
	is, _, _ := setup(t)
	v := zer0.NewVerifier("http://127.0.0.1:1", "smalltech")
	_, err := v.VerifyIdentity(context.Background(), is.Identity("viewer"))
	if !errors.Is(err, zer0.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestVerifyIDToken(t *testing.T) {
	ctx := context.Background()
	is, v, _ := setup(t)
	if id, err := v.VerifyIDToken(ctx, is.Sign(is.IDTokenClaims("n1", "editor"), nil, ""), "cloud0", "n1"); err != nil || id.Role() != "editor" {
		t.Fatalf("valid: %+v %v", id, err)
	}
	if _, err := v.VerifyIDToken(ctx, is.Sign(is.IDTokenClaims("n1", "editor"), nil, ""), "cloud0", "n2"); !errors.Is(err, zer0.ErrInvalid) {
		t.Fatalf("nonce mismatch: %v", err)
	}
	if _, err := v.VerifyIDToken(ctx, is.Sign(is.IDTokenClaims("", "editor"), nil, ""), "cloud0", ""); !errors.Is(err, zer0.ErrInvalid) {
		t.Fatalf("empty nonce: %v", err)
	}
	if _, err := v.VerifyIDToken(ctx, is.Sign(is.IDTokenClaims("n1", "editor"), nil, ""), "other-client", "n1"); !errors.Is(err, zer0.ErrInvalid) {
		t.Fatalf("wrong client id: %v", err)
	}
	c := is.IDTokenClaims("n1", "editor")
	c["tenant"] = "acme"
	if _, err := v.VerifyIDToken(ctx, is.Sign(c, nil, ""), "cloud0", "n1"); !errors.Is(err, zer0.ErrWrongTenant) {
		t.Fatalf("wrong tenant: %v", err)
	}
	// An identity token is not accepted as an ID token.
	c = is.IdentityClaims("editor")
	c["nonce"] = "n1"
	if _, err := v.VerifyIDToken(ctx, is.Sign(c, nil, ""), "cloud0", "n1"); !errors.Is(err, zer0.ErrInvalid) {
		t.Fatalf("identity token as ID token: %v", err)
	}
	// And an ID token is not an identity token (no typ).
	if _, err := v.VerifyIdentity(ctx, is.Sign(is.IDTokenClaims("n1", "editor"), nil, "")); !errors.Is(err, zer0.ErrInvalid) {
		t.Fatalf("ID token as identity token: %v", err)
	}
}

func TestAuthURLAndExchange(t *testing.T) {
	ctx := context.Background()
	is, v, _ := setup(t)
	verifier := zer0.RandomToken()
	u, err := v.AuthURL(ctx, zer0.AuthRequest{ClientID: "cloud0", RedirectURI: "https://cloud0.test/auth/zer0/callback",
		State: "st", Nonce: "no", Verifier: verifier, Tenant: "smalltech"})
	if err != nil {
		t.Fatal(err)
	}
	pu, _ := url.Parse(u)
	q := pu.Query()
	want := map[string]string{"response_type": "code", "client_id": "cloud0", "redirect_uri": "https://cloud0.test/auth/zer0/callback",
		"scope": "openid email profile", "state": "st", "nonce": "no", "code_challenge": zer0.Challenge(verifier),
		"code_challenge_method": "S256", "tenant": "smalltech"}
	for k, w := range want {
		if q.Get(k) != w {
			t.Errorf("%s = %q, want %q", k, q.Get(k), w)
		}
	}
	if pu.Path != "/authorize" || q.Get("code_challenge") == verifier {
		t.Errorf("url %s", u)
	}

	grant := zer0test.Grant{RedirectURI: "https://cloud0.test/auth/zer0/callback", Challenge: zer0.Challenge(verifier),
		Claims: is.IDTokenClaims("no", "viewer")}
	is.IssueCode("c1", grant)
	raw, err := v.Exchange(ctx, zer0test.ClientID, zer0test.ClientSecret, "c1", grant.RedirectURI, verifier)
	if err != nil || raw == "" {
		t.Fatalf("exchange: %q %v", raw, err)
	}
	// One-time code.
	if _, err := v.Exchange(ctx, zer0test.ClientID, zer0test.ClientSecret, "c1", grant.RedirectURI, verifier); !errors.Is(err, zer0.ErrExchange) {
		t.Fatalf("reused code: %v", err)
	}
	// PKCE: a different verifier is refused.
	is.IssueCode("c2", grant)
	if _, err := v.Exchange(ctx, zer0test.ClientID, zer0test.ClientSecret, "c2", grant.RedirectURI, zer0.RandomToken()); !errors.Is(err, zer0.ErrExchange) {
		t.Fatalf("wrong verifier: %v", err)
	}
	// Wrong client secret.
	is.IssueCode("c3", grant)
	if _, err := v.Exchange(ctx, zer0test.ClientID, "nope", "c3", grant.RedirectURI, verifier); !errors.Is(err, zer0.ErrExchange) {
		t.Fatalf("wrong secret: %v", err)
	}
	// Token endpoint down.
	is.FailTokenEndpoint(true)
	is.IssueCode("c4", grant)
	if _, err := v.Exchange(ctx, zer0test.ClientID, zer0test.ClientSecret, "c4", grant.RedirectURI, verifier); !errors.Is(err, zer0.ErrExchange) {
		t.Fatalf("server error: %v", err)
	}
}

func TestRoleHelpers(t *testing.T) {
	if zer0.Highest([]string{"viewer", "admin", "editor"}) != "admin" || zer0.Highest([]string{"owner"}) != "" {
		t.Fatal("Highest")
	}
	if !zer0.AtLeast("admin", "editor") || zer0.AtLeast("viewer", "editor") || zer0.AtLeast("", "viewer") {
		t.Fatal("AtLeast")
	}
}
