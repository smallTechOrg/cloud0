package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/smallTechOrg/cloud0/internal/costtable"
	"github.com/smallTechOrg/cloud0/internal/isoweek"
	"github.com/smallTechOrg/cloud0/internal/store"
)

// MCP server for Zer0 (spec/mcp.md). Streamable HTTP, stateless, JSON
// responses only. The read tools answer from stored snapshots and notes and
// never call BigQuery. The write tools (mcp_write.go) carry no readOnlyHint,
// so Zer0 asks the person to confirm before calling them, and they need the
// same role as the web UI (editor, or admin for refresh and infra changes).
// Auth is a bearer token (CLOUD0_MCP_TOKEN) plus the person's identity on
// every tool call (X-Zer0-Identity, mcp_identity.go).

const (
	mcpPath            = "/mcp"
	mcpDefaultProtocol = "2025-06-18"
	maxMCPBodyBytes    = 1 << 20
	mcpMaxWeeks        = 60
	mcpDefaultWeeks    = 12
	mcpDefaultServices = 20 // get_weekly_costs `limit` (agent standard: default 20, max 50)
	mcpMaxServices     = 50
	mcpMaxNoteChars    = 2000
	mcpDefaultItems    = 20 // get_cost_breakdown `limit` (alias `top`)
	mcpMaxItems        = 50
	mcpDefaultMovers   = 5 // get_top_movers `limit` (alias `top`): a ranking, so a short default
	mcpMaxMovers       = 20
	mcpMaxCredited     = 10
	mcpMaxProjects     = 50
	// mcpPageCost is the dashboard tab every cost result links to. The UI
	// routes are hash tabs on one page (web/src/lib/tabs.ts); week, scope and
	// drill-down are in-page state, so a link cannot select them.
	mcpPageCost = "cost"
)

var mcpProtocols = map[string]bool{"2025-06-18": true, "2025-03-26": true}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func writeRPC(w http.ResponseWriter, status int, id json.RawMessage, result any, e *rpcError) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	writeJSON(w, status, rpcResponse{JSONRPC: "2.0", ID: id, Result: result, Error: e})
}

// mcpAuthorized compares the bearer token against every configured token in
// constant time (hashing first so lengths do not leak). No tokens = disabled.
func (d Deps) mcpAuthorized(r *http.Request) bool {
	if len(d.Config.MCPTokens) == 0 {
		return false
	}
	scheme, tok, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	tok = strings.TrimSpace(tok)
	if !ok || !strings.EqualFold(scheme, "Bearer") || tok == "" {
		return false
	}
	got := sha256.Sum256([]byte(tok))
	match := 0
	for _, want := range d.Config.MCPTokens {
		w := sha256.Sum256([]byte(want))
		match |= subtle.ConstantTimeCompare(got[:], w[:])
	}
	return match == 1
}

