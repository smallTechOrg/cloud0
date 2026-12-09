package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/smallTechOrg/cloud0/internal/billing"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
	"github.com/smallTechOrg/cloud0/internal/testenv"
	"github.com/smallTechOrg/cloud0/internal/zer0/zer0test"
)

// newMCPFixture runs cloud0 with a fake Zer0 to verify X-Zer0-Identity
// (f.mcp sends a viewer identity); gated also turns Zer0 sign-in on, so the
// rest of the API needs a session.
func newMCPFixture(t *testing.T, tokens []string, gated bool) *fixture {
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
	now := phase1Now
	is := zer0test.New(t)
	is.Now = func() time.Time { return now }
	cfg.Zer0Issuer, cfg.Zer0Tenant = is.URL(), zer0test.Tenant
	if gated {
		cfg.Zer0ClientID, cfg.Zer0ClientSecret, cfg.PublicURL = zer0test.ClientID, zer0test.ClientSecret, webPublicURL
	}
	f := newFixtureOn(t, st, cfg, &fakeSource{rows: phase1Rows}, &now)
	f.zer0 = is
	if gated { // the refresh API is behind the sign-in gate; no data needed for auth tests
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
	if f.zer0 != nil {
		req.Header.Set("X-Zer0-Identity", f.zer0.Identity("viewer"))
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
	disabled := newMCPFixture(t, nil, false)
	res, m := disabled.mcp(t, "anything", http.MethodPost, rpc(1, "ping", ""))
	if res.StatusCode != 401 || m["error"] == nil || m["jsonrpc"] != "2.0" {
		t.Fatalf("disabled: %d %v", res.StatusCode, m)
	}

	// Sign-in gate on: /mcp bypasses it but never the bearer check.
	f := newMCPFixture(t, []string{"tok-a", "tok-b"}, true)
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
	// Other routes stay gated.
	if res, _, _ := f.doJSON(t, http.MethodGet, "/api/v1/cost/table", ""); res.StatusCode != 401 {
		t.Fatalf("api not gated: %d", res.StatusCode)
	}
}

func TestMCP_Protocol(t *testing.T) {
	f := newMCPFixture(t, []string{"tok"}, false)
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
	if len(tools) != len(mcpAllCalls)+len(mcpWriteTools) {
		t.Fatalf("tools = %d", len(tools))
	}
	for _, x := range tools {
		tool := x.(map[string]any)
		if tool["inputSchema"] == nil || tool["description"] == "" {
			t.Fatalf("tool %v lacks inputSchema/description", tool["name"])
		}
		ann, _ := tool["annotations"].(map[string]any)
		if mcpWriteTools[tool["name"].(string)] {
			// A write must not claim readOnlyHint: Zer0 confirms it with the person.
			if _, set := ann["readOnlyHint"]; set {
				t.Fatalf("write tool %v sets readOnlyHint", tool["name"])
			}
			props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			if props["asker_slack_id"] == nil {
				t.Fatalf("write tool %v does not declare asker_slack_id", tool["name"])
			}
		} else if ann["readOnlyHint"] != true {
			t.Fatalf("read tool %v lacks readOnlyHint", tool["name"])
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
	f := newMCPFixture(t, []string{"tok"}, false)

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
	f := newMCPFixture(t, []string{"tok"}, false)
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

// mcpRichRows adds two labelled Cloud Run services to the Phase 1 dataset.
// W41 net 150 (api 10); W42 net 348 (api 30-5, worker 8).
func mcpRichRows() []billing.Row {
	run := func(week, svc, app string, gross, credits float64) billing.Row {
		r := fakeRow(week, "project-a", "Cloud Run", "CPU Allocation Time", strp("projects/1/locations/us/services/"+svc), gross, credits)
		r.LabelsJSON = strp(`[{"key":"app","value":"` + app + `"}]`)
		return r
	}
	return append(append([]billing.Row{}, phase1Rows...),
		run("2026-W41", "api", "web", 10, 0), run("2026-W42", "api", "web", 30, -5), run("2026-W42", "worker", "batch", 8, 0))
}

// newMCPRichFixture is the MCP fixture with attribution wired (bdFakeEngine),
// the richer dataset for W41 and W42, and an optional CLOUD0_PUBLIC_URL.
func newMCPRichFixture(t *testing.T, publicURL string) *fixture {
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
	cfg.MCPTokens, cfg.PublicURL = []string{"tok"}, publicURL
	now := phase1Now
	is := zer0test.New(t)
	is.Now = func() time.Time { return now }
	cfg.Zer0Issuer, cfg.Zer0Tenant = is.URL(), zer0test.Tenant
	src := &fakeSource{rows: mcpRichRows()}
	f := newFixtureOn(t, st, cfg, src, &now)
	f.zer0 = is
	f.deps.Attribution = bdDeps()
	f.srv.Close()
	f.srv = httptest.NewServer(NewHandler(f.deps))
	t.Cleanup(f.srv.Close)
	f.refreshWeek(t, "2026-W41")
	f.refreshWeek(t, "2026-W42")
	t.Cleanup(func() { // MCP is snapshot-only: the tools must never have fetched
		if src.calls != 2 {
			t.Errorf("billing source fetched %d times, want only the 2 fixture refreshes", src.calls)
		}
	})
	return f
}

// okTool calls a tool and returns its structuredContent, failing on isError.
func (f *fixture) okTool(t *testing.T, name, args string) map[string]any {
	t.Helper()
	r := f.callTool(t, name, args)
	if r["isError"] == true {
		t.Fatalf("%s %s: %v", name, args, r["content"])
	}
	return r["structuredContent"].(map[string]any)
}

// errTool calls a tool and returns the isError text.
func (f *fixture) errTool(t *testing.T, name, args string) string {
	t.Helper()
	r := f.callTool(t, name, args)
	if r["isError"] != true {
		t.Fatalf("%s %s: want isError, got %v", name, args, r)
	}
	return r["content"].([]any)[0].(map[string]any)["text"].(string)
}

func itemsBy(t *testing.T, list any) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, x := range list.([]any) {
		m := x.(map[string]any)
		out[m["name"].(string)] = m
	}
	return out
}

// eq reports whether a JSON value is the number want.
func eq(a any, want float64) bool {
	f, ok := a.(float64)
	return ok && math.Abs(f-want) < 1e-6
}

var mcpAllCalls = map[string]string{
	"list_weeks":         `{"from":"2026-W41","to":"2026-W42"}`,
	"get_weekly_costs":   `{"week":"2026-W42"}`,
	"get_cost_breakdown": `{"week":"2026-W42","by":"project"}`,
	"get_cost_trend":     `{"name":"Cloud SQL","from":"2026-W41","to":"2026-W42"}`,
	"get_top_movers":     `{"week":"2026-W42"}`,
	"get_anomalies":      `{"from":"2026-W41","to":"2026-W42"}`,
	"get_notes":          `{"from":"2026-W41","to":"2026-W42"}`,
}

func TestMCP_URL(t *testing.T) {
	with := newMCPRichFixture(t, "https://cloud0.example.com")
	without := newMCPRichFixture(t, "")
	_, m := with.mcp(t, "tok", http.MethodPost, rpc(3, "tools/list", ""))
	tools := m["result"].(map[string]any)["tools"].([]any)
	if len(tools) != len(mcpAllCalls)+len(mcpWriteTools) {
		t.Fatalf("tools = %d, calls = %d", len(tools), len(mcpAllCalls))
	}
	for _, x := range tools {
		tool := x.(map[string]any)
		name := tool["name"].(string)
		if mcpWriteTools[name] {
			continue // mcp_write_test.go
		}
		if !strings.Contains(tool["description"].(string), "`url`") {
			t.Errorf("%s: description does not mention the dashboard link", name)
		}
		if got := with.okTool(t, name, mcpAllCalls[name])["url"]; got != "https://cloud0.example.com/#cost" {
			t.Errorf("%s: url = %v", name, got)
		}
		if sc := without.okTool(t, name, mcpAllCalls[name]); sc["url"] != nil {
			t.Errorf("%s: url without CLOUD0_PUBLIC_URL = %v", name, sc["url"])
		}
	}
	// Failures carry no link.
	if r := with.callTool(t, "get_weekly_costs", `{}`); r["isError"] != true || r["structuredContent"] != nil {
		t.Fatalf("error result = %v", r)
	}
}

func TestMCP_CreditsAndProvenance(t *testing.T) {
	f := newMCPRichFixture(t, "")
	for name, args := range map[string]string{
		"get_weekly_costs":   `{"week":"2026-W42"}`,
		"get_cost_breakdown": `{"week":"2026-W42","by":"sku"}`,
		"get_top_movers":     `{"week":"2026-W42","by":"project"}`,
	} {
		sc := f.okTool(t, name, args)
		// W42: gross 393, credits -45 (vm-b -10, LB -30, api -5), net 348.
		cr := sc["credits"].(map[string]any)
		if !eq(cr["gross"], 393) || !eq(cr["credits"], -45) || !eq(cr["net"], 348) || !eq(cr["credits_pct_of_gross"], 45.0/393*100) {
			t.Errorf("%s: credits = %v", name, cr)
		}
		snap := sc["snapshot"].(map[string]any)
		src := snap["source"].(map[string]any)
		if snap["fetched_at"] != "2026-10-26T09:00:00Z" || snap["status_at_fetch"] != "final" || snap["stale"] != false ||
			num(snap["run_id"]) == 0 || snap["formula"] == "" || len(snap["projects"].([]any)) != 2 ||
			src["job_id"] != "job-fake-1" || src["name"] == "" || !eq(snap["all_projects_total"].(map[string]any)["net"], 348) {
			t.Errorf("%s: snapshot = %v", name, snap)
		}
		if strings.Contains(strings.ToLower(f.callTool(t, name, args)["content"].([]any)[0].(map[string]any)["text"].(string)), "select ") {
			t.Errorf("%s: result leaks the SQL text", name)
		}
	}
	most := f.okTool(t, "get_weekly_costs", `{"week":"2026-W42"}`)["credits"].(map[string]any)["most_credited"].([]any)
	if len(most) != 3 || !eq(most[0].(map[string]any)["credits"], -30) || most[0].(map[string]any)["service"] == nil {
		t.Fatalf("most_credited = %v", most)
	}
	// Multi-week results name the snapshot behind each week.
	wk := f.okTool(t, "list_weeks", `{"from":"2026-W42","to":"2026-W42"}`)["weeks"].([]any)[0].(map[string]any)
	if s := wk["snapshot"].(map[string]any); s["fetched_at"] == nil || num(s["run_id"]) == 0 || !eq(wk["total"].(map[string]any)["credits"], -45) {
		t.Fatalf("list_weeks week = %v", wk)
	}
}

func TestMCP_CostBreakdown(t *testing.T) {
	f := newMCPRichFixture(t, "")

	sc := f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"project"}`)
	it := itemsBy(t, sc["items"])
	if len(it) != 2 || !eq(it["project-a"]["net"], 228) || !eq(it["project-b"]["net"], 120) || !eq(sc["total"].(map[string]any)["net"], 348) {
		t.Fatalf("by project = %v", sc["items"])
	}
	if sc["items"].([]any)[0].(map[string]any)["name"] != "project-a" || sc["by"] != "project" || sc["items_truncated"] != false {
		t.Fatalf("by project order/meta = %v", sc)
	}
	// project-a W41: 100 + 10 = 110 → +118.
	if !eq(it["project-a"]["delta_abs"], 118) {
		t.Fatalf("project delta = %v", it["project-a"])
	}

	// Service (default) agrees with get_weekly_costs.
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42"}`)
	svc := itemsBy(t, sc["items"])
	weekly := f.okTool(t, "get_weekly_costs", `{"week":"2026-W42"}`)
	for _, x := range weekly["services"].([]any) {
		s := x.(map[string]any)
		if num(s["net"]) != 0 && !eq(svc[s["service"].(string)]["net"], num(s["net"])) {
			t.Fatalf("service %v: breakdown %v", s, svc)
		}
	}
	compute := ""
	for name, m := range svc {
		if eq(m["net"], 190) {
			compute = name
		}
	}
	if compute == "" {
		t.Fatalf("no 190 service in %v", svc)
	}

	// SKU inside a service (by column label and by raw description), then resources inside the SKU.
	for _, name := range []string{compute, "compute engine"} {
		sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","service":"`+name+`"}`)
		it = itemsBy(t, sc["items"])
		if len(it) != 2 || !eq(it["N1 Core"]["net"], 170) || !eq(it["PD Capacity"]["net"], 20) || it["N1 Core"]["service"] != "Compute Engine" ||
			!eq(sc["total"].(map[string]any)["net"], 190) || sc["filter"].(map[string]any)["service"] != name {
			t.Fatalf("sku in %q = %v", name, sc)
		}
	}
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"resource","service":"Compute Engine","sku":"n1 core"}`)
	it = itemsBy(t, sc["items"])
	if len(it) != 2 || !eq(it["projects/1/instances/vm-a"]["net"], 150) || !eq(it["projects/1/instances/vm-b"]["net"], 20) ||
		it["projects/1/instances/vm-b"]["project"] != "project-a" || !eq(it["projects/1/instances/vm-b"]["credits"], -10) {
		t.Fatalf("resources = %v", sc["items"])
	}
	// Scope narrows to one project.
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","scope":"project-b"}`)
	if it = itemsBy(t, sc["items"]); len(it) != 2 || !eq(sc["total"].(map[string]any)["net"], 120) {
		t.Fatalf("scoped skus = %v", sc["items"])
	}

	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"cloud_run_service"}`)
	it = itemsBy(t, sc["items"])
	if len(it) != 2 || !eq(it["api"]["net"], 25) || !eq(it["api"]["delta_abs"], 15) || !eq(it["api"]["delta_pct"], 150) ||
		!eq(it["worker"]["net"], 8) || it["worker"]["project"] != "project-a" || !eq(sc["total"].(map[string]any)["net"], 33) {
		t.Fatalf("cloud run = %v", sc["items"])
	}

	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"label","label_key":"app"}`)
	it = itemsBy(t, sc["items"])
	if len(it) != 3 || !eq(it["web"]["net"], 25) || !eq(it["batch"]["net"], 8) || !eq(it["(no label)"]["net"], 315) || sc["labels_captured"] != true {
		t.Fatalf("label app = %v", sc)
	}
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"label","label_key":"team"}`)
	if it = itemsBy(t, sc["items"]); len(it) != 1 || !eq(it["(no label)"]["net"], 348) {
		t.Fatalf("label team = %v", sc["items"])
	}

	// Product / environment come from the attribution engine (bdFakeEngine).
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"product"}`)
	it = itemsBy(t, sc["items"])
	if !eq(it["alpha"]["net"], 170) || !eq(it["beta"]["net"], 60) || it["alpha"]["kind"] != "product" || !eq(sc["total"].(map[string]any)["net"], 348) {
		t.Fatalf("by product = %v", sc["items"])
	}
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"environment"}`)
	if it = itemsBy(t, sc["items"]); !eq(it["prod"]["net"], 210) || !eq(it["dev"]["net"], 20) {
		t.Fatalf("by environment = %v", sc["items"])
	}

	// Bounded: the rest is summed in `other` so the total still reconciles.
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","top":2}`)
	other := sc["other"].(map[string]any)
	if len(sc["items"].([]any)) != 2 || sc["items_truncated"] != true || num(sc["item_count"]) != 6 || num(other["count"]) != 4 {
		t.Fatalf("truncated = %v", sc)
	}
	// `limit` is the standard name; `top` stays as an alias. `truncated` mirrors items_truncated.
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","limit":3,"top":1}`)
	if len(sc["items"].([]any)) != 3 || sc["truncated"] != true || num(sc["item_count"]) != 6 {
		t.Fatalf("limit = %v", sc)
	}
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","limit":50}`)
	if len(sc["items"].([]any)) != 6 || sc["truncated"] != false || sc["other"] != nil {
		t.Fatalf("limit 50 = %v", sc)
	}
	if msg := f.errTool(t, "get_cost_breakdown", `{"week":"2026-W42","limit":51}`); !strings.Contains(msg, "limit must be an integer from 1 to 50") {
		t.Fatalf("limit 51: %s", msg)
	}
	sc = f.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"sku","top":2}`)
	other = sc["other"].(map[string]any)
	sum := num(other["net"])
	for _, x := range sc["items"].([]any) {
		sum += num(x.(map[string]any)["net"])
	}
	if !eq(sum, 348) {
		t.Fatalf("items + other = %v, want 348", sum)
	}

	// Default week = last complete week (W43), which has no snapshot.
	sc = f.okTool(t, "get_cost_breakdown", `{"by":"project"}`)
	if sc["week"] != "2026-W43" || sc["available"] != false || sc["message"] == nil || len(sc["items"].([]any)) != 0 || sc["snapshot"] != nil {
		t.Fatalf("default week = %v", sc)
	}
}

func TestMCP_CostTrend(t *testing.T) {
	f := newMCPRichFixture(t, "")
	sc := f.okTool(t, "get_cost_trend", `{"name":"cloud sql","from":"2026-W41","to":"2026-W43"}`)
	pts := sc["points"].([]any)
	p := func(i int) map[string]any { return pts[i].(map[string]any) }
	if len(pts) != 3 || p(0)["week"] != "2026-W43" || p(0)["available"] != false || p(0)["net"] != nil ||
		!eq(p(1)["net"], 60) || !eq(p(1)["delta_abs"], 20) || !eq(p(1)["delta_pct"], 50) || p(1)["snapshot"].(map[string]any)["fetched_at"] == nil ||
		!eq(p(2)["net"], 40) {
		t.Fatalf("points = %v", pts)
	}
	sum := sc["summary"].(map[string]any)
	ch := sum["change"].(map[string]any)
	if num(sum["weeks_with_data"]) != 2 || !eq(sum["total"].(map[string]any)["net"], 100) || !eq(sum["average_net"], 50) ||
		sum["min"].(map[string]any)["week"] != "2026-W41" || sum["max"].(map[string]any)["week"] != "2026-W42" ||
		ch["from_week"] != "2026-W41" || ch["to_week"] != "2026-W42" || !eq(ch["abs"], 20) || !eq(ch["pct"], 50) {
		t.Fatalf("summary = %v", sum)
	}
	if sc["item"].(map[string]any)["name"] != "CloudSQL" || sc["by"] != "service" {
		t.Fatalf("item = %v", sc["item"])
	}

	// A product, a Cloud Run service and a label value over the same weeks.
	for args, want := range map[string][2]float64{
		`"by":"product","name":"alpha"`:                    {100, 170},
		`"by":"cloud_run_service","name":"API"`:            {10, 25},
		`"by":"label","label_key":"app","name":"web"`:      {10, 25},
		`"by":"project","name":"project-b"`:                {40, 120},
		`"by":"sku","name":"N1 Core"`:                      {100, 170},
		`"by":"sku","name":"db hours","scope":"project-b"`: {40, 60},
	} {
		sc := f.okTool(t, "get_cost_trend", `{`+args+`,"from":"2026-W41","to":"2026-W42"}`)
		pts := sc["points"].([]any)
		if len(pts) != 2 || !eq(pts[1].(map[string]any)["net"], want[0]) || !eq(pts[0].(map[string]any)["net"], want[1]) {
			t.Errorf("%s: points = %v", args, pts)
		}
	}
	// A week with a snapshot but no cost for the item is a zero, not a gap.
	sc = f.okTool(t, "get_cost_trend", `{"by":"cloud_run_service","name":"worker","from":"2026-W41","to":"2026-W42"}`)
	if w41 := sc["points"].([]any)[1].(map[string]any); w41["available"] != true || !eq(w41["net"], 0) {
		t.Fatalf("worker W41 = %v", w41)
	}
	// The same name in two projects is ambiguous until scope picks one.
	if msg := f.errTool(t, "get_cost_trend", `{"by":"resource","name":"(unattributed)","from":"2026-W42","to":"2026-W42"}`); !strings.Contains(msg, "scope") || !strings.Contains(msg, "project-b") {
		t.Fatalf("ambiguous name: %s", msg)
	}
	sc = f.okTool(t, "get_cost_trend", `{"by":"resource","name":"(unattributed)","scope":"project-b","from":"2026-W42","to":"2026-W42"}`)
	if !eq(sc["points"].([]any)[0].(map[string]any)["net"], 60) || sc["item"].(map[string]any)["project"] != "project-b" {
		t.Fatalf("scoped unattributed = %v", sc)
	}
	// Default range: the last 12 weeks up to the current one.
	if n := len(f.okTool(t, "get_cost_trend", `{"name":"Cloud SQL"}`)["points"].([]any)); n != 12 {
		t.Fatalf("default points = %d", n)
	}

	if msg := f.errTool(t, "get_cost_trend", `{"name":"Cloud Spanner","from":"2026-W41","to":"2026-W42"}`); !strings.Contains(msg, "CloudSQL") {
		t.Fatalf("unknown name should list the names: %s", msg)
	}
	for name, args := range map[string]string{
		"missing name":    `{"from":"2026-W41"}`,
		"name wrong type": `{"name":7}`,
		"range too long":  `{"name":"Cloud SQL","from":"2026-W18","to":"2026-W44","limit":1,"by":"nope"}`,
		"too many weeks":  `{"name":"Cloud SQL","limit":61}`,
		"bad scope":       `{"name":"Cloud SQL","scope":"project-z"}`,
	} {
		if msg := f.errTool(t, "get_cost_trend", args); msg == "" {
			t.Errorf("%s: empty error", name)
		}
	}
}

func TestMCP_TopMovers(t *testing.T) {
	f := newMCPRichFixture(t, "")
	sc := f.okTool(t, "get_top_movers", `{"week":"2026-W42"}`)
	abs, pct := sc["top_by_abs"].([]any), sc["top_by_pct"].([]any)
	m := func(l []any, i int) map[string]any { return l[i].(map[string]any) }
	// Compute 100→190 (+90, 90%), Networking 0→60 (new), Cloud Run 10→33 (+23, 230%), Cloud SQL 40→60 (+20, 50%), Monitoring 0→5 (new).
	if len(abs) != 5 || num(sc["mover_count"]) != 5 || !eq(m(abs, 0)["delta_abs"], 90) || !eq(m(abs, 0)["previous_net"], 100) || !eq(m(abs, 0)["net"], 190) ||
		!eq(m(abs, 1)["delta_abs"], 60) || m(abs, 1)["new"] != true || m(abs, 1)["delta_pct"] != nil {
		t.Fatalf("top_by_abs = %v", abs)
	}
	if len(pct) != 3 || !eq(m(pct, 0)["delta_pct"], 230) || !eq(m(pct, 1)["delta_pct"], 90) || !eq(m(pct, 2)["delta_pct"], 50) {
		t.Fatalf("top_by_pct = %v", pct)
	}
	prev := sc["previous_week"].(map[string]any)
	if prev["week"] != "2026-W41" || prev["available"] != true || prev["snapshot"].(map[string]any)["fetched_at"] == nil || !eq(sc["total"].(map[string]any)["delta_abs"], 198) {
		t.Fatalf("previous_week = %v, total = %v", prev, sc["total"])
	}

	sc = f.okTool(t, "get_top_movers", `{"week":"2026-W42","top":1,"min_change":50}`)
	if num(sc["mover_count"]) != 2 || len(sc["top_by_abs"].([]any)) != 1 || len(sc["top_by_pct"].([]any)) != 1 || sc["truncated"] != true {
		t.Fatalf("top/min_change = %v", sc)
	}
	sc = f.okTool(t, "get_top_movers", `{"week":"2026-W42","limit":2,"min_change":50}`)
	if len(sc["top_by_abs"].([]any)) != 2 || sc["truncated"] != false {
		t.Fatalf("limit/min_change = %v", sc)
	}
	sc = f.okTool(t, "get_top_movers", `{"week":"2026-W42","by":"cloud_run_service"}`)
	if abs = sc["top_by_abs"].([]any); len(abs) != 2 || m(abs, 0)["name"] != "api" || !eq(m(abs, 0)["delta_abs"], 15) || m(abs, 1)["new"] != true {
		t.Fatalf("cloud run movers = %v", abs)
	}
	sc = f.okTool(t, "get_top_movers", `{"week":"2026-W42","by":"product"}`)
	if abs = sc["top_by_abs"].([]any); m(abs, 0)["name"] != "alpha" || !eq(m(abs, 0)["delta_abs"], 70) {
		t.Fatalf("product movers = %v", abs)
	}

	// Nothing to compare with: first stored week, and a week without a snapshot (the default).
	sc = f.okTool(t, "get_top_movers", `{"week":"2026-W41"}`)
	if len(sc["top_by_abs"].([]any)) != 0 || sc["previous_week"].(map[string]any)["available"] != false || !strings.Contains(sc["message"].(string), "2026-W40") {
		t.Fatalf("first week = %v", sc)
	}
	sc = f.okTool(t, "get_top_movers", `{}`)
	if sc["week"] != "2026-W43" || sc["available"] != false || len(sc["top_by_pct"].([]any)) != 0 || !strings.Contains(sc["message"].(string), "No snapshot is stored for this week") {
		t.Fatalf("default week = %v", sc)
	}
}

func TestMCP_RicherReadErrors(t *testing.T) {
	f := newMCPRichFixture(t, "")
	for name, c := range map[string]struct{ tool, args, want string }{
		"bad by":               {"get_cost_breakdown", `{"week":"2026-W42","by":"region"}`, "by must be one of"},
		"by wrong type":        {"get_cost_breakdown", `{"week":"2026-W42","by":3}`, "by must be a string"},
		"label without key":    {"get_cost_breakdown", `{"week":"2026-W42","by":"label"}`, "label_key"},
		"key without label":    {"get_cost_breakdown", `{"week":"2026-W42","by":"sku","label_key":"app"}`, "label_key"},
		"filter on product":    {"get_cost_breakdown", `{"week":"2026-W42","by":"product","service":"Cloud Run"}`, "filters work with"},
		"filter on service":    {"get_top_movers", `{"week":"2026-W42","sku":"N1 Core"}`, "filters work with"},
		"unknown service":      {"get_cost_breakdown", `{"week":"2026-W42","by":"sku","service":"Cloud Spanner"}`, "Known services"},
		"unknown sku":          {"get_cost_breakdown", `{"week":"2026-W42","by":"resource","sku":"Nope"}`, "No cost for a SKU"},
		"bad top":              {"get_cost_breakdown", `{"week":"2026-W42","top":51}`, "top must be an integer from 1 to 50"},
		"movers bad top":       {"get_top_movers", `{"week":"2026-W42","top":0}`, "top must be an integer from 1 to 20"},
		"movers bad min":       {"get_top_movers", `{"week":"2026-W42","min_change":-1}`, "min_change"},
		"movers min type":      {"get_top_movers", `{"week":"2026-W42","min_change":"5"}`, "min_change"},
		"bad week":             {"get_cost_breakdown", `{"week":"2026W42"}`, "not a valid ISO week"},
		"future week":          {"get_top_movers", `{"week":"2027-W10"}`, "after the current week"},
		"week before first":    {"get_cost_breakdown", `{"week":"2026-W01"}`, "before the first week"},
		"bad scope":            {"get_top_movers", `{"scope":"project-z"}`, "scope"},
		"trend label no key":   {"get_cost_trend", `{"name":"web","by":"label"}`, "label_key"},
		"trend unknown filter": {"get_cost_trend", `{"name":"N1 Core","by":"sku","service":"Cloud Spanner"}`, "Known services"},
	} {
		if msg := f.errTool(t, c.tool, c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %q does not contain %q", name, msg, c.want)
		}
	}

	// Attribution not wired: product / environment are a tool error, not a 500 or a crash; the rest still work.
	bare := newMCPFixture(t, []string{"tok"}, false)
	if msg := bare.errTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"product"}`); !strings.Contains(msg, "Attribution is not configured") {
		t.Fatalf("no attribution: %s", msg)
	}
	if sc := bare.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"project"}`); !eq(sc["total"].(map[string]any)["net"], 315) {
		t.Fatalf("bare by project = %v", sc)
	}
	// Snapshots stored without labels say so.
	sc := bare.okTool(t, "get_cost_breakdown", `{"week":"2026-W42","by":"label","label_key":"app"}`)
	if sc["labels_captured"] != false || sc["message"] == nil {
		t.Fatalf("no labels = %v", sc)
	}
}

// get_weekly_costs: `limit` (default 20, max 50) bounds `services`; `service_count` and `truncated` say what was left out.
func TestMCP_WeeklyCostsLimit(t *testing.T) {
	f := newMCPRichFixture(t, "")
	sc := f.okTool(t, "get_weekly_costs", `{"week":"2026-W42"}`)
	n := len(sc["services"].([]any))
	if n < 2 || num(sc["service_count"]) != float64(n) || sc["truncated"] != false || sc["services_truncated"] != false {
		t.Fatalf("default = %v", sc)
	}
	sc = f.okTool(t, "get_weekly_costs", `{"week":"2026-W42","limit":1}`)
	if len(sc["services"].([]any)) != 1 || num(sc["service_count"]) != float64(n) || sc["truncated"] != true || sc["services_truncated"] != true {
		t.Fatalf("limit 1 = %v", sc)
	}
	if msg := f.errTool(t, "get_weekly_costs", `{"week":"2026-W42","limit":0}`); !strings.Contains(msg, "limit must be an integer from 1 to 50") {
		t.Fatalf("limit 0: %s", msg)
	}
}
