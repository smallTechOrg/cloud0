package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
)

func newMCPFixture(t *testing.T, tokens []string, password string) *fixture {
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
	cfg := testConfig(t)
	cfg.MCPTokens = tokens
	cfg.Password = password
	now := phase1Now
	f := newFixtureOn(t, st, cfg, &fakeSource{rows: phase1Rows}, &now)
	if password != "" { // the refresh API would be behind the login gate; no data needed for auth tests
		return f
	}
	f.refreshWeek(t, "2026-W41")
	f.refreshWeek(t, "2026-W42")
	if _, err := store.UpsertAnnotation(ctx, st.DB, isoweek.MustParse("2026-W42"), "Load test week", now); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) mcp(t *testing.T, token, method, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, f.srv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var m map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("not JSON: %q", raw)
		}
	}
	return res, m
}

func rpc(id int, method, params string) string {
	if params == "" {
		params = "{}"
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": json.RawMessage(params)})
	return string(b)
}

func TestMCP_Auth(t *testing.T) {
	disabled := newMCPFixture(t, nil, "")
	res, m := disabled.mcp(t, "anything", http.MethodPost, rpc(1, "ping", ""))
	if res.StatusCode != 401 || m["error"] == nil || m["jsonrpc"] != "2.0" {
		t.Fatalf("disabled: %d %v", res.StatusCode, m)
	}

	// Password set: /mcp bypasses the login gate but never the bearer check.
	f := newMCPFixture(t, []string{"tok-a", "tok-b"}, "s3cret-password")
	for _, tok := range []string{"", "wrong", "tok-"} {
		res, m := f.mcp(t, tok, http.MethodPost, rpc(1, "ping", ""))
		if res.StatusCode != 401 || m["error"] == nil {
			t.Fatalf("token %q: %d %v", tok, res.StatusCode, m)
		}
	}
	for _, tok := range []string{"tok-a", "tok-b"} {
		if res, _ := f.mcp(t, tok, http.MethodPost, rpc(1, "ping", "")); res.StatusCode != 200 {
			t.Fatalf("token %q: %d", tok, res.StatusCode)
		}
	}
	// The cloud0 password is not an MCP credential, and other routes stay gated.
	if res, _ := f.mcp(t, "s3cret-password", http.MethodPost, rpc(1, "ping", "")); res.StatusCode != 401 {
		t.Fatalf("password accepted as MCP token: %d", res.StatusCode)
	}
	if res, _, _ := f.doJSON(t, http.MethodGet, "/api/v1/cost/table", ""); res.StatusCode != 401 {
		t.Fatalf("api not gated: %d", res.StatusCode)
	}
}

func TestMCP_Protocol(t *testing.T) {
	f := newMCPFixture(t, []string{"tok"}, "")
	if res, _ := f.mcp(t, "tok", http.MethodGet, ""); res.StatusCode != 405 {
		t.Fatalf("GET: %d", res.StatusCode)
	}
	for ver, want := range map[string]string{"2025-03-26": "2025-03-26", "2025-06-18": "2025-06-18", "1999-01-01": "2025-06-18"} {
		_, m := f.mcp(t, "tok", http.MethodPost, rpc(1, "initialize", `{"protocolVersion":"`+ver+`"}`))
		r := m["result"].(map[string]any)
		if r["protocolVersion"] != want || r["serverInfo"].(map[string]any)["name"] != "cloud0" {
			t.Fatalf("initialize %s: %v", ver, r)
		}
		if _, ok := r["capabilities"].(map[string]any)["tools"]; !ok {
			t.Fatal("no tools capability")
		}
	}
	res, _ := f.mcp(t, "tok", http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if res.StatusCode != 202 {
		t.Fatalf("notification: %d", res.StatusCode)
	}
	if res, _ := f.mcp(t, "tok", http.MethodPost, `[{"jsonrpc":"2.0","id":1,"method":"ping"}]`); res.StatusCode != 400 {
		t.Fatalf("batch: %d", res.StatusCode)
	}
	if res, _ := f.mcp(t, "tok", http.MethodPost, `nope`); res.StatusCode != 400 {
		t.Fatalf("garbage: %d", res.StatusCode)
	}
	_, m := f.mcp(t, "tok", http.MethodPost, rpc(2, "nope/method", ""))
	if m["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method: %v", m)
	}

	_, m = f.mcp(t, "tok", http.MethodPost, rpc(3, "tools/list", ""))
	tools := m["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("tools = %d", len(tools))
	}
	for _, x := range tools {
		tool := x.(map[string]any)
		ann := tool["annotations"].(map[string]any)
		if ann["readOnlyHint"] != true || tool["inputSchema"] == nil || tool["description"] == "" {
			t.Fatalf("tool %v lacks readOnlyHint/inputSchema/description", tool["name"])
		}
	}
}

func (f *fixture) callTool(t *testing.T, name, args string) map[string]any {
	t.Helper()
	_, m := f.mcp(t, "tok", http.MethodPost, rpc(9, "tools/call", `{"name":"`+name+`","arguments":`+args+`}`))
	if m["error"] != nil {
		t.Fatalf("%s: rpc error %v", name, m["error"])
	}
	return m["result"].(map[string]any)
}

func TestMCP_ToolsHappyPath(t *testing.T) {
	f := newMCPFixture(t, []string{"tok"}, "")

	r := f.callTool(t, "list_weeks", `{"from":"2026-W41","to":"2026-W43","audience":{"members":[]},"asker_slack_id":"U1"}`)
	if r["isError"] == true {
		t.Fatalf("list_weeks: %v", r)
	}
	sc := r["structuredContent"].(map[string]any)
	weeks := sc["weeks"].([]any)
	if len(weeks) != 3 || weeks[0].(map[string]any)["week"] != "2026-W43" || weeks[1].(map[string]any)["week"] != "2026-W42" {
		t.Fatalf("weeks = %v", weeks)
	}
	if weeks[0].(map[string]any)["available"] != false || weeks[1].(map[string]any)["available"] != true {
		t.Fatalf("availability = %v", weeks)
	}
	text := r["content"].([]any)[0].(map[string]any)["text"].(string)
	var again map[string]any
	if err := json.Unmarshal([]byte(text), &again); err != nil || len(again["weeks"].([]any)) != 3 {
		t.Fatalf("text content is not the structured JSON: %v", err)
	}

	r = f.callTool(t, "get_weekly_costs", `{"week":"2026-W42"}`)
	sc = r["structuredContent"].(map[string]any)
	total := sc["total"].(map[string]any)
	// W42 net: 150+30-10+20+60+90-30+5 = 315
	if num(total["net"]) != 315 || sc["note"] != "Load test week" {
		t.Fatalf("total/note = %v / %v", total, sc["note"])
	}
	svcs := sc["services"].([]any)
	if len(svcs) == 0 || svcs[0].(map[string]any)["service"] == nil {
		t.Fatalf("services = %v", svcs)
	}
	for i := 1; i < len(svcs); i++ {
		if num(svcs[i].(map[string]any)["net"]) > num(svcs[i-1].(map[string]any)["net"]) {
			t.Fatalf("services not sorted by net: %v", svcs)
		}
	}

	r = f.callTool(t, "get_weekly_costs", `{"week":"2026-W43"}`)
	if sc = r["structuredContent"].(map[string]any); sc["available"] != false || sc["message"] == nil {
		t.Fatalf("empty week = %v", sc)
	}

	r = f.callTool(t, "get_anomalies", `{"from":"2026-W41","to":"2026-W42"}`)
	if r["isError"] == true || r["structuredContent"].(map[string]any)["flagged_weeks"] == nil {
		t.Fatalf("anomalies = %v", r)
	}

	r = f.callTool(t, "get_notes", `{"from":"2026-W40","to":"2026-W44"}`)
	notes := r["structuredContent"].(map[string]any)["notes"].([]any)
	if len(notes) != 1 || notes[0].(map[string]any)["week"] != "2026-W42" {
		t.Fatalf("notes = %v", notes)
	}
}

func TestMCP_ToolErrors(t *testing.T) {
	f := newMCPFixture(t, []string{"tok"}, "")
	for name, c := range map[string]struct{ tool, args string }{
		"missing week":    {"get_weekly_costs", `{}`},
		"bad week":        {"get_weekly_costs", `{"week":"2026W42"}`},
		"future week":     {"get_weekly_costs", `{"week":"2027-W10"}`},
		"bad scope":       {"list_weeks", `{"scope":"project-z"}`},
		"bad limit":       {"list_weeks", `{"limit":500}`},
		"wrong type":      {"get_anomalies", `{"from":42}`},
		"range too large": {"list_weeks", `{"from":"2026-W18","to":"2026-W44","limit":1}`},
		"args not object": {"get_notes", `[1]`},
	} {
		r := f.callTool(t, c.tool, c.args)
		if name == "range too large" {
			// 27 weeks is within the bound: must succeed.
			if r["isError"] == true {
				t.Fatalf("%s: %v", name, r)
			}
			continue
		}
		if r["isError"] != true || r["content"].([]any)[0].(map[string]any)["text"] == "" {
			t.Fatalf("%s: want isError, got %v", name, r)
		}
	}
	_, m := f.mcp(t, "tok", http.MethodPost, rpc(1, "tools/call", `{"name":"nope"}`))
	if m["error"].(map[string]any)["code"].(float64) != -32602 {
		t.Fatalf("unknown tool: %v", m)
	}
}
