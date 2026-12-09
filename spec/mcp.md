# cloud0 as an MCP server (for Zer0)

cloud0 exposes its cost data to **Zer0**, the master agent, over the Model Context Protocol: read tools, plus a few
write tools (see *Write tools*) that Zer0 confirms with the person first. Contract mirrors tools0's `spec/mcp.md`.
Code: `internal/httpapi/mcp.go` (reads), `internal/httpapi/mcp_write.go` (writes).

## Transport

- `POST /mcp`: Streamable HTTP, stateless, JSON responses only (no SSE, no session id). JSON-RPC 2.0:
  `initialize`, `notifications/initialized` (202, no body), `ping`, `tools/list`, `tools/call`. No batches (400).
  `GET /mcp` answers 405.
- Protocol version: echoes the client's `protocolVersion` when it is `2025-06-18` or `2025-03-26`, else `2025-06-18`.
- **Auth:** `Authorization: Bearer <token>`, compared in constant time against `CLOUD0_MCP_TOKEN` (comma-separated
  list allowed). Unset or empty = **disabled**: every call is 401. Missing or wrong token: HTTP 401 with a JSON-RPC
  error body. The route bypasses the Zer0 sign-in gate (an agent cannot sign in) but never the bearer check. Every
  tool call must also carry the person's identity (`X-Zer0-Identity`, see *Identity* below).

## Read tools: snapshots only

The read tools read stored snapshots and notes through the same store/`costtable`/`attribution` code as the REST API
(`costInput`, `weeklyByTable`, `snapshotDetail` are shared with the handlers). They never query BigQuery, never
refresh and never write. The newest week may therefore be partial or stale. Money is
net of credits unless a field says otherwise, in the dashboard currency (`CLOUD0_CURRENCY`; the `abs_usd` threshold
key is a legacy name).

## On every result

- **`url`**: absolute link to the dashboard page for the result, built from `CLOUD0_PUBLIC_URL`
  (`<CLOUD0_PUBLIC_URL>/#cost`). Omitted when the variable is unset, and on `isError` results. The web UI is one
  page with hash tabs (`web/src/lib/tabs.ts`); the week, scope, cost view and drill-down are in-page state, so the
  link opens the Cost tab and cannot pre-select a week, service or drill-down. Read tools and the note, anomaly and
  refresh writes link to `#cost`; `propose_alert_change` links to `#alerts`.
- **Provenance**: every week in a cost result has `week_status` and `snapshot` {id, fetched_at, status_at_fetch,
  run_id, row_count, stale}; `snapshot` is null and `available` false when the week was never fetched. Single-week
  results (`get_weekly_costs`, `get_cost_breakdown`, `get_top_movers`) add to `snapshot`: `projects` (max 50),
  `formula`, `all_projects_total` {net, gross, credits} (unscoped) and `source` {name, job_id, bytes_processed,
  bytes_billed, cache_hit} of the BigQuery job that the refresh ran. The SQL text is not returned.
- **Credits**: every cost cell has `net`, `gross`, `credits` (credits ≤ 0). Single-week results add `credits`
  {gross, credits, net, credits_pct_of_gross, most_credited (max 10, most negative first)}. Snapshots store one
  credits sum per row, not `credits.type`, so there is no split by kind of credit (committed use, free tier, promotion).

## Tools

Read tools declare `annotations: {readOnlyHint: true}`; write tools do not (see *Write tools*). All have an `inputSchema`. Results carry `structuredContent` and the same
JSON as a text block. Bad arguments, unknown weeks, scopes or names are `isError: true` results; an unknown tool name
is a JSON-RPC `-32602`. Unknown arguments are ignored. Descriptions are written for Zer0's model: what the tool
returns, when to use it (and which tool to use instead), and that the result has a dashboard link.

