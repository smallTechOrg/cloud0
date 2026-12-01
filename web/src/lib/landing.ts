// The public landing page at "/" (the dashboard moved to /app).

import { TABS } from './tabs';
import { APP_PATH } from './login';

const TAB_IDS = new Set<string>(TABS.map((t) => t.id));

/**
 * Old dashboard links were "/#cost", "/#alerts"…; the hash never reaches the
 * server, so the landing page forwards them client-side. Returns the /app URL
 * for a known tab hash, else null (the landing page's own anchors stay put).
 */
export function legacyAppRedirect(hash: string): string | null {
  const id = hash.replace(/^#/, '');
  return id !== '' && TAB_IDS.has(id) ? `${APP_PATH}#${id}` : null;
}

export interface Feature {
  id: string;
  title: string;
  body: string;
}

/** What cloud0 does today (README, spec/). Keep this list factual. */
export const FEATURES: readonly Feature[] = [
  {
    id: 'summary',
    title: 'One page of what needs attention',
    body: 'The Summary lists the major issues across your projects, most severe first: broken Cloud Run services and jobs, open incidents, spend increases, budgets at risk, unattributed cost, alert coverage gaps, stale data, errors and rightsizing.',
  },
  {
    id: 'cost',
    title: 'Cost by product and environment',
    body: 'Weekly snapshots of your detailed billing export, net of credits, grouped by service, product or environment. Products come from GCP labels first, then project and resource-name rules, and every number links back to the query that produced it.',
  },
  {
    id: 'attribution',
    title: 'Attribution, including what is unattributed',
    body: 'See the share of spend that belongs to no product and the resources behind it, assign products in a few clicks, and get the plain GCP labels (with gcloud and Terraform) so any reporting tool can use them.',
  },
  {
    id: 'spend',
    title: 'Spend-increase detection',
    body: 'A scheduled check compares settled spend day on day, week on week and month to date, per project and per service, and flags every increase over your threshold.',
  },
  {
    id: 'budgets',
    title: 'Budgets against the forecast',
    body: "Monthly targets per product and your GCP budgets, compared with this month's forecast, with suggested budget amounts from your own history.",
  },
  {
    id: 'alerts',
    title: 'Alerts as Terraform pull requests',
    body: 'Alert policies, uptime checks and budgets are proposed as pull requests on your infrastructure repository, previewed first and applied by your own CI. Never click-ops.',
  },
  {
    id: 'coverage',
    title: 'Alert coverage gaps',
    body: 'Find the resources with a signal that no alert policy watches, and close the gap from a template.',
  },
  {
    id: 'errors',
    title: 'Error triage',
    body: '4xx and 5xx per Cloud Run service and Error Reporting groups, ranked as needs attention, watch, noise or healthy, with plain-language reasons and the change since last week.',
  },
  {
    id: 'rightsizing',
    title: 'Rightsizing savings',
    body: 'Low-utilisation VMs, idle disks and unused static IPs, with the evidence window from Cloud Monitoring and the estimated monthly saving.',
  },
];

/** The Summary checks shown in the hero illustration (titles only, no numbers). */
export const HERO_CHECKS: readonly { status: 'critical' | 'warning' | 'ok'; title: string; detail: string }[] = [
  { status: 'critical', title: 'Broken Cloud Run services and jobs', detail: 'A job whose container image was deleted cannot run.' },
  { status: 'warning', title: 'Spend increases', detail: 'A service grew week on week beyond your threshold.' },
  { status: 'warning', title: 'Unattributed cost', detail: 'Part of last week has no product; top resources listed.' },
  { status: 'warning', title: 'Alert coverage', detail: 'A Cloud SQL instance has no CPU or disk alert.' },
  { status: 'ok', title: 'Budget vs forecast', detail: 'Every target is on track this month.' },
  { status: 'ok', title: 'Cost data freshness', detail: 'Refreshed on schedule.' },
];
