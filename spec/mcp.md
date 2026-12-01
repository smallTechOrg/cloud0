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
  the cloud0 password is not accepted as an MCP token. Tool calls may also carry the person's identity
  (`X-Zer0-Identity`, see *Identity* below).

## Read-only, snapshots only

Tools read stored snapshots and notes through the same store/`costtable`/`attribution` code as the REST API
(`costInput`, `weeklyByTable`, `snapshotDetail` are shared with the handlers). They never query BigQuery, never
refresh and never write (no note editing, no settings). The newest week may therefore be partial or stale. Money is
net of credits unless a field says otherwise, in the dashboard currency (`CLOUD0_CURRENCY`; the `abs_usd` threshold
key is a legacy name).

## On every result

- **`url`**: absolute link to the dashboard page for the result, built from `CLOUD0_PUBLIC_URL`
  (`<CLOUD0_PUBLIC_URL>/#cost`). Omitted when the variable is unset, and on `isError` results. The web UI is one
  page with hash tabs (`web/src/lib/tabs.ts`); the week, scope, cost view and drill-down are in-page state, so the
  link opens the Cost tab and cannot pre-select a week, service or drill-down. All current tools link to `#cost`
  (notes are edited there too).
- **Provenance**: every week in a cost result has `week_status` and `snapshot` {id, fetched_at, status_at_fetch,
  run_id, row_count, stale}; `snapshot` is null and `available` false when the week was never fetched. Single-week
  results (`get_weekly_costs`, `get_cost_breakdown`, `get_top_movers`) add to `snapshot`: `projects` (max 50),
  `formula`, `all_projects_total` {net, gross, credits} (unscoped) and `source` {name, job_id, bytes_processed,
  bytes_billed, cache_hit} of the BigQuery job that the refresh ran. The SQL text is not returned.
- **Credits**: every cost cell has `net`, `gross`, `credits` (credits ≤ 0). Single-week results add `credits`
  {gross, credits, net, credits_pct_of_gross, most_credited (max 10, most negative first)}. Snapshots store one
  credits sum per row, not `credits.type`, so there is no split by kind of credit (committed use, free tier, promotion).

## Tools

All declare `annotations: {readOnlyHint: true}` and an `inputSchema`. Results carry `structuredContent` and the same
JSON as a text block. Bad arguments, unknown weeks, scopes or names are `isError: true` results; an unknown tool name
is a JSON-RPC `-32602`. Unknown arguments are ignored. Descriptions are written for Zer0's model: what the tool
returns, when to use it (and which tool to use instead), and that the result has a dashboard link.

| Tool | Arguments | Result |
|---|---|---|
| `list_weeks` | `from`, `to` (ISO weeks), `limit` (1-60, default 12), `scope` | `weeks` (newest first): week, dates, `week_status`, `available`, `snapshot`, `total` {net, gross, credits, delta_abs, delta_pct, flagged}, `pct_change`, `flagged` |
| `get_weekly_costs` | `week` (required), `scope` | week header plus `services` (largest net first, max 40; net/gross/credits/delta/flagged), `credits`, `thresholds`, `note` |
| `get_cost_breakdown` | `week` (default: last complete week), `by`, `service`, `sku`, `label_key`, `scope`, `top` (1-50, default 20) | week header (`total` = what was counted, after filters) plus `items` (largest net first; `name`, qualifiers, net/gross/credits/delta/flagged), `item_count`, `items_truncated`, `other` {count, net, gross, credits} for the items beyond `top`, `credits`, `filter`, `thresholds` |
| `get_cost_trend` | `name` (required), `by`, `service`, `sku`, `label_key`, `from`, `to`, `limit`, `scope` | `item`, `points` (newest first: week, dates, `week_status`, `available`, `snapshot`, net/gross/credits/delta/flagged; a fetched week without cost for the item is 0, an unfetched week has no numbers), `summary` {weeks_with_data, total, average_net, min, max, change {from_week, to_week, abs, pct}} |
| `get_top_movers` | `week` (default: last complete week), `by`, `service`, `sku`, `label_key`, `scope`, `top` (1-20, default 5), `min_change` (≥ 0) | week header plus `previous_week` {week, available, snapshot}, `top_by_abs`, `top_by_pct` (each mover: `name`, net, `previous_net`, delta_abs, delta_pct, flagged, `new`, `gone`), `mover_count`, `credits` |
| `get_anomalies` | `from`, `to`, `limit`, `scope` | `flagged_weeks` (newest first) with `flagged_services`, `thresholds`, `weeks_checked` |
| `get_notes` | `from`, `to`, `limit` | `notes` [{week, note (max 2000 chars), truncated}] |

Ranges are bounded to 60 weeks; `scope` is `all` (default) or a configured project id. A week without a snapshot is
not an error: the result has `available: false`, empty lists and a `message`. `get_top_movers` compares with the
previous ISO week's latest snapshot; without one the lists are empty and `message` says so. Movers that were 0 the week
before have no percentage: they are `new` and appear only in `top_by_abs`.