| Tool | Arguments | Result |
|---|---|---|
| `list_weeks` | `from`, `to` (ISO weeks), `limit` (1-60, default 12), `scope` | `weeks` (newest first): week, dates, `week_status`, `available`, `snapshot`, `total` {net, gross, credits, delta_abs, delta_pct, flagged}, `pct_change`, `flagged` |
| `get_weekly_costs` | `week` (required), `scope`, `limit` (1-50, default 20) | week header plus `services` (largest net first, at most `limit`; net/gross/credits/delta/flagged), `service_count` (all services), `truncated` (also as `services_truncated`), `credits` (over all services), `thresholds`, `note` |
| `get_cost_breakdown` | `week` (default: last complete week), `by`, `service`, `sku`, `label_key`, `scope`, `limit` (1-50, default 20; `top` is the old name, still accepted) | week header (`total` = what was counted, after filters) plus `items` (largest net first; `name`, qualifiers, net/gross/credits/delta/flagged), `item_count`, `truncated` (also as `items_truncated`), `other` {count, net, gross, credits} for the items beyond `limit`, `credits`, `filter`, `thresholds` |
| `get_cost_trend` | `name` (required), `by`, `service`, `sku`, `label_key`, `from`, `to`, `limit`, `scope` | `item`, `points` (newest first: week, dates, `week_status`, `available`, `snapshot`, net/gross/credits/delta/flagged; a fetched week without cost for the item is 0, an unfetched week has no numbers), `summary` {weeks_with_data, total, average_net, min, max, change {from_week, to_week, abs, pct}} |
| `get_top_movers` | `week` (default: last complete week), `by`, `service`, `sku`, `label_key`, `scope`, `limit` (1-20, default 5; `top` still accepted), `min_change` (≥ 0) | week header plus `previous_week` {week, available, snapshot}, `top_by_abs`, `top_by_pct` (each mover: `name`, net, `previous_net`, delta_abs, delta_pct, flagged, `new`, `gone`), `mover_count`, `truncated` (either list was cut), `credits` |
| `get_anomalies` | `from`, `to`, `limit`, `scope` | `flagged_weeks` (newest first) with `flagged_services`, `thresholds`, `weeks_checked`; each flagged week and service has `review` (null = open, else {state, reason, by, updated_at}) |
| `get_notes` | `from`, `to`, `limit` | `notes` [{week, note (max 2000 chars), truncated}] |

**Against the agent standard** (zer0 `spec/agent-standard.md` → MCP server). List results take `limit` and say
`truncated`. Two kept differences: in cost results `total` is the money total of the week (as on the dashboard), so the
count of all matches is `service_count` / `item_count` / `mover_count`; and the weekly tools (`list_weeks`,
`get_cost_trend`, `get_anomalies`, `get_notes`) take ISO weeks: `from`/`to` are weeks, `to` is included, and `limit`
counts weeks (default 12, max 60) — the "weekly figures" exception. `get_top_movers` is a ranking, so its default is 5.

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

## Write tools

Code: `internal/httpapi/mcp_write.go`. They carry **no** `readOnlyHint`, so Zer0 shows the person a Confirm/Cancel
card and calls them only after Confirm. Each declares `asker_slack_id` (Zer0 fills it in for the audit log), reuses
what the web UI calls, and needs the role the web UI needs for the same change (`auth.go → requiredRole`).

| Tool | Role | Arguments | What it does / result |
|---|---|---|---|
| `set_week_note` | editor | `week`, `note` (required; ≤ 10,000 chars), `append` (bool) | Same code as `PUT /annotations/{week}` (`saveAnnotation`). Replaces the note, or appends below it; `""` deletes. Result: `action` (created, updated, deleted, unchanged), `note`, `previous_note` |
| `review_anomaly` | editor | `week`, `state` (required: acknowledged, dismissed, open), `service` (omit = week total), `scope`, `reason` (≤ 500 chars) | Records a review of an existing flag in `anomaly_reviews` (migration 0009; `open` deletes the row). Refused when that week/service is not flagged in that scope. Result: `week`, `scope`, `service`, `state`, `review` {state, reason, by, updated_at} |
| `refresh_week` | admin | `week` (default: current week) | Same code as `POST /refresh` mode `week` (`runRefresh`): runs BigQuery. Refused while any refresh started less than 15 minutes ago (the latest row of `runs`, any trigger) or one is running. Result: `run_id`, `status`, `snapshots`, `bytes_billed`, `rate_limit`, `next_refresh_allowed_at` |
| `propose_alert_change` | admin | `policy` (full `projects/<p>/alertPolicies/<id>`), `change` (enable, disable) | Same alerts engine as `POST /alerts/preview` + `/alerts/apply`: opens one pull request on the infra repo (GitHub App, `CLOUD0_IAC_*`); nothing changes in GCP. Only cloud0-managed policies; refused when already in that state or when the infra repo is not configured. Result: `pr_url`, `pr_number`, `branch`, `files`, `warnings` |

