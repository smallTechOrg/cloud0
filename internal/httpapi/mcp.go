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

// Read-only MCP server for Zer0 (spec/mcp.md). Streamable HTTP, stateless,
// JSON responses only. It reads stored snapshots and notes; it never calls
// BigQuery and never writes. Auth is a bearer token (CLOUD0_MCP_TOKEN), not
// the cloud0 password, and the route bypasses the password gate only.

const (
	mcpPath            = "/mcp"
	mcpDefaultProtocol = "2025-06-18"
	maxMCPBodyBytes    = 1 << 20
	mcpMaxWeeks        = 60
	mcpDefaultWeeks    = 12
	mcpMaxServices     = 40
	mcpMaxNoteChars    = 2000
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
				"instructions":    "cloud0 is the GCP cloud-cost dashboard. All tools are read-only and answer from stored weekly snapshots.",
			}, nil)
		case "ping":
			writeRPC(w, http.StatusOK, req.ID, map[string]any{}, nil)
		case "tools/list":
			list := make([]map[string]any, 0, len(mcpTools))
			for _, t := range mcpTools {
				list = append(list, map[string]any{
					"name": t.name, "description": t.description, "inputSchema": t.schema,
					"annotations": map[string]any{"readOnlyHint": true},
				})
			}
			writeRPC(w, http.StatusOK, req.ID, map[string]any{"tools": list}, nil)
		case "tools/call":
			d.mcpCall(w, r.Context(), req)
		default:
			writeRPC(w, http.StatusOK, req.ID, nil, &rpcError{-32601, "Method not found: " + req.Method})
		}
	})
}

func (d Deps) mcpCall(w http.ResponseWriter, ctx context.Context, req rpcRequest) {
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
	if err != nil {
		var ue mcpUserError
		if errors.As(err, &ue) {
			writeRPC(w, http.StatusOK, req.ID, mcpToolError(ue.Error()), nil)
			return
		}
		d.Logger.Error("mcp tool failed", "tool", tool.name, "err", err)
		writeRPC(w, http.StatusOK, req.ID, mcpToolError("internal error reading cloud0 data"), nil)
		return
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
	run               func(d Deps, ctx context.Context, args map[string]any) (map[string]any, error)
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
)

const mcpCommon = " Data is the stored weekly snapshot (net of credits, in the dashboard currency); this never queries BigQuery or refreshes, so the newest week may be partial or stale (see snapshot.stale)."

var mcpTools = []mcpTool{
	{
		name:        "list_weeks",
		description: "Use for questions about Google Cloud (GCP) spend over time: lists ISO weeks with total net cost, % change vs the previous week, anomaly flag, and snapshot freshness (fetched_at, week status, stale). Start here to see trends or which weeks have data. For one week's per-service breakdown use get_weekly_costs. Not for docs/knowledge (tools0) or other agents." + mcpCommon,
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit, "scope": propScope}),
		run:         mcpListWeeks,
	},
	{
		name:        "get_weekly_costs",
		description: "Use to answer 'what did we spend on GCP in week X and on which services': per-service net/gross/credits with change vs the previous week and anomaly flags for one ISO week, plus the week total and any note. Services are sorted by net cost, largest first." + mcpCommon,
		schema: func() map[string]any {
			s := objSchema(map[string]any{"week": strProp("ISO week, e.g. 2026-W43 (required)."), "scope": propScope})
			s["required"] = []string{"week"}
			return s
		}(),
		run: mcpWeeklyCosts,
	},
	{
		name:        "get_anomalies",
		description: "Use to find unusual GCP cost: weeks (and the services inside them) flagged because the week-over-week change exceeded the configured percent and absolute thresholds. Returns only flagged weeks, newest first, with the thresholds used." + mcpCommon,
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit, "scope": propScope}),
		run:         mcpAnomalies,
	},
	{
		name:        "get_notes",
		description: "Use to read the human notes (annotations) people attached to weeks of the GCP cost dashboard, usually explaining a spike or a one-off. Returns only weeks that have a note, newest first.",
		schema:      objSchema(map[string]any{"from": propFrom, "to": propTo, "limit": propLimit}),
		run:         mcpNotes,
	},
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

func argLimit(args map[string]any) (int, error) {
	v, ok := args["limit"]
	if !ok || v == nil {
		return mcpDefaultWeeks, nil
	}
	f, ok := v.(float64)
	if !ok || f != float64(int(f)) || f < 1 || f > mcpMaxWeeks {
		return 0, mcpUserError(fmt.Sprintf("limit must be an integer from 1 to %d", mcpMaxWeeks))
	}
	return int(f), nil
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
	latest, err := store.LatestPerWeek(ctx, d.Store.DB, from.Prev(), to)
	if err != nil {
		return costtable.Table{}, err
	}
	ids := make([]int64, 0, len(latest))
	for _, s := range latest {
		ids = append(ids, s.ID)
	}
	rows, err := store.RowsForSnapshots(ctx, d.Store.DB, ids, scope)
	if err != nil {
		return costtable.Table{}, err
	}
	notes, err := store.AnnotationsInRange(ctx, d.Store.DB, from, to)
	if err != nil {
		return costtable.Table{}, err
	}
	settings, err := store.GetThresholds(ctx, d.Store.DB)
	if err != nil {
		return costtable.Table{}, err
	}
	return costtable.Assemble(costtable.Input{
		From: from, To: to, Latest: latest, Rows: rows, Annotations: notes,
		Thresholds: costtable.ThresholdsFrom(settings), Scope: scope,
		Now: d.now().Truncate(1e9), Settle: d.settle(),
	})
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
	return map[string]any{"id": s.ID, "fetched_at": s.FetchedAt, "status_at_fetch": s.StatusAtFetch, "row_count": s.RowCount, "stale": s.Stale}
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

// services lists a row's service cells, largest net first, bounded.
func services(t costtable.Table, r costtable.Row, onlyFlagged bool) ([]map[string]any, bool) {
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
	if len(out) > mcpMaxServices {
		return out[:mcpMaxServices], true
	}
	return out, false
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
	ws, err := argString(args, "week")
	if err != nil {
		return nil, err
	}
	if ws == "" {
		return nil, mcpUserError("week is required, e.g. 2026-W43")
	}
	_, to, err := d.mcpRange(map[string]any{"from": ws, "to": ws})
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
	svcs, trunc := services(t, row, false)
	out["services"], out["services_truncated"] = svcs, trunc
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
	flagged := []map[string]any{}
	for i := len(t.Rows) - 1; i >= 0; i-- {
		r := t.Rows[i]
		if !r.Flagged {
			continue
		}
		w := weekHeader(r)
		w["flagged_services"], _ = services(t, r, true)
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