### Dimensions (`by`)

Only what the snapshot rows store (`snapshot_rows`: project, service, SKU, resource name, labels, gross, credits, net
per ISO week). Each dimension is turned into a Cost-table-shaped table by `costtable`, so totals, deltas and anomaly
flags follow the same rules as the dashboard.

| `by` | Groups by | Notes |
|---|---|---|
| `service` (default) | Cost-table column (the configured layout, else one per `service.description`) | names also match the raw service descriptions a column aggregates |
| `project` | `project_id` | |
| `sku` | service + SKU description | item has `service` |
| `resource` | project + `resource.name`; rows without one are `(unattributed)` | item has `project` |
| `cloud_run_service` | project + last segment of `resource.name` on Cloud Run rows (`attribution.CloudRunResource`, as the rightsizing check does) | services and jobs; Cloud Run rows without a resource name are left out; item has `project` |
| `product`, `environment` | cloud0's attribution: label and rule engine plus the stored `(shared)` allocation mode, as `GET /cost/by-product/weeks` | item has `kind` (product, environment, shared, unattributed); `isError` when attribution is not wired |
| `label` | raw value of the GCP label `label_key` (e.g. `app`, `product`, `env`) | unlabelled cost is `(no label)`; `labels_captured` false when the snapshot has no labels stored |

`service` and `sku` filter rows first (case-insensitive) and work with `project`, `sku`, `resource`,
`cloud_run_service` and `label`; with other `by` values they are an error rather than being silently ignored. An
unknown service or SKU filter, and an unknown `name` in `get_cost_trend`, is an `isError` that lists the known names
(max 40). A name that matches several items (the same resource name in two projects) is an error asking for `scope`.

Not available, because snapshots do not store it: credits by type, cost by region/location, per-day values (the daily
rows exist but MCP is weekly), and anything below the resource name (Cloud Run revisions).

## Identity and visibility

cloud0 is single-tenant and company-internal; it has no per-user visibility rules. The tools therefore do **not**
declare `audience`, `conversation` or `asker_slack_id`, so Zer0 does not inject them. The bearer token
authenticates Zer0 (the service); the person asking is identified by `X-Zer0-Identity` (below).

## Identity (Zer0 identity contract v1, section A)

Code: `internal/zer0` (verification), `internal/httpapi/mcp_identity.go` (enforcement).

- Zer0 keeps sending the bearer token **and** adds `X-Zer0-Identity: <JWT>` naming the person.
- On when `CLOUD0_ZER0_ISSUER` and `CLOUD0_ZER0_TENANT` are set. Verification: RS256 signature with a key from the
  issuer's JWKS (found through `{iss}/.well-known/openid-configuration`; cached for the response's max-age, at most
  1 h; an unknown `kid` triggers one refetch, at most every 10 s), `iss` = the configured issuer, `aud` contains
  `cloud0`, `exp`/`iat` with 60 s skew and `exp - iat ≤ 300 s`, `typ` = `zer0-identity`, `sub` present, `tenant` =
  `CLOUD0_ZER0_TENANT`.
- Roles: `roles` holds the person's cloud0 roles (`viewer < editor < admin`). Every tool is a read and needs
  `viewer`+. Tools that change something would need `editor`+ (none exist).
- Only `tools/call` is checked. `initialize`, `ping` and `tools/list` are not filtered (Zer0 filters what it offers).
- A refused call is a **tool result** with `isError: true` and a plain reason, never a JSON-RPC error:

  | Case | Text |
  |---|---|
  | no cloud0 role (or only tenant roles) | You don't have access to cloud0. Ask a Zer0 admin. |
  | token for another tenant | You don't have access to cloud0 in this organisation. Ask a Zer0 admin. |
  | invalid token (signature, iss, aud, expired, typ, unknown kid, malformed) | Your Zer0 identity could not be verified, so cloud0 refused the call. Try again; if it keeps failing, tell a Zer0 admin. |
  | Zer0's discovery/JWKS unreachable | cloud0 could not check your Zer0 identity right now (Zer0's signing keys did not load). Try again shortly. |
  | header missing and `CLOUD0_REQUIRE_IDENTITY=true` | cloud0 needs to know who is asking, and this call carried no Zer0 identity. Ask through Zer0. |

- Rollout: `CLOUD0_REQUIRE_IDENTITY` (default `false`). False: a call without the header runs as before and is
  logged with `identity: "no identity"`; a call **with** the header is always verified and enforced. True: a missing
  or invalid header is refused. If the header arrives while `CLOUD0_ZER0_ISSUER` is unset there is nothing to verify
  against: it is ignored and logged (`REQUIRE_IDENTITY=true` without an issuer is a startup error).
- Logging (`msg: "mcp identity"`): `sub`, `tenant`, `tool`, role and `decision`. The token is never logged.