Only enable/disable is exposed for alerts: a template update through the engine resets unspecified parameters to the
template defaults, so a narrow "set threshold" input could silently change other settings.

Audit: one log line per write call (`msg: "mcp write"`) with `tool`, `sub`, `tenant`, `role`, `asker_slack_id`, the
ids of the change (week, scope, service, state, run_id, policy, pr_number) and `outcome` (ok, refused with the reason,
error). Never tokens, note text or review reasons.

## Identity and visibility

cloud0 is single-tenant and company-internal; it has no per-user visibility rules. The read tools therefore do **not**
declare `audience`, `conversation` or `asker_slack_id`, so Zer0 does not inject them; write tools declare
`asker_slack_id` for the audit log only. The bearer token
authenticates Zer0 (the service); the person asking is identified by `X-Zer0-Identity` (below).

## Identity (Zer0 identity contract v1, section A)

Code: `internal/zer0` (verification), `internal/httpapi/mcp_identity.go` (enforcement).

- Zer0 keeps sending the bearer token **and** adds `X-Zer0-Identity: <JWT>` naming the person.
- On when `CLOUD0_ZER0_ISSUER` and `CLOUD0_ZER0_TENANT` are set. Verification: RS256 signature with a key from the
  issuer's JWKS (found through `{iss}/.well-known/openid-configuration`; cached for the response's max-age, at most
  1 h; an unknown `kid` triggers one refetch, at most every 10 s), `iss` = the configured issuer, `aud` contains
  `cloud0`, `exp`/`iat` with 60 s skew and `exp - iat ≤ 300 s`, `typ` = `zer0-identity`, `sub` present, `tenant` =
  `CLOUD0_ZER0_TENANT`.
- Roles: `roles` holds the person's cloud0 roles (`viewer < editor < admin`). Read tools need `viewer`+; write
  tools need `editor`+, and `admin` for `refresh_week` and `propose_alert_change`.
- Only `tools/call` is checked. `initialize`, `ping` and `tools/list` are not filtered (Zer0 filters what it offers).
- A refused call is a **tool result** with `isError: true` and a plain reason, never a JSON-RPC error:

  | Case | Text |
  |---|---|
  | no cloud0 role (or only tenant roles) | You don't have access to cloud0. Ask a Zer0 admin. |
  | token for another tenant | You don't have access to cloud0 in this organisation. Ask a Zer0 admin. |
  | invalid token (signature, iss, aud, expired, typ, unknown kid, malformed) | Your Zer0 identity could not be verified, so cloud0 refused the call. Try again; if it keeps failing, tell a Zer0 admin. |
  | Zer0's discovery/JWKS unreachable | cloud0 could not check your Zer0 identity right now (Zer0's signing keys did not load). Try again shortly. |
  | header missing | cloud0 needs to know who is asking, and this call carried no Zer0 identity. Ask through Zer0. |

- Always required (the `CLOUD0_REQUIRE_IDENTITY` switch was removed): a missing or invalid header is refused.
  `cloud0 serve` does not start without `CLOUD0_ZER0_ISSUER` and `CLOUD0_ZER0_TENANT`, so there is always an issuer to
  verify against.
- Logging (`msg: "mcp identity"`): `sub`, `tenant`, `tool`, role and `decision`. The token is never logged.
