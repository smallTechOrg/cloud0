# Capability: Free-tier / limits warnings (Phase 2)

## What It Does
Compares the week's (and month-to-date) usage against configurable free-tier allowances and quotas from the sheet's Limits tab and warns when usage approaches or exceeds them.

## Inputs
| Input | Type | Source | Required |
|---|---|---|---|
| Allowances | per-limit numbers | free tiers discovered from the Cloud Billing catalog for every SKU used (read-only), plus `settings` keys `limit.<id>` for the two the catalog cannot show — Cloud Run 180k vCPU-s and 360k GiB-s per month (granted as discounts) — editable in the UI | yes |
| Usage | metric values | `metrics-block.md` rows and billing usage | yes |
| Warn threshold | percent (default 80) | `settings` | yes |

## Outputs
| Output | Type | Destination |
|---|---|---|
| Limit status rows | `GET /api/v1/limits?week=` | Limits tab; amber/red markers on Metrics cells |

## External Calls
| System | Operation | On Failure |
|---|---|---|
| none beyond `metrics-block.md` | | |

## Discovered free tiers and alerts
- Besides the seeded allowances, every billing SKU used in the month whose Cloud Billing catalog price starts with a free tier gets a read-only row (allowance = start of the first paid tier; usage = the whole billing account's month to date from the billing export). Nothing has to be listed by hand for new services.
- The daily `POST /api/jobs/spend-check` run also alerts once per allowance per level per month (near, then over), in one `cloud0_event="cloud0_alert"` line per level (`kind` `free_tier_near` / `free_tier_over`) that lists every allowance newly at that level; infra alerts on each kind (separate policies for near and over).
- The spend check reports spend that starts from nothing (`new: true`) when it reaches `min_amount`, so a service leaving its free tier alerts even without a percentage basis. It alerts once per service per month, not on every daily run.

## Business Rules
- Monthly allowances are compared with month-to-date usage (calendar month, UTC) projected linearly to month end; weekly figures are shown alongside.
- Status: `ok` < warn %, `near` ≥ warn %, `over` ≥ 100 %.
- Rows are grouped by service (highest % first) and sorted by % within each service.
- Allowances editable in the Limits tab; changes recorded with `updated_at`.

## Success Criteria
- [ ] Unit: usage 4.2 GB-month of 5 with warn 80 % → `near`; 5.1 → `over`; projection math for day 10 of a 31-day month.
- [ ] Real data: Limits tab for the smoke week shows a status for every allowance without errors.
- [ ] e2e: edit an allowance → status changes accordingly after save.
