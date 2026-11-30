// GET /api/v1/summary (spec/api.md → Summary).

export type SummaryStatus = 'critical' | 'warning' | 'unknown' | 'ok';

export type SummaryUnit = 'count' | 'currency' | 'percent' | 'hours';

export interface SummaryItem {
  label: string;
  detail: string;
  /** In-app tab ("#errors") or an external URL (console, pull request). */
  link?: string;
}

export interface SummaryCheck {
  id: string;
  status: SummaryStatus;
  title: string;
  detail: string;
  value: number | null;
  unit?: SummaryUnit;
  items: SummaryItem[];
  link: string;
  /** Set when the check's source failed (status "unknown"). */
  error?: string;
}

export interface SummaryResponse {
  generated_at: string;
  currency: string;
  /** Ordered critical, warning, unknown, ok. */
  checks: SummaryCheck[];
  counts: Record<SummaryStatus, number>;
}
