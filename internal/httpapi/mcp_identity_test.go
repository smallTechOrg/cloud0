package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

// newIdentityFixture is the MCP fixture with Zer0 identity verification on
// (issuer = a fake Zer0 started for the test).
func newIdentityFixture(t *testing.T) (*fixture, *zer0test.Issuer, *time.Time) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, testenv.TempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	is := zer0test.New(t)
	now := phase1Now
	is.Now = func() time.Time { return now }
	cfg := testConfig(t)
	cfg.MCPTokens = []string{"tok"}
	cfg.Zer0Issuer, cfg.Zer0Tenant = is.URL(), zer0test.Tenant
	f := newFixtureOn(t, st, cfg, &fakeSource{rows: phase1Rows}, &now)
	f.refreshWeek(t, "2026-W42")
	return f, is, &now
}

func (f *fixture) mcpIdentity(t *testing.T, identity, body string) map[string]any {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer tok")
	if identity != "" {
		req.Header.Set("X-Zer0-Identity", identity)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("status %d: %s", res.StatusCode, raw)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["error"] != nil {
		t.Fatalf("JSON-RPC error, want a tool result: %v", m["error"])
	}
	return m["result"].(map[string]any)
}

func toolText(r map[string]any) string {
	return r["content"].([]any)[0].(map[string]any)["text"].(string)
}

var listWeeksCall = rpc(5, "tools/call", `{"name":"list_weeks","arguments":{"from":"2026-W41","to":"2026-W42"}}`)

func TestMCPIdentity_Cases(t *testing.T) {
	f, is, _ := newIdentityFixture(t)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	with := func(mut func(map[string]any)) string {
		c := is.IdentityClaims("viewer")
		mut(c)
		return is.Sign(c, nil, "")
	}
	cases := []struct {
		name, token string
		refusal     string // "" = allowed
	}{
		{"valid viewer", is.Identity("viewer"), ""},
		{"valid editor", is.Identity("editor"), ""},
		{"valid admin", is.Identity("admin"), ""},
		{"missing role", is.Identity(), mcpNoAccess},
		{"tenant role only", is.Identity("owner"), mcpNoAccess},
		{"wrong aud", with(func(c map[string]any) { c["aud"] = "sales0" }), mcpBadIdentity},
		{"wrong iss", with(func(c map[string]any) { c["iss"] = "https://zer0.evil.example" }), mcpBadIdentity},
		{"expired", with(func(c map[string]any) {
			c["iat"], c["exp"] = phase1Now.Add(-10*time.Minute).Unix(), phase1Now.Add(-5*time.Minute).Unix()
		}), mcpBadIdentity},
		{"wrong typ", with(func(c map[string]any) { c["typ"] = "id_token" }), mcpBadIdentity},
		{"bad signature", is.Sign(is.IdentityClaims("viewer"), other, ""), mcpBadIdentity},
		{"unknown kid", is.Sign(is.IdentityClaims("viewer"), other, "kid-unknown"), mcpBadIdentity},
		{"wrong tenant", with(func(c map[string]any) { c["tenant"] = "acme" }), mcpOtherTenant},
		{"garbage", "not-a-jwt", mcpBadIdentity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := f.mcpIdentity(t, tc.token, listWeeksCall)
			if tc.refusal == "" {
				if r["isError"] == true {
					t.Fatalf("refused: %s", toolText(r))
				}
				return
			}
			if r["isError"] != true || toolText(r) != tc.refusal {
				t.Fatalf("result = %v, want refusal %q", r, tc.refusal)
			}
		})
	}
	logs := f.logs.String()
	for _, tc := range cases {
		if strings.Contains(logs, tc.token) {
			t.Fatalf("a token was logged (%s)", tc.name)
		}
	}
	if !strings.Contains(logs, `"sub":"u_test1"`) || !strings.Contains(logs, `"tenant":"smalltech"`) || !strings.Contains(logs, `"tool":"list_weeks"`) {
		t.Fatalf("decision log lacks sub/tenant/tool: %s", logs)
	}
}

func TestMCPIdentity_UnknownKidIsRefetched(t *testing.T) {
	f, is, now := newIdentityFixture(t)
	if r := f.mcpIdentity(t, is.Identity("viewer"), listWeeksCall); r["isError"] == true {
		t.Fatalf("first call: %v", toolText(r))
	}
	is.Rotate()                      // Zer0 rotates its signing key; the new kid is not cached yet
	*now = now.Add(15 * time.Second) // past the unknown-kid refetch spacing
	if r := f.mcpIdentity(t, is.Identity("viewer"), listWeeksCall); r["isError"] == true {
		t.Fatalf("after rotation: %v", toolText(r))
	}
	if n := is.JWKSFetches.Load(); n != 2 {
		t.Fatalf("JWKS fetches = %d, want 2", n)
	}
}

func TestMCPIdentity_HeaderMissing(t *testing.T) {
	// Always refused as a tool result; tools/list stays open.
	g, is, _ := newIdentityFixture(t)
	r := g.mcpIdentity(t, "", listWeeksCall)
	if r["isError"] != true || toolText(r) != mcpNoIdentity {
		t.Fatalf("missing identity = %v", r)
	}
	if !strings.Contains(g.logs.String(), `"decision":"refused: identity required"`) {
		t.Fatalf("refusal not logged: %s", g.logs.String())
	}
	if r := g.mcpIdentity(t, "", rpc(6, "tools/list", "")); len(r["tools"].([]any)) != len(mcpTools) {
		t.Fatalf("tools/list filtered: %v", r)
	}
	if r := g.mcpIdentity(t, is.Identity("viewer"), listWeeksCall); r["isError"] == true {
		t.Fatalf("valid identity refused: %v", toolText(r))
	}
	if r := g.mcpIdentity(t, is.Identity(), listWeeksCall); r["isError"] != true {
		t.Fatalf("no role allowed")
	}
}

func TestMCPIdentity_BearerStillRequired(t *testing.T) {
	f, is, _ := newIdentityFixture(t)
	req, _ := http.NewRequest(http.MethodPost, f.srv.URL+"/mcp", strings.NewReader(listWeeksCall))
	req.Header.Set("X-Zer0-Identity", is.Identity("admin"))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatalf("identity without the bearer token: %d, want 401", res.StatusCode)
	}
}

// Without a Zer0 issuer to verify against, every tool call is refused, even
// one carrying an identity (cloud0 serve never starts like this).
func TestMCPIdentity_NoIssuerRefusesEverything(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, testenv.TempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(t)
	cfg.MCPTokens = []string{"tok"}
	now := phase1Now
	f := newFixtureOn(t, st, cfg, &fakeSource{rows: phase1Rows}, &now)
	is := zer0test.New(t)
	if r := f.mcpIdentity(t, "", listWeeksCall); r["isError"] != true || toolText(r) != mcpNoIdentity {
		t.Fatalf("no identity: %v", r)
	}
	if r := f.mcpIdentity(t, is.Identity("admin"), listWeeksCall); r["isError"] != true || toolText(r) != mcpNoIssuer {
		t.Fatalf("identity: %v", r)
	}
}