func (d Deps) mcpHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeRPC(w, http.StatusMethodNotAllowed, nil, nil, &rpcError{-32600, "Use POST /mcp."})
			return
		}
		if !d.mcpAuthorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="cloud0-mcp"`)
			writeRPC(w, http.StatusUnauthorized, nil, nil, &rpcError{-32001, "Missing or invalid bearer token."})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxMCPBodyBytes+1))
		if err != nil || len(raw) > maxMCPBodyBytes {
			writeRPC(w, http.StatusBadRequest, nil, nil, &rpcError{-32700, "Request body unreadable or too large."})
			return
		}
		raw = bytes.TrimSpace(raw)
		if len(raw) > 0 && raw[0] == '[' {
			writeRPC(w, http.StatusBadRequest, nil, nil, &rpcError{-32600, "Batch requests are not supported."})
			return
		}
		var req rpcRequest
		if err := json.Unmarshal(raw, &req); err != nil || req.Method == "" {
			writeRPC(w, http.StatusBadRequest, nil, nil, &rpcError{-32700, "Body is not a JSON-RPC 2.0 request."})
			return
		}
		if len(req.ID) == 0 { // notification: no response body
			w.WriteHeader(http.StatusAccepted)
			return
		}
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &p)
			ver := mcpDefaultProtocol
			if mcpProtocols[p.ProtocolVersion] {
				ver = p.ProtocolVersion
			}
			writeRPC(w, http.StatusOK, req.ID, map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "cloud0", "version": d.Version},
				"instructions":    "cloud0 is the GCP cloud-cost dashboard. Read tools answer from stored weekly snapshots; each cost result says which snapshot it came from (snapshot.fetched_at) and, when cloud0 knows its public address, carries `url`, a link to the dashboard page to share with people. Write tools (set_week_note, review_anomaly, refresh_week, propose_alert_change) change cloud0 and need the editor or admin role; each result says what changed.",
			}, nil)
		case "ping":
			writeRPC(w, http.StatusOK, req.ID, map[string]any{}, nil)
		case "tools/list":
			list := make([]map[string]any, 0, len(mcpTools))
			for _, t := range mcpTools {
				item := map[string]any{"name": t.name, "description": t.description, "inputSchema": t.schema}
				if !t.write { // writes carry no readOnlyHint: Zer0 asks the person to confirm them
					item["annotations"] = map[string]any{"readOnlyHint": true}
				}
				list = append(list, item)
			}
			writeRPC(w, http.StatusOK, req.ID, map[string]any{"tools": list}, nil)
		case "tools/call":
			d.mcpCall(w, r, req)
		default:
			writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{-32601, "Method not found: " + req.Method})
		}
	})
}

func (d Deps) mcpCall(w http.ResponseWriter, r *http.Request, req rpcRequest) {
	ctx := r.Context()
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.Name == "" {
		writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{-32602, "tools/call needs params.name."})
		return
	}
	var tool *mcpTool
	for i := range mcpTools {
		if mcpTools[i].name == p.Name {
			tool = &mcpTools[i]
		}
	}
	if tool == nil {
		writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{-32602, "Unknown tool: " + p.Name})
		return
	}
	id, refusal := d.mcpIdentity(r, tool)
	if refusal != "" {
		writeRPC(w, http.StatusOK, req.ID, mcpToolError(refusal), nil)
		return
	}
	ctx = context.WithValue(ctx, mcpIdentityKey{}, id)
	args := map[string]any{}
	if len(bytes.TrimSpace(p.Arguments)) > 0 && string(bytes.TrimSpace(p.Arguments)) != "null" {
		if err := json.Unmarshal(p.Arguments, &args); err != nil {
			writeRPC(w, http.StatusOK, req.ID, mcpToolError("arguments must be a JSON object"), nil)
			return
		}
	}
	// Unknown arguments (Zer0 injects audience, conversation, asker_slack_id
	// only into tools that declare them) are ignored.
	out, err := tool.run(d, ctx, args)
	if tool.write {
		d.auditMCPWrite(ctx, tool, args, out, err)
	}
	if err != nil {
		var ue mcpUserError
		if errors.As(err, &ue) {
			writeRPC(w, http.StatusOK, req.ID, mcpToolError(ue.Error()), nil)
			return
		}
		d.Logger.Error("mcp tool failed", "tool", tool.name, "err", err)
		msg := "internal error reading cloud0 data"
		if tool.write {
			msg = "internal error in cloud0; nothing was confirmed as changed. Check cloud0 before retrying."
		}
		writeRPC(w, http.StatusOK, req.ID, mcpToolError(msg), nil)
		return
	}
	if u := d.mcpURL(tool.page); u != "" {
		out["url"] = u
	}
	text, _ := json.Marshal(out)
	writeRPC(w, http.StatusOK, req.ID, map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"structuredContent": out,
	}, nil)
}

func mcpToolError(msg string) map[string]any {
	return map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": msg}}}
}

// mcpUserError is a bad-arguments / not-found failure shown to the model.
type mcpUserError string

func (e mcpUserError) Error() string { return string(e) }

type mcpTool struct {
	name, description string
	schema            map[string]any
	page              string // dashboard tab the result links to (mcpURL)
	minRole           string // least cloud0 role a Zer0 identity needs; "" = viewer
	// write marks a tool that changes something: no readOnlyHint, an audit
	// log line per call (auditMCPWrite) naming the ids in audit.
	write bool
	audit []string
	run   func(d Deps, ctx context.Context, args map[string]any) (map[string]any, error)
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}
func objSchema(props map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": props, "additionalProperties": true}
}

var (
	propFrom  = strProp("First ISO week, e.g. 2026-W43. Default: limit-1 weeks before `to`.")
	propTo    = strProp("Last ISO week. Default: the current week.")
	propScope = strProp(`"all" (default) or one configured GCP project id.`)
	propLimit = map[string]any{"type": "integer", "minimum": 1, "maximum": mcpMaxWeeks,
		"description": fmt.Sprintf("Number of weeks when `from` is omitted (default %d, max %d).", mcpDefaultWeeks, mcpMaxWeeks)}
	propWeekOpt = strProp("ISO week, e.g. 2026-W43. Default: the last complete week.")
	propBy      = map[string]any{"type": "string", "enum": mcpDims,
		"description": "What to group by (default service). service = GCP service; project = GCP project; sku = billing SKU; resource = billed resource name; cloud_run_service = Cloud Run service or job; product / environment = cloud0's attribution (labels plus rules, as on the dashboard); label = the raw value of one GCP label, named by `label_key`."}
	propService  = strProp("Only count this GCP service (name as returned by get_weekly_costs, e.g. Compute Engine). Allowed with by = project, sku, resource, cloud_run_service or label.")
	propSKU      = strProp("Only count this SKU (name as returned with by=sku). Allowed with the same `by` values as `service`.")
	propLabelKey = strProp("GCP label key to group by when by=label, e.g. app, product or env.")
)

func propTop(def, max int, what string) map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "maximum": max,
		"description": fmt.Sprintf("How many %s to return (default %d, max %d).", what, def, max)}
}

// propTopAlias documents the old name of a list tool's `limit`, still accepted.
func propTopAlias() map[string]any {
	return map[string]any{"type": "integer", "minimum": 1, "description": "Old name of `limit`, still accepted; `limit` wins when both are given."}
}

func required(s map[string]any, keys ...string) map[string]any {
	s["required"] = keys
	return s
}

const (
	mcpCommon = " Data is the stored weekly snapshot (net of credits, in the dashboard currency); this never queries BigQuery or refreshes, so the newest week may be partial or stale (see snapshot.fetched_at and snapshot.stale)."
	mcpLink   = " The result includes `url`, a link to the cloud0 dashboard Cost page: give it to people who want to look themselves (they pick the week on the page)."
)

var mcpTools = []mcpTool{
	{
		name:        "list_weeks",
		description: "Use for questions about Google Cloud (GCP) spend over time: lists ISO weeks with total net cost, gross and credits, % change vs the previous week, anomaly flag, and snapshot freshness (fetched_at, week status, stale). Start here to see the overall trend or which weeks have data. For one week's per-service breakdown use get_weekly_costs; for one service or product over time use get_cost_trend. Not for docs/knowledge (tools0) or other agents." + mcpCommon + mcpLink,
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit, "scope": propScope}),
		page:        mcpPageCost,
		run:         mcpListWeeks,
	},
	{
		name:        "get_weekly_costs",
		description: "Use to answer 'what did we spend on GCP in week X and on which services': per-service net/gross/credits with change vs the previous week and anomaly flags for one ISO week, plus the week total, a credits summary (how much credits took off, and the most credited services), the snapshot's provenance (when it was fetched, by which BigQuery job, for which projects) and any note. Services are sorted by net cost, largest first. For a finer split (project, SKU, resource, Cloud Run service, product, environment, label) use get_cost_breakdown." + mcpCommon + mcpLink,
		schema: required(objSchema(map[string]any{"week": strProp("ISO week, e.g. 2026-W43 (required)."), "scope": propScope,
			"limit": propTop(mcpDefaultServices, mcpMaxServices, "services")}), "week"),
		page: mcpPageCost,
		run:  mcpWeeklyCosts,
	},
	{
		name:        "get_cost_breakdown",
		description: "Use to split one week's GCP cost more finely than by service: `by` = project, sku, resource, cloud_run_service, product, environment or label (with `label_key`, e.g. app). Answers 'which project / SKU / Cloud Run service / product cost the most in week X' and 'what is inside Compute Engine' (by=sku with service=Compute Engine, then by=resource with service and sku). Returns the items largest net first, each with net/gross/credits and the change vs the previous week, the total of what was counted, a credits summary and the snapshot's provenance. Items beyond `limit` are summed in `other`; `truncated` says whether any were. Product and environment follow cloud0's attribution rules; label reads the raw GCP label and puts unlabelled cost under (no label)." + mcpCommon + mcpLink,
		schema: objSchema(map[string]any{"week": propWeekOpt, "by": propBy, "service": propService, "sku": propSKU, "label_key": propLabelKey,
			"scope": propScope, "limit": propTop(mcpDefaultItems, mcpMaxItems, "items"), "top": propTopAlias()}),
		page: mcpPageCost,
		run:  mcpCostBreakdown,
	},
	{
		name:        "get_cost_trend",
		description: "Use to follow ONE thing across weeks: 'how has Cloud SQL / product X / project Y / the api Cloud Run service cost changed over the last N weeks'. `name` is the item (a service by default; set `by` for a product, environment, project, SKU, resource, Cloud Run service or label value). Returns one point per week, newest first, with net/gross/credits, change vs the previous week, anomaly flag and the snapshot each number came from, plus a summary (total, average, min, max, change from the first to the last week with data). If the name is unknown the error lists the names that exist. For the whole account's trend use list_weeks." + mcpCommon + mcpLink,
		schema: required(objSchema(map[string]any{"name": strProp("The item to follow, e.g. Cloud SQL (required). Names are those returned by get_weekly_costs / get_cost_breakdown; case does not matter."),
			"by": propBy, "service": propService, "sku": propSKU, "label_key": propLabelKey,
			"from": propFrom, "to": propTo, "limit": propLimit, "scope": propScope}), "name"),
		page: mcpPageCost,
		run:  mcpCostTrend,
	},
	{
		name:        "get_top_movers",
		description: "Use to explain why a week's GCP bill changed: 'what went up or down the most in week X'. Compares one week with the week before and returns two lists: top_by_abs (largest absolute change in net cost) and top_by_pct (largest percentage change; items that were 0 the week before have no percentage and appear only in top_by_abs, marked new). Each mover has net, previous_net, delta_abs, delta_pct and the anomaly flag. Movers are services by default; set `by` for projects, SKUs, resources, Cloud Run services, products, environments or a label. `min_change` drops movers whose absolute change is smaller (useful to keep tiny items out of the percentage list)." + mcpCommon + mcpLink,
		schema: objSchema(map[string]any{"week": propWeekOpt, "by": propBy, "service": propService, "sku": propSKU, "label_key": propLabelKey,
			"scope": propScope, "limit": propTop(mcpDefaultMovers, mcpMaxMovers, "movers per list"), "top": propTopAlias(),
			"min_change": map[string]any{"type": "number", "minimum": 0, "description": "Ignore movers whose absolute change is below this amount (default 0)."}}),
		page: mcpPageCost,
		run:  mcpTopMovers,
	},
	{
		name:        "get_anomalies",
		description: "Use to find unusual GCP cost: weeks (and the services inside them) flagged because the week-over-week change exceeded the configured percent and absolute thresholds. Returns only flagged weeks, newest first, with the thresholds used and each week's snapshot. Each flag has `review`: null when open, else whether someone acknowledged or dismissed it (review_anomaly), with reason, who and when. To see every change in one week, flagged or not, use get_top_movers." + mcpCommon + mcpLink,
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit, "scope": propScope}),
		page:        mcpPageCost,
		run:         mcpAnomalies,
	},
	{
		name:        "get_notes",
		description: "Use to read the human notes (annotations) people attached to weeks of the GCP cost dashboard, usually explaining a spike or a one-off. Returns only weeks that have a note, newest first." + mcpLink,
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit}),
		page:        mcpPageCost,
		run:         mcpNotes,
	},
	mcpToolSetWeekNote,
	mcpToolReviewAnomaly,
	mcpToolRefreshWeek,
	mcpToolProposeAlertChange,
}

// --- argument helpers -------------------------------------------------------

func argString(args map[string]any, key string) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", mcpUserError(key + " must be a string")
	}
	return strings.TrimSpace(s), nil
}

// argInt reads an optional integer argument bounded to 1..max.
func argInt(args map[string]any, key string, def, max int) (int, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return def, nil
	}
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) || f < 1 || f > float64(max) {
		return 0, mcpUserError(fmt.Sprintf("%s must be an integer from 1 to %d", key, max))
	}
	return int(f), nil
}

// argListLimit reads a list tool's `limit` (agent standard), falling back to
// its old name `top`.
func argListLimit(args map[string]any, def, max int) (int, error) {
	if v, ok := args["limit"]; ok && v != nil {
		return argInt(args, "limit", def, max)
	}
	return argInt(args, "top", def, max)
}

func argLimit(args map[string]any) (int, error) {
	return argInt(args, "limit", mcpDefaultWeeks, mcpMaxWeeks)
}

// mcpAPIErr turns a handler-layer error into a tool failure: 4xx (and "not
// configured") messages are shown to the model, 500s stay internal.
func mcpAPIErr(e *APIError) error {
	if e.Status == http.StatusInternalServerError {
		return e
	}
	return apiToUser(e)
}

// mcpURL is the absolute link to a dashboard tab, or "" when
// CLOUD0_PUBLIC_URL is unset (results then carry no url).
func (d Deps) mcpURL(page string) string {
	if d.Config.PublicURL == "" || page == "" {
		return ""
	}
	return d.Config.PublicURL + "/#" + page
}

// mcpWeek resolves the single `week` argument; when it is optional and
// absent the last complete week is used (the first week if none is complete).
func (d Deps) mcpWeek(args map[string]any, optional bool) (isoweek.Week, error) {
	ws, err := argString(args, "week")
	if err != nil {
		return isoweek.Week{}, err
	}
	if ws == "" {
		if !optional {
			return isoweek.Week{}, mcpUserError("week is required, e.g. 2026-W43")
		}
		w := isoweek.LastComplete(d.now())
		if isoweek.Compare(w, d.Config.FirstWeek) < 0 {
			w = d.Config.FirstWeek
		}
		ws = w.String()
	}
	_, to, err := d.mcpRange(map[string]any{"from": ws, "to": ws})
	return to, err
}

func apiToUser(e *APIError) error {
	msg := e.Message
	if e.Hint != nil {
		msg += " " + *e.Hint
	}
	return mcpUserError(msg)
}

// mcpRange resolves from/to/limit into a validated, bounded week range.
func (d Deps) mcpRange(args map[string]any) (isoweek.Week, isoweek.Week, error) {
	fromS, err := argString(args, "from")
	if err != nil {
		return isoweek.Week{}, isoweek.Week{}, err
	}
	toS, err := argString(args, "to")
	if err != nil {
		return isoweek.Week{}, isoweek.Week{}, err
	}
	limit, err := argLimit(args)
	if err != nil {
		return isoweek.Week{}, isoweek.Week{}, err
	}
	now := d.now()
	if fromS == "" {
		to := isoweek.Current(now)
		if toS != "" {
			t, aerr := parseWeek(toS)
			if aerr != nil {
				return t, t, apiToUser(aerr)
			}
			to = t
		}
		from := to
		for i := 1; i < limit && isoweek.Compare(from, d.Config.FirstWeek) > 0; i++ {
			from = from.Prev()
		}
		fromS = from.String()
		if toS == "" {
			toS = to.String()
		}
	}
	from, to, aerr := d.weekRangeParams(fromS, toS, now)
	if aerr != nil {
		return from, to, apiToUser(aerr)
	}
	n := 0
	for w := from; isoweek.Compare(w, to) <= 0 && n <= mcpMaxWeeks; w = w.Next() {
		n++
	}
	if n > mcpMaxWeeks {
		return from, to, mcpUserError(fmt.Sprintf("range is longer than %d weeks; narrow from/to", mcpMaxWeeks))
	}
	return from, to, nil
}

func (d Deps) mcpScope(args map[string]any) (string, error) {
	s, err := argString(args, "scope")
	if err != nil {
		return "", err
	}
	scope, aerr := d.scopeParam(s)
	if aerr != nil {
		return "", apiToUser(aerr)
	}
	return scope, nil
}

// mcpTable assembles the Cost table from stored snapshots, as handleCostTable does.
func (d Deps) mcpTable(ctx context.Context, from, to isoweek.Week, scope string) (costtable.Table, error) {
	in, err := d.costInput(ctx, from, to, scope, d.now())
	if err != nil {
		return costtable.Table{}, err
	}
	return costtable.Assemble(in)
}

func truncRunes(s string, n int) (string, bool) {
	if utf8.RuneCountInString(s) <= n {
		return s, false
	}
	return string([]rune(s)[:n]), true
}

func snapshotView(s *costtable.SnapshotRef) any {
	if s == nil {
		return nil
	}
	return map[string]any{"id": s.ID, "fetched_at": s.FetchedAt, "status_at_fetch": s.StatusAtFetch, "run_id": s.RunID, "row_count": s.RowCount, "stale": s.Stale}
}

// mcpProvenance is the snapshot object of a single-week result: snapshotView
// plus where the numbers came from (the BigQuery job of the refresh that
// stored them, the projects covered, the formula). The SQL text is left out.
func (d Deps) mcpProvenance(ctx context.Context, s *costtable.SnapshotRef) (any, error) {
	if s == nil {
		return nil, nil
	}
	det, err := d.snapshotDetail(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	m := snapshotView(s).(map[string]any)
	projects := det.Projects
	if len(projects) > mcpMaxProjects {
		projects, m["projects_truncated"] = projects[:mcpMaxProjects], true
	}
	m["projects"], m["formula"] = projects, det.Formula
	m["all_projects_total"] = map[string]any{"net": det.NetTotal, "gross": det.GrossTotal, "credits": det.CreditsTotal}
	m["source"] = map[string]any{"name": det.Source.Source, "job_id": det.Source.JobID, "bytes_processed": det.Source.BytesProcessed,
		"bytes_billed": det.Source.BytesBilled, "cache_hit": det.Source.CacheHit}
	return m, nil
}

// creditsDetail summarises how much credits reduced a total and which items
// (services, SKUs, ...) received the most. Snapshots store one credits sum
// per row, not the credit type, so there is no split by kind of credit.
func creditsDetail(total costtable.Cell, items []map[string]any, nameKey string) map[string]any {
	out := map[string]any{"gross": total.Gross, "credits": total.Credits, "net": total.Net, "credits_pct_of_gross": nil}
	if total.Gross != 0 {
		out["credits_pct_of_gross"] = -total.Credits / total.Gross * 100
	}
	credited := []map[string]any{}
	for _, it := range items {
		if c, _ := it["credits"].(float64); c != 0 {
			credited = append(credited, map[string]any{nameKey: it[nameKey], "credits": c, "gross": it["gross"], "net": it["net"]})
		}
	}
	sort.SliceStable(credited, func(i, j int) bool { return credited[i]["credits"].(float64) < credited[j]["credits"].(float64) })
	if len(credited) > mcpMaxCredited {
		credited = credited[:mcpMaxCredited]
	}
	out["most_credited"] = credited
	return out
}

func cellView(c costtable.Cell) map[string]any {
	return map[string]any{"net": c.Net, "gross": c.Gross, "credits": c.Credits, "delta_abs": c.DeltaAbs, "delta_pct": c.DeltaPct, "flagged": c.Flagged}
}

func weekHeader(r costtable.Row) map[string]any {
	m := map[string]any{"week": r.Week, "week_start": r.WeekStart, "week_end": r.WeekEnd, "week_status": r.WeekStatus,
		"snapshot": snapshotView(r.Snapshot), "available": r.Snapshot != nil, "pct_change": r.PctChange, "flagged": r.Flagged}
	if t, ok := r.Cells[costtable.KeyTotal]; ok {
		m["total"] = cellView(t)
	}
	return m
}

// services lists a row's service cells, largest net first, at most limit of
// them, and how many there were in all.
func services(t costtable.Table, r costtable.Row, onlyFlagged bool, limit int) ([]map[string]any, int) {
	labels := map[string]costtable.Column{}
	for _, c := range t.Columns {
		labels[c.Key] = c
	}
	var out []map[string]any
	for k, c := range r.Cells {
		col := labels[k]
		if col.Kind != costtable.KindService && !costtable.IsExtraKey(k) {
			continue
		}
		if onlyFlagged && !c.Flagged {
			continue
		}
		label := col.Label
		if label == "" {
			label = strings.TrimPrefix(k, costtable.ExtraKeyPrefix)
		}
		v := cellView(c)
		v["service"] = label
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i]["net"].(float64), out[j]["net"].(float64)
		if a != b {
			return a > b
		}
		return out[i]["service"].(string) < out[j]["service"].(string)
	})
	if len(out) > limit {
		return out[:limit], len(out)
	}
	return out, len(out)
}

// --- tools -----------------------------------------------------------------

func mcpListWeeks(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	from, to, err := d.mcpRange(args)
	if err != nil {
		return nil, err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return nil, err
	}
	t, err := d.mcpTable(ctx, from, to, scope)
	if err != nil {
		return nil, err
	}
	weeks := make([]map[string]any, 0, len(t.Rows))
	for i := len(t.Rows) - 1; i >= 0; i-- { // newest first
		weeks = append(weeks, weekHeader(t.Rows[i]))
	}
	return map[string]any{"scope": scope, "currency": d.Config.Currency, "from": t.From, "to": t.To, "weeks": weeks}, nil
}

func mcpWeeklyCosts(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	limit, err := argInt(args, "limit", mcpDefaultServices, mcpMaxServices)
	if err != nil {
		return nil, err
	}
	to, err := d.mcpWeek(args, false)
	if err != nil {
		return nil, err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return nil, err
	}
	t, err := d.mcpTable(ctx, to, to, scope)
	if err != nil {
		return nil, err
	}
	row := t.Rows[0]
	out := weekHeader(row)
	out["scope"], out["currency"] = scope, d.Config.Currency
	out["thresholds"] = t.Thresholds
	all, count := services(t, row, false, mcpMaxServices)
	svcs := all
	if len(svcs) > limit {
		svcs = svcs[:limit]
	}
	// `total` is the week's money total (weekHeader); the count of all services is `service_count`.
	out["services"], out["service_count"] = svcs, count
	out["truncated"] = count > len(svcs)
	out["services_truncated"] = out["truncated"] // older name, kept for callers that read it
	if out["snapshot"], err = d.mcpProvenance(ctx, row.Snapshot); err != nil {
		return nil, err
	}
	if total, ok := row.Cells[costtable.KeyTotal]; ok {
		out["credits"] = creditsDetail(total, all, "service")
	}
	if row.Snapshot == nil {
		out["message"] = "No snapshot is stored for this week; cloud0 has not fetched it yet."
	}
	if row.Annotation != nil {
		note, tr := truncRunes(*row.Annotation, mcpMaxNoteChars)
		out["note"], out["note_truncated"] = note, tr
	}
	return out, nil
}

func mcpAnomalies(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	from, to, err := d.mcpRange(args)
	if err != nil {
		return nil, err
	}
	scope, err := d.mcpScope(args)
	if err != nil {
		return nil, err
	}
	t, err := d.mcpTable(ctx, from, to, scope)
	if err != nil {
		return nil, err
	}
	reviews, err := store.AnomalyReviewsInRange(ctx, d.Store.DB, scope, from, to)
	if err != nil {
		return nil, err
	}
	review := func(wk isoweek.Week, item string) any {
		if rv, ok := reviews[wk][item]; ok {
			return reviewView(rv)
		}
		return nil
	}
	flagged := []map[string]any{}
	for i := len(t.Rows) - 1; i >= 0; i-- {
		r := t.Rows[i]
		if !r.Flagged {
			continue
		}
		wk, _ := isoweek.Parse(r.Week)
		w := weekHeader(r)
		w["review"] = review(wk, "")
		svcs, _ := services(t, r, true, mcpMaxServices)
		for _, s := range svcs {
			s["review"] = review(wk, s["service"].(string))
		}
		w["flagged_services"] = svcs
		flagged = append(flagged, w)
	}
	return map[string]any{"scope": scope, "currency": d.Config.Currency, "from": t.From, "to": t.To,
		"thresholds": t.Thresholds, "weeks_checked": len(t.Rows), "flagged_weeks": flagged}, nil
}

func mcpNotes(d Deps, ctx context.Context, args map[string]any) (map[string]any, error) {
	from, to, err := d.mcpRange(args)
	if err != nil {
		return nil, err
	}
	notes, err := store.AnnotationsInRange(ctx, d.Store.DB, from, to)
	if err != nil {
		return nil, err
	}
	list := []map[string]any{}
	weeks := make([]isoweek.Week, 0, len(notes))
	for w := range notes {
		weeks = append(weeks, w)
	}
	sort.Slice(weeks, func(i, j int) bool { return isoweek.Compare(weeks[i], weeks[j]) > 0 })
	for _, w := range weeks {
		body, tr := truncRunes(notes[w], mcpMaxNoteChars)
		list = append(list, map[string]any{"week": w.String(), "note": body, "truncated": tr})
	}
	return map[string]any{"from": from.String(), "to": to.String(), "notes": list}, nil
}
