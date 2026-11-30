import { formatInteger, formatMoney } from './format';
import type { SummaryCheck, SummaryStatus } from './summaryTypes';

export const STATUS_ORDER: readonly SummaryStatus[] = ['critical', 'warning', 'unknown', 'ok'];

export const STATUS_LABEL: Record<SummaryStatus, string> = {
  critical: 'Critical',
  warning: 'Warning',
  unknown: 'Unknown',
  ok: 'OK',
};

/** Splits checks into the cards to show (anything not OK, most severe first) and the OK checklist. */
export function splitChecks(checks: readonly SummaryCheck[]): { attention: SummaryCheck[]; ok: SummaryCheck[] } {
  const rank = (s: SummaryStatus) => STATUS_ORDER.indexOf(s);
  const attention = checks.filter((c) => c.status !== 'ok').sort((a, b) => rank(a.status) - rank(b.status));
  return { attention, ok: checks.filter((c) => c.status === 'ok') };
}

/** The check's key number, or null when it has none. */
export function formatValue(c: SummaryCheck, currency: string): string | null {
  if (c.value === null || c.value === undefined) return null;
  switch (c.unit) {
    case 'currency':
      return `${formatMoney(c.value, currency)} / month`;
    case 'percent':
      return `${c.value.toFixed(1)} %`;
    case 'hours':
      return c.value >= 48 ? `${Math.floor(c.value / 24)} days` : `${Math.round(c.value)} h`;
    default:
      return formatInteger(c.value);
  }
}

/** Links to another site open in a new tab; in-app "#tab" links navigate in place. */
export function isExternal(link: string): boolean {
  return /^https?:\/\//.test(link);
}

/** One-line headline of the counts ("1 critical · 2 warnings · 6 OK"). */
export function countsLine(counts: Record<SummaryStatus, number>): string {
  const parts: string[] = [];
  if (counts.critical > 0) parts.push(`${counts.critical} critical`);
  if (counts.warning > 0) parts.push(`${counts.warning} ${counts.warning === 1 ? 'warning' : 'warnings'}`);
  if (counts.unknown > 0) parts.push(`${counts.unknown} unknown`);
  parts.push(`${counts.ok} OK`);
  return parts.join(' · ');
}

/** Link text of a check's "details" link. */
export function linkLabel(link: string): string {
  if (isExternal(link)) return 'Details ↗';
  const tab = link.replace(/^#/, '');
  return `Open ${tab.charAt(0).toUpperCase()}${tab.slice(1)} tab`;
}
