# cloud0

Internal dashboard for a small GCP shop that replaces the hand-maintained "Tech Weekly Review" spreadsheet: it pulls the detailed billing export from BigQuery, stores an immutable snapshot per ISO week (Mon–Sun, UTC) and renders the weekly Cost table — net of credits — with drill-downs, provenance, anomaly flags, CSV export and notes. One Go binary serves the JSON API and the embedded Next.js UI on one origin. No AI in the product. Refresh runs on demand from the dashboard, and optionally on a schedule through `POST /api/jobs/refresh` (section on scheduled jobs).

Infrastructure as code: [`infra/terraform/`](infra/terraform/) (cloud0's own GCP footprint; Terraform or OpenTofu). To bring an **existing** project under Terraform, use [`tools/iac-export/`](tools/iac-export/): it maps the live project to import blocks and config that plan clean.

Design and contract: [`spec/`](spec/) (`architecture.md`, `api.md`, `data.md`, `ui.md`, `roadmap.md`). Build journal: [`NOTES.md`](NOTES.md).

**All commands below run from the repository root** (`/Users/sai/Workspace/Code/cloud0`) unless the code block says otherwise. The dashboard URL is **http://127.0.0.1:8087/app**; `/` is the public landing page (see *Landing page and access requests*).

## Scaffold vs. Phase 1 (this table describes the delta; Phase 1 is the target state of this repo)

| Area | Today (scaffold) | Phase 1 |
|---|---|---|
| Binary | `cloud0 serve \| migrate up \| migrate status \| version` | same |
| API | `GET /api/v1/health`, `GET /api/v1/config`; JSON error envelope; 404/405 envelopes | `cost/table`, `refresh`, `snapshots/{id}` (+ `breakdown`), `runs`, `settings`, `annotations/{week}` |
| Data | SQLite at `CLOUD0_DB_PATH`, migration `0001_init.sql` with the full Phase 1 schema (runs, run_sources, snapshots, snapshot_rows, annotations, settings) | repositories writing/reading those tables |
| BigQuery | credentials validated by a test (`SELECT 1`) | the partition-filtered billing query, startup dry-run reported in `/health` |
| UI | real Next.js shell embedded in the binary: title, API connection status, configuration summary, Cost tab with a labelled "Cost table arrives in Phase 1" placeholder, other tabs badged P2/P3/P4 | week picker, scope, Refresh, Cost table, drill-down, provenance, CSV, anomaly thresholds, run log, annotations; other tabs remain labelled stubs |
| Logging | one JSON line per HTTP request (`"msg":"request"`) | plus `refresh.start` / `source.done` / `refresh.done` |
| Tests | Go unit tests, real-BigQuery credentials test, cross-process boot test, Vitest, one Playwright health/shell spec | real-BigQuery integration tests, live smoke, the Playwright cost journey |

## Prerequisites (pinned)

| Tool | Version | Path |
|---|---|---|
| Go | 1.23.3 | `/opt/homebrew/bin/go` |
| Node.js | 22.23.1 (LTS) | `/Users/sai/.local/bin/node` |
| pnpm | 11.7.0 | asdf shim `pnpm`; the `make` targets run it on Node 22 as `/Users/sai/.local/bin/node $(asdf which pnpm)` because the shim itself is bound to a newer Node and pnpm 11 ignores `use-node-version` |
| Playwright Chromium | installed once by `pnpm exec playwright install chromium` | `~/Library/Caches/ms-playwright` |

If you call `pnpm` directly (outside `make`), make sure it runs on Node 22: `/Users/sai/.local/bin/node "$(asdf which pnpm)" <args>` — or `make <target> PNPM=pnpm` when your own `pnpm` already uses Node 22.

Direct `go` commands need `GO111MODULE=on GOTOOLCHAIN=local` on this machine (`GO111MODULE=off` is persisted in the user's global Go env and Go 1.23.3 must not auto-download a newer toolchain). The `make` targets export both; prefix them yourself when calling `go` directly, e.g. `GO111MODULE=on GOTOOLCHAIN=local /opt/homebrew/bin/go test ./internal/... -count=1`.

Go dependencies are pinned to the newest releases whose `go.mod` accepts Go 1.23: `modernc.org/sqlite v1.39.0`, `github.com/pressly/goose/v3 v3.26.0`, `cloud.google.com/go/bigquery v1.70.0`, `github.com/joho/godotenv v1.5.1`. Frontend: `next 16.4.3`, `react 19.3.1`, `typescript 5.9.3`, `vitest 5.0.5`, `@playwright/test 1.64.1` (exact pins in `web/package.json`, lockfile committed).

## Summary (home page)

Opening cloud0 lands on **Summary** (`#summary`; every other tab keeps its own hash). It lists the major issues across `CLOUD0_GCP_PROJECTS`, most severe first, each with a one-line explanation, the key number and a link to the tab (or GCP console page) with the details; checks that pass are collapsed into a short OK list, so the page also works as a daily health checklist:

- **Broken Cloud Run services and jobs**: services whose ready condition failed, jobs that cannot run (for example their container image was deleted) or whose latest execution failed. Read with the Cloud Run Admin API (`roles/run.viewer`), cached 3 minutes.
- **Open alert incidents**, **alert coverage gaps** and **cloud0 changes stuck on the infra repo** (plan failed, not merged, apply failed).
- **Spend increases** from the latest `POST /api/jobs/spend-check` run (runs are now stored; see *Spend increase alerts*).
- **Budget vs forecast** for this month (cloud0 targets and fixed-amount GCP budgets).
- **Unattributed cost** of the last settled week, with the top 3 unlabelled resources (shared cost, product `common` or `shared`, is fine).
- **Cost data freshness** (warns when the last successful refresh is older than 36 h), **top errors this week** and **rightsizing savings**.

A check whose source fails shows as *unknown* with the error; the others still load (`GET /api/v1/summary`, `spec/api.md → Summary`).

## Landing page and access requests

`/` is a public product page for cloud0 (no sign-in; `robots.txt` keeps `/app`, `/api` and `/login` out of search engines). Its **Request access** form posts to `POST /api/v1/access-requests`, which stores the request in the `access_requests` table (migration 0008). Nothing is emailed: review requests in the dashboard's last tab, **Access requests**, where Approve and Decline only record the decision; onboarding is manual (with Zer0 sign-in: give the person a cloud0 role in Zer0, see *Sign in with Zer0*). Spam limits: a hidden honeypot field, 5 requests per client IP per hour, 200 stored requests per 24 h overall, and one request per email per 24 h (`spec/api.md → Access requests`). The dashboard moved to **`/app`** (tabs `/app#cost`, …); old `/#cost` links are forwarded, and a signed-in browser opening `/` goes straight to `/app`.

## Sign in with Zer0

Zer0 is the identity hub of smallTech's agents (the *Zer0 identity contract v1*). **Sign in with Google through Zer0 is the only way into cloud0**: there is no password, no HTTP Basic auth and no unauthenticated mode. `cloud0 serve` refuses to start (exit 2) unless `CLOUD0_ZER0_ISSUER`, `CLOUD0_ZER0_CLIENT_ID`, `CLOUD0_ZER0_CLIENT_SECRET`, `CLOUD0_ZER0_TENANT` and `CLOUD0_PUBLIC_URL` are all set. cloud0's `/login` page shows **Sign in with Google**: cloud0 sends the browser to Zer0 (OIDC authorization code with PKCE, state and nonce), Zer0 signs the person in with Google (once for every agent), and on `/auth/zer0/callback` cloud0 exchanges the code, verifies the ID token and starts **its own** 12-hour session (`cloud0_user` cookie). **Sign out** in the top bar ends only cloud0's session. The person's cloud0 role comes from Zer0:

| Role in Zer0 for cloud0 | May |
|---|---|
| `viewer` | see the dashboard and every read |
| `editor` | also change things: week notes, attribution rules, targets, alert and label changes, LLM proposals |
| `admin` | also refresh from BigQuery, change settings and limits, review access requests |

Nobody without a cloud0 role gets in (Zer0 shows "You don't have access"); role changes in Zer0 apply at the next sign-in. Service callers authenticate on their own paths, not as people: Cloud Scheduler on `/api/jobs/*` (Google OIDC, see *Spend increase alerts*) and Zer0 on `/mcp` (bearer token plus identity, below).

**Local use** needs the Zer0 settings too: register a client in Zer0 (or a local Zer0) with the redirect URI `http://127.0.0.1:8087/auth/zer0/callback`, and set `CLOUD0_PUBLIC_URL=http://127.0.0.1:8087`. To call the API with `curl`, copy the `cloud0_user` cookie from the signed-in browser (`curl -b 'cloud0_user=…'`). The automated tests run the binary with a throwaway Zer0 config and a session minted for its client secret (`internal/testenv`), so they never contact Zer0.

**Access requests and Zer0.** The public landing page and its **Request access** form stay as they are: they are how someone without a role asks. An admin sees the request in the **Access requests** tab; Approve/Decline only record the decision. To actually let the person in, a Zer0 tenant owner/admin gives their Google account a cloud0 role in Zer0 (for a `smalltech.in` account, domain auto-join may already have made them a tenant member); the person then uses Sign in with Google.

**MCP.** Every `tools/call` on `POST /mcp` must carry, next to the bearer token, a valid `X-Zer0-Identity` header from Zer0 (`spec/mcp.md → Identity`): read tools need `viewer`. A call without it is refused.

Write tools (`spec/mcp.md → Write tools`) have no `readOnlyHint`, so Zer0 asks the person to confirm in Slack before calling them; each result says what changed and links into cloud0, and each call writes one `mcp write` audit log line (sub, tool, Slack asker, ids; never tokens or note text):

| Tool | Role | Does |
|---|---|---|
| `set_week_note` | editor | Add, append to, replace or delete (empty `note`) a week's note — same code as the Cost tab. |
| `review_anomaly` | editor | Acknowledge, dismiss or reopen an anomaly flag (a week, or a service in it); `get_anomalies` shows the review. Stored in `anomaly_reviews` (migration 0009). |
| `refresh_week` | admin | Re-fetch one week from BigQuery now. At most one refresh every 15 minutes (any refresh counts) and never while one runs. |
| `propose_alert_change` | admin | Enable or disable a cloud0-managed alert policy by opening a pull request on the infra repo (needs `CLOUD0_IAC_REPO` and the GitHub App); returns the PR link. |

**Register in Zer0:** client id `cloud0`, its client secret (into the Secret Manager secret `cloud0-zer0-client-secret`, read as `CLOUD0_ZER0_CLIENT_SECRET`; see Deploy to Cloud Run → Secrets), and the exact redirect URI **`https://cloud0.smalltech.in/auth/zer0/callback`** (`CLOUD0_PUBLIC_URL` + `/auth/zer0/callback`).

## 1. Configure

```sh
# working directory: repo root
cp .env.example .env
# then edit .env — see the table below
```

`.env` is gitignored and never committed; the repo is public, so project IDs, billing account IDs, table names and key paths live only there. `serve` and `migrate` load `./.env` when present without overriding variables already set in the environment.

| Variable | Required | Default | Purpose |
|---|---|---|---|
| `GOOGLE_APPLICATION_CREDENTIALS` | no | unset → Application Default Credentials | Absolute path to the read-only service-account key, outside the repo. Unset on Cloud Run. |
| `CLOUD0_GCP_PROJECTS` | yes | — | Comma-separated billed project IDs; populates the scope dropdown. |
| `CLOUD0_BILLING_ACCOUNT_ID` | no (Phase 4) | — | Billing account for the Budgets API. |
| `CLOUD0_BILLING_EXPORT_TABLE` | yes | — | Fully-qualified `project.dataset.table` of the detailed billing export. |
| `CLOUD0_BIGQUERY_PROJECT` | yes | — | Project that runs BigQuery jobs (`roles/bigquery.jobUser`). |
| `CLOUD0_PORT` | no | `8087` | Listen port (falls back to `PORT` when unset). |
| `CLOUD0_BIND` | no | `127.0.0.1` | Bind address; the Dockerfile sets `0.0.0.0`. |
| `CLOUD0_DB_PATH` | no | `./data/cloud0.db` | SQLite file; parent directory created if missing. |
| `CLOUD0_DATABASE_URL` | no (yes on Cloud Run) | unset | Postgres instead of the SQLite file: `postgres://user:password@host:5432/db?sslmode=require`. Cloud Run uses the `cloud0` database on Cloud SQL, from Secret Manager `cloud0-database-url`. Secret. |
| `CLOUD0_FIRST_WEEK` | no | `2026-W18` | First ISO week shown / covered by Refresh all. |
| `CLOUD0_SETTLE_HOURS` | no | `48` | Hours after a week ends before it is labelled `final`. |
| `CLOUD0_PARTITION_MARGIN_DAYS` | no | `1` | Days added on each side of the `_PARTITIONTIME` filter. |
| `CLOUD0_LOG_LEVEL` | no | `info` | `debug` / `info` / `warn` / `error`. |
| `CLOUD0_CURRENCY` | no | `INR` | 3-letter ISO 4217 code of the billing export's `currency` column. Display only: used to format every money value; no conversion is applied. |
| `CLOUD0_COST_COLUMNS` | no | unset → dynamic | Cost-table service columns. Unset: one column per billing service with cost in the range, largest net first. Set: `;`-separated `[key:]Label[=Service\|Service…]` pinned in that order; unlisted services with cost are appended as extra columns. Example in `.env.example`. Invalid → exit 2. |
| `CLOUD0_VENDOR_COLUMNS` | no | unset | Vendor stub columns after "% change", `;`-separated `id:Label` (e.g. `groq:AI Cost (Groq); claude:claude (usage)`). A `groq` entry also shows the Groq quota rows on the Limits tab. |
| `CLOUD0_LLM_API_KEY` | no | unset | A router0 key (router0 is smallTech's OpenAI-compatible LLM gateway; all LLM calls go through it). Enables the optional LLM rule proposer (`POST /api/v1/attribution/propose`). Unset = disabled (503, no outbound call). Proposals are never applied automatically; prompts carry resource names/labels only, no amounts. Secret: keep in `.env`; on Cloud Run it comes from Secret Manager `cloud0-router0-api-key`. |
| `CLOUD0_LLM_BASE_URL` | no | `https://api.router0.smalltech.in/v1` | router0's OpenAI-compatible base URL; the proposer POSTs to `<base>/chat/completions`. |
| `CLOUD0_LLM_MODEL` | no | `claude-sonnet-5-5` | router0 model id used by the rule proposer. |
| `CLOUD0_IAC_REPO` | no | unset | The Terraform infra repository (`owner/repo`) that alert changes are proposed on as pull requests. cloud0 never writes alerting config to GCP. See section 10. |
| `CLOUD0_GITHUB_APP_ID` | no | unset | Numeric id of the GitHub App cloud0 uses on that repo. |
| `CLOUD0_GITHUB_APP_INSTALLATION_ID` | no | unset | Id of the App's installation on that repo. |
| `CLOUD0_GITHUB_APP_KEY_FILE` | no | unset | Absolute path to the App's private key (PEM). Secret: keep it outside the repo (on Cloud Run it is mounted from Secret Manager `cloud0-github-app-key`). Any of these four unset = Alerts and Budgets are read-only: previews work, Apply answers `503 alerts_not_configured` naming the missing variables. |
| `CLOUD0_IAC_BRANCH` | no | `main` | Base branch of the infra repo (its CI applies on merge to it). |
| `CLOUD0_IAC_DIR` | no | `gcp/{project}` | Terraform root of a project inside the infra repo; `{project}` is replaced by the project id. |
| `CLOUD0_IAC_AUTOMERGE` | no | `true` | `true`: cloud0 squash-merges its own pull requests when the checks pass and the plan is safe (section 10). `false`: a human merges them. |
| `CLOUD0_JOBS_AUDIENCE` | no | unset | Audience(s), comma-separated, the Google OIDC ID token of a scheduled job must carry (`POST /api/jobs/spend-check`, `POST /api/jobs/refresh`). |
| `CLOUD0_JOBS_INVOKERS` | no | unset | Comma-separated service-account emails allowed to call `/api/jobs/*`. Either unset = jobs answer `503 jobs_not_configured`. |
| `CLOUD0_LABELS_CREDENTIALS` | no | unset | **Local development only.** Absolute path to a key of the labels-writer account. Ignored when `CLOUD0_LABELS_IMPERSONATE` is set; prefer impersonation, even locally. Secret: keep the key outside the repo, and delete it when done. |
| `CLOUD0_LABELS_IMPERSONATE` | no | unset | **Recommended.** Email of the **labels-writer** service account (a separate, least-privilege account; see "Assign products and labels"), e.g. `cloud0-labels@<PROJECT_ID>.iam.gserviceaccount.com`. cloud0 impersonates it with its own credentials (ADC; on Cloud Run `cloud0-reader`), which need `roles/iam.serviceAccountTokenCreator` on it: short-lived tokens, no key. Wins over `CLOUD0_LABELS_CREDENTIALS`. Must be a service-account email, or label writes stay off. Unset (and no key) = the Attribution tab still assigns products with cloud0 rules and shows `gcloud` / Terraform for labels, but cannot write them. The deploy sets it to `cloud0-labels@<GCP_PROJECT_ID>` (override with the repository variable of the same name). |
| `CLOUD0_MCP_TOKEN` | no | unset | Bearer token(s), comma-separated, for the MCP endpoint `POST /mcp` used by the Zer0 master agent (see `spec/mcp.md`). Unset/empty = endpoint disabled (always 401). The route bypasses the sign-in gate but never the token check, and every tool call also needs a valid `X-Zer0-Identity`. Secret: generate with `openssl rand -hex 32`; on Cloud Run it comes from Secret Manager `cloud0-mcp-token`. |
| `CLOUD0_PUBLIC_URL` | yes (to serve) | unset | The address people open cloud0 at; the Zer0 redirect URI is `CLOUD0_PUBLIC_URL/auth/zer0/callback`, e.g. `https://cloud0.example.com` (absolute http(s) URL, no query or fragment; a trailing `/` is dropped). MCP results link to the dashboard with it (`url`). The deploy reads it from the `CLOUD0_PUBLIC_URL` repository secret (the repo is public). |
| `CLOUD0_ZER0_ISSUER` | yes (to serve) | unset | Zer0's public base URL, exactly its `iss` (https; http only for localhost). Verifies sign-in ID tokens and `X-Zer0-Identity` on `/mcp`. Keys come from its OIDC discovery and JWKS (cached ≤ 1 h). |
| `CLOUD0_ZER0_TENANT` | yes (to serve) | unset | The Zer0 tenant slug this cloud0 serves (e.g. `smalltech`); tokens for any other tenant are refused. |
| `CLOUD0_ZER0_CLIENT_ID` | yes (to serve) | unset | cloud0's OIDC client id in Zer0 (normally `cloud0`), for Sign in with Google through Zer0 (see *Sign in with Zer0*). |
| `CLOUD0_ZER0_CLIENT_SECRET` | yes (to serve) | unset | Its client secret. Also signs cloud0's session cookies, so rotating it signs everyone out. Secret: on Cloud Run it comes from Secret Manager `cloud0-zer0-client-secret`. |
| `CLOUD0_SMOKE_WEEK` | tests only | `2026-W42` | A known complete, non-empty week for smoke/e2e tests. |
| `CLOUD0_E2E_PORT` | tests only | `8097` | Port Playwright starts the binary on. |

Missing or invalid required variables make `serve`/`migrate` exit with status 2 and a message naming the variable.

## 2. Build

```sh
# working directory: repo root
make web-install          # cd web && pnpm install --frozen-lockfile
make web-build            # cd web && pnpm build, then sync web/out → internal/webui/dist
make build-go             # /opt/homebrew/bin/go build -o bin/cloud0 ./cmd/cloud0
./bin/cloud0 version      # verify: prints "cloud0 0.1.0"
```

`make build` runs all three. `make build-go` alone also works without Node: the binary then serves a labelled placeholder page (`/api/v1/health` reports `"ui":"placeholder"`) until `make web-build && make build-go` is run again.

Playwright's browser is installed once:

```sh
# working directory: web
/Users/sai/.local/bin/node "$(asdf which pnpm)" exec playwright install chromium
```

## 3. Migrate

```sh
# working directory: repo root
./bin/cloud0 migrate up        # applies pending migrations to CLOUD0_DB_PATH
./bin/cloud0 migrate status    # verify: lists 0001_init.sql with an "Applied At" timestamp
```

`make migrate` runs both. `serve` refuses to start (exit 3) while migrations are pending.

## 4. Run

```sh
# working directory: repo root
./bin/cloud0 serve
```

Open **http://127.0.0.1:8087/** (set `CLOUD0_PORT=8087` in `.env`; 8087 is also the default). Expected (Phase 1): the cloud0 header with a week picker defaulting to the last complete week, scope "All billed projects", the Cost table with every row reading "not fetched — Refresh", and the status line `connected · db ok · migrations current · bigquery ok`. The terminal prints one JSON line per request. Stop with Ctrl-C (graceful shutdown).

Verify from another terminal (the API needs a Zer0 session: sign in with Google in the browser, then pass its `cloud0_user` cookie, e.g. `curl -b "cloud0_user=$COOKIE"`; the examples leave it out):

```sh
# working directory: repo root
curl -s http://127.0.0.1:8087/health          # public probe: {"status":"ok","version":"dev"} (CLOUD0_VERSION; the deploy sets the commit)
curl -s http://127.0.0.1:8087/api/v1/health   # {"ok":true,"version":"0.1.0","db":"ok","migrations":"current","ui":"real","bigquery":{"status":"ok",...}}
curl -s http://127.0.0.1:8087/api/v1/config   # {"projects":[...],"first_week":"2026-W18","current_week":"...","default_week":"...",...}
curl -s -X POST http://127.0.0.1:8087/api/v1/refresh -d '{"mode":"week","week":"2026-W42"}'
curl -s http://127.0.0.1:8087/api/v1/cost/table | jq '.rows[] | select(.week=="2026-W42")'    # jq is optional
```

`make run` is the same as `./bin/cloud0 serve`.

## 5. Test

```sh
# working directory: repo root
make test        # go vet ./... ; go test ./internal/... ; go test ./tests/... -p 1
make web-test    # cd web && pnpm test        (Vitest)
make e2e         # cd web && pnpm exec playwright test   (starts ./bin/cloud0 on CLOUD0_E2E_PORT with a temp DB)
```

- `make test` includes `internal/testenv`'s `TestCredentialsAlive`, which runs a real `SELECT 1` on BigQuery with the key from `.env`; it skips (and the gate is **not** green) only when the BigQuery variables are absent.
- `tests/scaffold` builds the binary, migrates a temp DB, starts `serve` on an OS-assigned port and checks health, the served UI, its CSS/JS and the request log. It needs `make web-build` to have run first.
- `tests/smoke` (Phase 1 live smoke) runs `make build`, migrates a temp DB, starts `serve` on an OS-assigned port with the real `.env` BigQuery settings, waits for `health.bigquery.status == "ok"`, refreshes `CLOUD0_SMOKE_WEEK` (default `2026-W42`), asserts Compute Engine net > 0 and Total GCP = Σ services ± 0.005, fetches `/` and every linked CSS/JS, checks the `request` / `refresh.done` log lines, then stops the server and deletes the temp DB. It runs for real against BigQuery (one query, well under 200 MB) and takes a few minutes because it rebuilds the UI. Run it alone with `GO111MODULE=on GOTOOLCHAIN=local /opt/homebrew/bin/go test ./tests/smoke/ -count=1 -v -timeout 15m`.
- `tests/smoke/live_phase2_test.go` starts its own server, runs `refresh` mode `all` and then the smoke week against real GCP, and asserts the Phase 2 gate checks (section 8). Run it alone with `... go test ./tests/smoke/ -run Phase2 -count=1 -v`.
- Every test uses its own temp SQLite file; nothing touches `./data/cloud0.db`. With `CLOUD0_TEST_DATABASE_URL=postgres://…` set, each test gets its own schema on that Postgres server instead (CI runs the suite both ways).

Gates (`spec/roadmap.md`):

```sh
# working directory: repo root
make scaffold-gate   # build → migrate → test
make gate            # Phase 1 gate: build → migrate → test (vet, internal, tests/scaffold + tests/smoke) → web-test → e2e
```

## 6. Phase 1 walkthrough (how to test it by hand)

```sh
# working directory: repo root
make build && ./bin/cloud0 migrate up && ./bin/cloud0 serve
```

Open **http://127.0.0.1:8087/** (needs the BigQuery variables from section 1 in `.env`). Then:

1. **First load.** The week picker defaults to the last complete week, scope is "All billed projects", and every row reads "not fetched — Refresh" (never zeros).
2. **Refresh all weeks.** Click it (about 10–30 s, progress text visible): every week fills from the first week to the current one with one BigQuery job. The current week is badged *partial*, last week *settling* or *final*.
3. **Reconcile.** Compare Total GCP of a known week with the spreadsheet; expect roughly equal (small differences come from the sheet's manual day boundaries).
4. **Drill down.** Click a Compute Engine cell: the inspector shows the exact SQL, parameters, BigQuery job id, bytes, fetch time and status. The SKU list appears; click a SKU for resource rows with gross / credits / net. Networking shows gross > net (discount credits); VM manager shows 0 net with gross offset by credits.
5. **Export CSV.** Click **Export CSV** and open the file in a spreadsheet: same header order, 2-dp values.
6. **Anomaly thresholds.** Change them to 5% / 5: more rows are flagged. Set them back. They persist across reload.
7. **Notes.** Type a note on the selected week, Save, reload: it persists (also across a server restart).
8. **Run log.** Open the run log drawer: runs with duration, rows and bytes billed.
9. **Scope.** Switch to one project: numbers change and provenance shows the scope-filter line.

Single-week refresh from the shell:

```sh
# working directory: repo root
curl -s -X POST http://127.0.0.1:8087/api/v1/refresh -d '{"mode":"week","week":"2026-W42"}'
curl -s http://127.0.0.1:8087/api/v1/runs
```

Server log lines to expect in the terminal: `request` (one per HTTP request), and for each refresh `refresh.start`, `source.done`, `refresh.done`.

### Labelled stubs (not bugs)

- Only the **Vendors** tab is still a stub ("Coming in Phase 4"). Every other tab is real: Metrics, Errors, Month and Limits (section 8); Attribution, Targets, Rightsizing and the By product / By environment Cost views (section 9); Alerts, Incidents and Budgets (section 10).
- The Cost table columns **AI Cost (Groq) (stub)** and **claude (usage) (stub)** show "—" in every cell (Phase 4).
- The Groq limits in the Limits tab are labelled stubs (Phase 4). There is no built-in scheduler (Cloud Scheduler can call `POST /api/jobs/refresh` and `/api/jobs/spend-check`) and no AI in the product.

## 7. Phase 1 gate

```sh
# working directory: repo root
make gate
```

Runs, in order: `make build` → `./bin/cloud0 migrate up && ./bin/cloud0 migrate status` → `go vet ./...` → `go test ./internal/...` → `go test ./tests/... -p 1` (includes `tests/scaffold` and `tests/smoke`, real BigQuery) → `cd web && pnpm test` → `cd web && pnpm exec playwright test` (starts its own server on `CLOUD0_E2E_PORT` with a temp DB and walks the cost journey). Prerequisites: a filled `.env`, and Playwright's Chromium installed (section 2).

## 8. Phase 2: Metrics, Errors, Month, Limits

Four more tabs, all read-only views over data the **Refresh** buttons (or the scheduled refresh job) store:

| Tab | Shows |
|---|---|
| **Metrics** | The sheet's block for the selected week, in order: VMs (CPU / Memory / Disk %), Cloud SQL (CPU / Memory / Disk %), Networking, Cloud Run, Cloud Storage, Cloud Logging, Errors. A missing value is an explicit gap (`no agent`, `no data`, `source failed`, `not collected`) with a fix hint, never a `0`. Click a cell for its provenance: the exact Monitoring filter, aggregation, window and fetch time. Export CSV. |
| **Errors** | Cloud Run 2xx/3xx/4xx/5xx per service, Error Reporting groups and occurrences per service, and cards for the load balancer (counts when its metric has data, otherwise a gap with the fix hint) and nginx (`not collected` with the fix hint). |
| **Month** | Net cost per service per calendar month (UTC) with a summary line (current month net, target, projected), a month picker, **Refresh month** and CSV export. |
| **Limits** | Month-to-date usage against the free-tier allowances (14 entries) with ok / near / over levels and a warn percentage; allowances and the warn percentage are editable and persist; the Groq entries are labelled stubs. |

**Service account roles.** Phase 2 reads Cloud Monitoring, Cloud Logging and Error Reporting for every project in `CLOUD0_GCP_PROJECTS`, so the read-only service account needs viewer roles on **each** of those projects (`roles/monitoring.viewer`, `roles/logging.viewer`, `roles/errorreporting.viewer`), and the Error Reporting API (`clouderrorreporting.googleapis.com`) must be enabled on them. A project that lacks a role or API does not abort a refresh: that source is recorded as failed in the run log with a fix hint and its cells read `source failed`. No new environment variables are needed.

**Refresh modes** (`POST /api/v1/refresh`): `week` runs billing plus every Phase 2 source for that week; `month` refreshes one calendar month's cost; `all` runs billing for every week, month cost for every month in range, and the Phase 2 sources for the last complete week. Each source is one row in the run log.

**How to test it by hand.** `make build && ./bin/cloud0 migrate up && ./bin/cloud0 serve`, open http://127.0.0.1:8087/, pick `CLOUD0_SMOKE_WEEK` and click **Refresh week**; then:

1. Metrics: group headings in the order above, CPU % for each VM, Memory/Disk values or an explicit gap; click a cell to see the Monitoring filter.
2. Errors: a Cloud Run table with a non-zero 4xx for at least one service; the nginx card reads `not collected` with its hint.
3. Month: month rows with a summary line containing `target` and `projected`; **Refresh month** fills the picked month.
4. Limits: a level per allowance; edit one, Save, reload (it persists); enter `-5` to see the inline error.

**Phase 2 gate.** Same command as Phase 1, `make gate`; the new checks are `tests/smoke/live_phase2_test.go` (refresh `all` then the smoke week against real GCP: CPU for at least one VM, numeric Cloud Run 4xx/5xx, limit statuses, month total equal to the sum of its service rows, one run-log row per source) and `web/e2e/phase2-journey.spec.ts` (Playwright walk of Metrics, Errors, Month and Limits with provenance and CSV). Real GCP calls are made; a skipped test is not a pass.

## 9. Phase 3: Attribution, Targets, Rightsizing, By product / By environment

All computed at read time from the latest snapshot of the selected week.

| Tab / view | Shows |
|---|---|
| **Cost, By service / By product / By environment** | The toggle above the Cost table. By product and By environment group the same net cost by the attribution rules (GCP label > project > resource-name token), with a reconciliation badge (Σ groups + unattributed = Total GCP). Shared infrastructure sits in its own bucket unless you choose an allocation mode. A week without a snapshot, or with no rules yet, shows an empty-state hint instead. Provenance names the rule that matched. |
| **Attribution** | Rules editor, seeder (preview, then apply), unattributed list with reasons, label suggestions with ready-to-run `gcloud` commands, and an optional LLM rule proposer. |
| **Targets** | Monthly target per product with progress and projection. |
| **Rightsizing** | Low-utilisation VMs with the evidence window (real Monitoring data). |

**Rule proposer (optional, off by default).** `POST /api/v1/attribution/propose` answers `503 proposer_not_configured` and makes no outbound call unless `CLOUD0_LLM_API_KEY` is set; model from `CLOUD0_LLM_MODEL`. Prompts contain resource names, labels and project ids only, never amounts. Proposals are never applied automatically: you accept one by saving it in the rules editor.

**Errors triage.** The Errors tab now ranks each Cloud Run service and Error Reporting group as needs attention / watch / noise / healthy with plain-language reasons, 5xx and client-4xx rates, and the change against the previous week; samples link to Logs Explorer.

**Saving rules and targets writes to cloud0's own database only** (never to GCP). To walk the tab without changing anything use the seed *preview* and the explain drawer.

## 10. Phase 4 (part): Alerts, Incidents, Budgets — Alerts setup

| Tab | Shows |
|---|---|
| **Alerts** | Monitoring alert policies, notification channels, uptime checks, templates, coverage and routing; the **Changes** section (cloud0's pull requests on the infra repo and their plan/apply status); the change history. |
| **Incidents** | Open incidents (severity, link to the console), the selected week's alert history with copy-for-weekly-review and CSV export, and snoozes: **Snooze…** on an incident (1 h / 4 h / 1 day / 1 week, optional reason) and **End snooze** on an active one. |
| **Budgets** | Billing budgets for the billing account with suggested amounts from your weekly snapshots; managed budgets are created and edited through the same preview flow. |

**cloud0 never writes alerting config to GCP.** Every change (alert policy, uptime check, budget) is proposed as **one pull request** on your Terraform infra repository. That repository's CI plans the pull request and applies it on merge, exactly like a hand-made change. Reads (live policies, incidents, coverage, history, uptime checks, budgets, channels) use cloud0's own service account.

**Exception: snoozes.** A snooze silences an alert policy's notifications for a while; it is short-lived operational state, not config, so cloud0 creates and ends it **directly in Cloud Monitoring** (Incidents tab → **Snooze…** on an incident, or **Snooze…** on a policy in the Alerts tab; **End snooze** in the Snoozes card). It does not close incidents: they close automatically when the condition clears. cloud0's service account (`cloud0-reader`) needs `roles/monitoring.snoozeEditor` on every project in `CLOUD0_GCP_PROJECTS` (granted in the infra repo); without it the action answers with that role in the message. Every create/end is recorded in the change history (`GET /api/v1/history?kind=snooze`) with the signed-in person and the reason.

**Auto-close.** Every alert policy file cloud0 writes gets `alert_strategy.auto_close = "1800s"` unless the template sets its own (Cloud Run error-logged: 7 days); rewriting an existing `cloud0_policy_*.tf.json` keeps the value already in the file.

**Service account (reads).** Keep any key outside the repo; the repo is public.

| Account | Env var | Used for | Roles |
|---|---|---|---|
| reader (read-only) | `GOOGLE_APPLICATION_CREDENTIALS` (or ADC) | every `GET`, BigQuery, Monitoring, Logging, Error Reporting, budgets and every preview | `roles/bigquery.jobUser` on `<BIGQUERY_PROJECT>`, `roles/bigquery.dataViewer` on the billing export dataset, and on every project in `CLOUD0_GCP_PROJECTS`: `roles/monitoring.viewer`, `roles/logging.viewer`, `roles/errorreporting.viewer`, `roles/compute.viewer`, and `roles/monitoring.snoozeEditor` (the only write: snoozes); `roles/billing.viewer` on the billing account for budgets. |

**Writes: a GitHub App on the infra repo.**

1. Create a GitHub App (Settings → Developer settings → GitHub Apps; no webhook needed) with repository permissions **Contents: read & write**, **Pull requests: read & write**, **Checks: read**, **Commit statuses: read** (Metadata: read is implied). Install it on the infra repository only.
2. Generate a private key (PEM). Note the App id and the installation id (the number at the end of the installation's settings URL).
3. Set `CLOUD0_IAC_REPO=<owner>/<infra-repo>`, `CLOUD0_GITHUB_APP_ID`, `CLOUD0_GITHUB_APP_INSTALLATION_ID` and `CLOUD0_GITHUB_APP_KEY_FILE=<path to the PEM>`; optionally `CLOUD0_IAC_BRANCH` (default `main`), `CLOUD0_IAC_DIR` (default `gcp/{project}`) and `CLOUD0_IAC_AUTOMERGE` (default `true`). Restart. Without them the tabs are read-only and say which variables are missing.
4. On Cloud Run: `bash deploy/provision.sh --github-app-key /path/to/key.pem` stores the key in Secret Manager (`cloud0-github-app-key`, mounted as `CLOUD0_GITHUB_APP_KEY_FILE`), and `gh secret set` `CLOUD0_IAC_REPO`, `CLOUD0_GITHUB_APP_ID`, `CLOUD0_GITHUB_APP_INSTALLATION_ID` (provision.sh copies them from `.env` when set).

The infra repo's CI must plan pull requests and post the plan as a pull-request comment from a bot account, with the resource lines (`  # <address> will be created`, `… will be updated in-place`, `… will be destroyed`, `… must be replaced`) and the summary (`Plan: N to add, N to change, N to destroy.` or `No changes.`), and apply on push to the base branch.

**What a pull request contains.** One commit on branch `cloud0/<description>-<UTC timestamp>`, touching only the files of that change, each a Terraform JSON file in the project's root: `cloud0_policy_<key>.tf.json`, `cloud0_uptime_<key>.tf.json`, `cloud0_budget_<key>.tf.json` (one resource each, named `cloud0_<key>`; the key is the template id + instance, or the display name). A live object that is not in the repo yet gets an `import` block, so Terraform adopts it instead of creating a duplicate. Deleting an object deletes its file (only possible once it is in the repo). Enable/disable edits `enabled`. The body says what changes and why, who asked for it in cloud0, and the preview diff. Budgets live in the root of the first project in `CLOUD0_GCP_PROJECTS` and need `CLOUD0_BILLING_ACCOUNT_ID`.

**Auto-merge.** About every 60 seconds (and right after opening a pull request, and whenever the Alerts tab asks) cloud0 checks its open pull requests (branches `cloud0/…`). When every check on the head commit passed and the latest bot plan comment has no `Error`, and every resource in it is a `cloud0_*` resource of type `google_monitoring_alert_policy`, `google_monitoring_uptime_check_config`, `google_billing_budget` or `google_logging_metric` (so it never touches hand-written resources), cloud0 squash-merges it and deletes the branch. Otherwise the pull request stays open and the Changes section says why (`plan_failed`, `merge_blocked: …`). After a merge it shows whether the apply on the base branch succeeded (`applied` / `apply_failed`). `CLOUD0_IAC_AUTOMERGE=false` leaves every merge to a human. On Cloud Run with CPU throttling the background loop only runs while the service handles requests; opening the Alerts tab refreshes it.

**Read-only in cloud0.** Policies, uptime checks and budgets cloud0 does not manage (no `managed-by=cloud0` label / no `cloud0-` budget name, e.g. the hand-written ones in the infra repo's `alerts.tf`) show "Defined in the infra repo" and cannot be edited, adopted or deleted here. Notification channels (they can hold secrets) have no Terraform path in cloud0: manage them in the Cloud Console. Snoozes have no Terraform path either; cloud0 writes them directly (above).

Enable the APIs once (replace the placeholders):

```sh
gcloud services enable monitoring.googleapis.com --project=<PROJECT_ID>        # every project
gcloud services enable billingbudgets.googleapis.com --project=<QUOTA_PROJECT>   # the Billing Budget API
```

**Preview-then-apply safety model.** Every create / update / delete is first **previewed**: the server returns a diff, the infra-repo files it would write, a `gcloud` equivalent (reference only) and a short-lived token (10 minutes). **Open PR** (apply) re-reads the live resource and refuses with `409 preview_stale` if it changed since the preview; deletes also need an explicit confirmation. Every pull request opened is recorded in the change history with status `proposed` and its URL.

### Spend increase alerts (scheduled job)

`POST /api/jobs/spend-check` compares settled spend with the previous period (day-on-day, week-on-week, month-to-date vs the same days of last month), per project and per service. An increase counts when it is above `threshold_pct` (default 20 %), at least `min_amount`, and rises by at least `min_increase` for its period (e.g. `{"day":100,"week":200,"month":300}`). Each increase alerts once per window (day, ISO week, month), not on every run. The run writes at most one WARNING log line per kind of alert, with `jsonPayload.cloud0_event="cloud0_alert"` and `jsonPayload.kind` (`spend_day`, `spend_week`, `spend_month`, `spend_new`, `free_tier_near`, `free_tier_over`), listing everything new of that kind. Put one log-based alert per kind on that to get notified. Each run is also stored, and the Summary page shows the latest run's breaches. It honours `CLOUD0_SETTLE_HOURS`, so only settled data is compared. The endpoint is not behind Zer0 sign-in: it accepts only a Google OIDC token whose audience is one of `CLOUD0_JOBS_AUDIENCE` (comma-separated) and whose email is listed in `CLOUD0_JOBS_INVOKERS`. Run it daily with Cloud Scheduler:

```sh
gcloud scheduler jobs create http cloud0-spend-check \
  --project=<PROJECT_ID> --location=<REGION> --schedule="0 6 * * *" --time-zone=Etc/UTC \
  --http-method=POST --uri="https://<CLOUD0_HOST>/api/jobs/spend-check" \
  --headers=Content-Type=application/json \
  --message-body='{"threshold_pct":20,"min_amount":100,"min_increase":{"day":100,"week":200,"month":300},"periods":["day","week","month"]}' \
  --oidc-service-account-email=<SCHEDULER_SA>@<PROJECT_ID>.iam.gserviceaccount.com \
  --oidc-token-audience="https://<CLOUD0_HOST>/api/jobs/spend-check"
```

Set `CLOUD0_JOBS_AUDIENCE` to the same value as `--oidc-token-audience`, and `CLOUD0_JOBS_INVOKERS` to that service account's email.

### Scheduled refresh

`POST /api/jobs/refresh` does what the dashboard's **Refresh** buttons do, on a schedule: it refreshes the current week, the previous week (still settling), the current month and, during the first `CLOUD0_SETTLE_HOURS` of a month, the previous month. Steps run one after another through the same runner as the buttons, so they never overlap a manual refresh; a step that finds one running is skipped (and the job answers `409` if every step was, so Scheduler retries). It returns a JSON summary of each run. Same auth as spend-check. Run it a few times a day:

```sh
gcloud scheduler jobs create http cloud0-refresh \
  --project=<PROJECT_ID> --location=<REGION> --schedule="0 */6 * * *" --time-zone=Etc/UTC \
  --http-method=POST --uri="https://<CLOUD0_HOST>/api/jobs/refresh" --attempt-deadline=900s \
  --oidc-service-account-email=<SCHEDULER_SA>@<PROJECT_ID>.iam.gserviceaccount.com \
  --oidc-token-audience="https://<CLOUD0_HOST>/api/jobs/refresh"
```

`CLOUD0_JOBS_AUDIENCE` takes a comma-separated list, so one deployment serves both jobs: `CLOUD0_JOBS_AUDIENCE=https://<CLOUD0_HOST>/api/jobs/spend-check,https://<CLOUD0_HOST>/api/jobs/refresh` (or give both Scheduler jobs the same audience). Any listed audience opens every job; the invoker list is what restricts callers.

### Assign products and labels (Attribution tab)

The Attribution tab starts with **Assign products**: every billed resource of the week, grouped so one decision covers what belongs together (a VM and its boot disk share a name). Select rows, type a product (existing or new) and an environment, and click **Assign**.

- **Labels are the standard.** The product is carried by the plain GCP labels `product` and `env`. They appear in the billing export's `labels` column, so any FinOps or reporting tool can use them without cloud0. cloud0 honours them first, ahead of every rule.
- **cloud0 rules make it count immediately.** Assign saves a user rule (priority tier 50, so it beats seeded guesses) that applies to every week, including history, because GCP labels only reach billing for usage *after* they are written. Resource-less billing lines (a load balancer rule, Secret Manager) can only be assigned this way.
- **Write GCP labels** (optional, needs the labels-writer account): "Assign + write GCP labels…" reads the live labels, shows a per-resource diff plus the `gcloud` and **Terraform** equivalents, and writes only after you click Write. The write merges: other labels are untouched. It refuses with `409 preview_stale` if the live labels changed since the preview, and each write is recorded in the change history (`kind=labels`).
- **Terraform-managed infrastructure:** copy the Terraform from the preview into the repo instead (or as well). A label written directly in GCP on a Terraform-managed resource is removed by the next `terraform apply` unless the Terraform has it too.
- **Export:** `GET /api/v1/attribution/export?format=csv|json` gives the attribution as FOCUS-style columns (`SubAccountId`, `ResourceName`, `ServiceName`, `EffectiveCost`, `Tags`, plus `x_Product`, `x_Environment`) to join with any reporting tool.

Supported label writes: Compute Engine instances and disks, Cloud SQL instances, Cloud Storage buckets. **Cloud Run** services and jobs need `iam.serviceaccounts.actAs` on their runtime service account for *any* update, which is a power to run code as that account; cloud0 deliberately does not hold it, so for Cloud Run the preview shows the exact `gcloud` and Terraform to run yourself.

**Labels-writer account (one-time, all values are placeholders):**

```sh
P=<PROJECT_ID>
gcloud iam roles create cloud0LabelWriter --project=$P --title="cloud0 label writer" --stage=GA --permissions=\
compute.instances.get,compute.instances.setLabels,compute.disks.get,compute.disks.setLabels,compute.zoneOperations.get,\
cloudsql.instances.get,cloudsql.instances.update,storage.buckets.get,storage.buckets.update
gcloud iam service-accounts create cloud0-labels --project=$P
gcloud projects add-iam-policy-binding $P --member=serviceAccount:cloud0-labels@$P.iam.gserviceaccount.com --role=projects/$P/roles/cloud0LabelWriter
```

Grant the role on every project in `CLOUD0_GCP_PROJECTS` whose resources you want to label (use `roles/…/cloud0LabelWriter` as created above). In cloud0's own project `infra/terraform/labels.tf` manages the role, the account and the grant below.

**Keyless (recommended): impersonation.** Let the account cloud0 runs as mint short-lived tokens for the labels writer, and point cloud0 at it. No key is created, stored or mounted:

```sh
gcloud iam service-accounts add-iam-policy-binding cloud0-labels@$P.iam.gserviceaccount.com \
  --member=serviceAccount:cloud0-reader@$P.iam.gserviceaccount.com --role=roles/iam.serviceAccountTokenCreator
CLOUD0_LABELS_IMPERSONATE=cloud0-labels@$P.iam.gserviceaccount.com
```

On Cloud Run the grant is Terraform's (`google_service_account_iam_member.labels_runtime_token_creator`, or `deploy/provision.sh`) and the deploy sets `CLOUD0_LABELS_IMPERSONATE`. Locally, grant `roles/iam.serviceAccountTokenCreator` on `cloud0-labels` to your own user and use `gcloud auth application-default login`; the IAM Credentials API (`iamcredentials.googleapis.com`) must be enabled. Every token is issued to cloud0-reader acting as cloud0-labels and is visible in Cloud Audit Logs.

**Key file (local development only, not recommended).** `CLOUD0_LABELS_CREDENTIALS=/abs/path/key.json` still works when `CLOUD0_LABELS_IMPERSONATE` is unset. A downloaded key never expires on its own: keep it outside the repo and delete it (`gcloud iam service-accounts keys delete …`) when done. Production does not use one.

**Never run Apply against a real project while testing.** The e2e suite and the tour use only reads and previews; the Go live tests create disabled `cloud0-test-*` objects and delete them again.

## 11. Run everything and the gate

```sh
# working directory: repo root
make build                                                         # web + Go binary
GO111MODULE=on GOTOOLCHAIN=local /opt/homebrew/bin/go vet ./...
GO111MODULE=on GOTOOLCHAIN=local /opt/homebrew/bin/go test -count=1 -p 1 ./internal/... ./tests/...
cd web && pnpm exec tsc --noEmit && pnpm test && pnpm exec playwright test
```

`pnpm` must run on Node 22 (section 2; prefix `/Users/sai/.local/bin` on `PATH`). Playwright starts its own server on a temp DB against real GCP and takes several minutes; it includes `web/e2e/full-tour.spec.ts`, which opens every tab by hash, expects no error banner and checks the Cost By product view. The opt-in real-GCP write tests of the Monitoring/Budgets clients need `CLOUD0_TEST_ALERTS_WRITER_KEY` and create only disabled, self-cleaning test objects; the server itself never writes alerting config to GCP.

## Layout

```
cmd/cloud0/            entry point (serve | migrate up | migrate status | version)
internal/config        env + .env loading, validation, redacted view
internal/logging       slog JSON logger, request-log middleware
internal/isoweek       ISO week math (bounds, status, ranges)
internal/store         SQLite or Postgres open (postgres.go rebinds ? placeholders), goose migrations (migrations/, migrations_postgres/)
internal/billing       BigQuery billing source (query builder, fetch, error classification)
internal/costtable     pure cost-table assembly and drill-down grouping
internal/refresh       refresh orchestrator (one run, one row per source, snapshots)
internal/gcpsource     shared source result types, error classification, Monitoring helper
internal/monitoring    Cloud Monitoring sources (VM, Cloud SQL, Cloud Run, GCS, Logging)
internal/errorsrc      error sources (Cloud Run, Error Reporting, load balancer, nginx gaps)
internal/billingusage  billing-usage quantities (egress, LB hours)
internal/monthcost     calendar-month roll-up and summary
internal/limits        free-tier allowances and proximity levels
internal/attribution   rules engine, seeder, breakdowns, targets, rightsizing, optional proposer
internal/alerting      alert policies, templates, engine (preview/apply), incidents, history; budgets/ and monclient/ (GCP clients)
internal/httpapi       router, envelope, handlers for every endpoint in spec/api.md
internal/webui         embedded UI (dist/ synced by make web-build): landing page at /, dashboard at /app; placeholder page
internal/testenv       test helpers: .env loading, BigQuery skip rule, temp DB, free port
tests/scaffold         cross-process boot test
tests/smoke            live smokes (Phase 1 cost refresh; Phase 2 metrics/errors/limits/month; real GCP, real server)
web/                   Next.js (static export) app, Vitest, Playwright
deploy/                Cloud Run: one-time provisioning (incl. the Cloud SQL database), image smoke test against Postgres
.github/workflows/     ci.yml (every PR) and deploy-cloudrun.yml (CI, then deploy to Cloud Run)
```

## Docker (not gated in Phase 1)

```sh
# working directory: repo root
docker build -t cloud0 .
docker run --rm --env-file .env -e CLOUD0_DB_PATH=/data/cloud0.db -v cloud0-data:/data cloud0 migrate up
docker run --rm --env-file .env -e CLOUD0_DB_PATH=/data/cloud0.db -v cloud0-data:/data -p 8087:8087 cloud0 serve
```

The image is multi-stage (node → go → distroless) and binds `0.0.0.0`. Mount the service-account key read-only and point `GOOGLE_APPLICATION_CREDENTIALS` at it; on Cloud Run leave it unset. Docker may be absent locally, so this path is not part of the local gate; CI builds this image on every PR and smoke-tests it against Postgres (below).

## Deploy to Cloud Run (GitHub Actions)

Deployments go only through GitHub Actions; never deploy from a workstation.

| Workflow | When | What |
|---|---|---|
| `ci.yml` | every PR | web typecheck, Vitest, static export; `go vet`; Go tests on SQLite and again on Postgres 17 (real-BigQuery tests skip: no credentials in CI); builds the image and smoke-tests it against Postgres: `migrate up`, the sign-in flow, and a week note surviving a new container |
| `deploy-cloudrun.yml` | push to `main` or the v0.1 feature branch, or by hand (Actions → deploy-cloud-run → Run workflow) | CI, then build and push the image, deploy the `cloud0` service as revision `cloud0-sha-<commit>`, health-check the public `GET /api/v1/session` (it must report Zer0 sign-in) and the public `GET /health` (status `ok`, version = the deployed commit), and confirm `/api/v1/health` answers cloud0's `401` without a session; if any of that fails, traffic goes back to the previous revision. Running it by hand with **drill_rollback** probes a path that 404s, to prove the rollback works. |

**One-time setup.** Run it once as a project owner, with `gcloud auth login` and `gh auth login` done and `.env` filled in. Re-running it creates only what is missing. It never deploys.

```sh
# working directory: repo root
CLOUD0_ZER0_CLIENT_ID=cloud0 CLOUD0_ZER0_CLIENT_SECRET='<from Zer0>' bash deploy/provision.sh   # Alerts/Budgets read-only on Cloud Run
bash deploy/provision.sh --github-app-key /path/to/app-key.pem      # also stores the GitHub App key so Apply opens pull requests
```

It creates the Artifact Registry repo `cloud0`, the Cloud SQL user `cloud0_app` and the database `cloud0` it owns on the shared `ai-agent-db` instance (Postgres 17, private IP), and the Workload Identity provider `cloud0-github`, which accepts only this repo's push and workflow_dispatch runs on `main` and the v0.1 feature branch (`DEPLOY_REFS`) and lets them deploy as the shared `github-actions-deployer` account (no GCP keys are stored in GitHub). It also writes the GitHub repository secrets the deploy reads, because the repo is public: `GCP_PROJECT_ID`, `GCP_PROJECT_NUMBER`, `CLOUD0_GCP_PROJECTS`, `CLOUD0_BIGQUERY_PROJECT`, `CLOUD0_BILLING_EXPORT_TABLE`, `CLOUD0_ZER0_ISSUER`, `CLOUD0_ZER0_TENANT`, `CLOUD0_PUBLIC_URL`, `CLOUD0_ZER0_CLIENT_ID` (from the environment only, never `.env`), and, if set, `CLOUD0_BILLING_ACCOUNT_ID`, `CLOUD0_IAC_REPO`, `CLOUD0_GITHUB_APP_ID`, `CLOUD0_GITHUB_APP_INSTALLATION_ID`, `CLOUD0_JOBS_AUDIENCE` and `CLOUD0_JOBS_INVOKERS`. The real secrets go to Secret Manager instead (next paragraph). The service runs as the existing read-only `cloud0-reader` (section 10).

**Secrets.** The database URL, the Zer0 client secret and the MCP token never pass through GitHub. They live in Secret Manager in the deploy project (`ai-agent-boilerplate0`), readable only by `cloud0-reader`, and Cloud Run reads them itself when an instance or the `cloud0-migrate` job starts (`--set-secrets …:latest`); their values never reach the workflow runner or its logs.

| Secret Manager secret | Env var in the container | Required | Written by |
|---|---|---|---|
| `cloud0-database-url` | `CLOUD0_DATABASE_URL` (service and `cloud0-migrate` job) | yes | provision.sh when it creates the database user (a copy goes to the gitignored `.env.cloudrun`) |
| `cloud0-zer0-client-secret` | `CLOUD0_ZER0_CLIENT_SECRET` | yes | provision.sh from the environment only (never `.env`) |
| `cloud0-mcp-token` | `CLOUD0_MCP_TOKEN` | no (no enabled version = `/mcp` disabled) | provision.sh from the environment or `.env` |
| `cloud0-router0-api-key` | `CLOUD0_LLM_API_KEY` | no (no enabled version = LLM rule proposer disabled) | by hand: `gcloud secrets versions add cloud0-router0-api-key --data-file=-` with a router0 key |
| `cloud0-github-app-key` | file `/secrets/github/key.pem` (`CLOUD0_GITHUB_APP_KEY_FILE`) | no | `provision.sh --github-app-key` |

The deploy refuses to run if either required secret has no enabled version. To rotate, add a version and redeploy (re-run the workflow, or push); the new revision and migrate job read `:latest`, and running instances keep the old value until replaced:

```sh
printf '%s' '<new value>' | gcloud secrets versions add cloud0-zer0-client-secret --data-file=- --project ai-agent-boilerplate0   # signs everyone out
# after `gcloud sql users set-password cloud0_app …`, the same for cloud0-database-url; for cloud0-mcp-token, update Zer0's copy too
```

Disable the old version once the new revision serves (`gcloud secrets versions disable <n> --secret <name>`). The GitHub repository secrets `CLOUD0_DATABASE_URL`, `CLOUD0_ZER0_CLIENT_SECRET` and `CLOUD0_MCP_TOKEN` are no longer read; delete them (`gh secret delete …`).

**Zer0 sign-in on Cloud Run.** `CLOUD0_ZER0_ISSUER`, `CLOUD0_ZER0_TENANT`, `CLOUD0_ZER0_CLIENT_ID` and `CLOUD0_PUBLIC_URL` are required repository secrets, and `cloud0-zer0-client-secret` a required Secret Manager secret: the deploy refuses to run without them, and cloud0 would refuse to start. `CLOUD0_PASSWORD`, `CLOUD0_REQUIRE_IDENTITY` and `CLOUD0_LEGACY_LOGIN` are no longer read; delete them from the repository (`gh secret delete CLOUD0_PASSWORD`, `gh variable delete CLOUD0_REQUIRE_IDENTITY`, `gh variable delete CLOUD0_LEGACY_LOGIN`).

**Opening it.** The service URL is public, and Zer0 sign-in guards every page and API call. Open `https://cloud0.smalltech.in` and **Sign in with Google**. Nothing the deploy holds opens the API, so its health check probes the public `GET /api/v1/session` (it must report `"sign_in":{"zer0":true}`) and fails, rolling back, if an anonymous `/api/v1/health` gets anything but cloud0's own `401`.

**Data.** On Cloud Run cloud0 keeps its data in Cloud SQL (`CLOUD0_DATABASE_URL`), reached on the instance's private IP through Direct VPC egress, so every instance shares one database: nothing is lost on deploys, restarts, scale-to-zero or when Cloud Run briefly runs two instances. Each deploy runs the `cloud0-migrate` Cloud Run job (`cloud0 migrate up`) before the new revision takes traffic. The service scales from 0 to 3 instances on request-based billing (org policy). Local use keeps the SQLite file at `CLOUD0_DB_PATH`.
