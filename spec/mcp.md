# cloud0 as an MCP server (for Zer0)

cloud0 exposes its cost data read-only to **Zer0**, the master agent, over the Model Context Protocol.
Contract mirrors tools0's `spec/mcp.md`. Code: `internal/httpapi/mcp.go`.

## Transport

- `POST /mcp`: Streamable HTTP, stateless, JSON responses only (no SSE, no session id). JSON-RPC 2.0:
  `initialize`, `notifications/initialized` (202, no body), `ping`, `tools/list`, `tools/call`. No batches (400).
  `GET /mcp` answers 405.
- Protocol version: echoes the client's `protocolVersion` when it is `2025-06-18` or `2025-03-26`, else `2025-06-18`.
- **Auth:** `Authorization: Bearer <token>`, compared in constant time against `CLOUD0_MCP_TOKEN` (comma-separated
  list allowed). Unset or empty = **disabled**: every call is 401. Missing or wrong token: HTTP 401 with a JSON-RPC
  error body. The route bypasses the `CLOUD0_PASSWORD` login gate (an agent cannot sign in) but never the bearer check;
  the cloud0 password is not accepted as an MCP token.

## Read-only, snapshots only

Tools read stored snapshots and notes through the same store/`costtable` code as the REST API. They never query
BigQuery, never refresh and never write (no note editing, no settings). The newest week may therefore be partial or
stale; each result reports `snapshot.fetched_at`, `week_status` and `snapshot.stale`. Money is net of credits unless
a field says otherwise, in the dashboard currency (`CLOUD0_CURRENCY`; the `abs_usd` threshold key is a legacy name).

## Tools

All declare `annotations: {readOnlyHint: true}` and an `inputSchema`. Results carry `structuredContent` and the same
JSON as a text block. Bad arguments, unknown weeks or scopes are `isError: true` results; an unknown tool name is a
JSON-RPC `-32602`. Unknown arguments are ignored.

| Tool | Arguments | Result |
|---|---|---|
| `list_weeks` | `from`, `to` (ISO weeks), `limit` (1-60, default 12), `scope` | `weeks` (newest first): week, dates, `week_status`, `available`, `snapshot` {id, fetched_at, status_at_fetch, row_count, stale}, `total` {net, gross, credits, delta, flagged}, `pct_change`, `flagged` |
| `get_weekly_costs` | `week` (required), `scope` | week header plus `services` (largest net first, max 40; net/gross/credits/delta/flagged), `thresholds`, `note` |
| `get_anomalies` | `from`, `to`, `limit`, `scope` | `flagged_weeks` (newest first) with `flagged_services`, `thresholds`, `weeks_checked` |
| `get_notes` | `from`, `to`, `limit` | `notes` [{week, note (max 2000 chars), truncated}] |

Ranges are bounded to 60 weeks; `scope` is `all` (default) or a configured project id.

## Identity and visibility

cloud0 is single-tenant and company-internal; it has no per-user visibility rules. The tools therefore do **not**
declare `audience`, `conversation` or `asker_slack_id`, so Zer0 does not inject them. Access control is the bearer
token alone: give it only to Zer0, and let Zer0 decide who may ask about spend.
