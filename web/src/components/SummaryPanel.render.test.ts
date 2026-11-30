import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { countsLine, formatValue, linkLabel, splitChecks } from '@/lib/summaryFormat';
import type { SummaryCheck, SummaryResponse } from '@/lib/summaryTypes';
import { HOME_TAB, TABS, tabFromHash } from '@/lib/tabs';
import { SummaryView } from './SummaryPanel';

const check = (over: Partial<SummaryCheck>): SummaryCheck => ({
  id: 'x',
  status: 'ok',
  title: 'X',
  detail: 'fine',
  value: null,
  items: [],
  link: '#cost',
  ...over,
});

const fixture: SummaryResponse = {
  generated_at: '2026-12-01T09:00:00Z',
  currency: 'USD',
  counts: { critical: 1, warning: 1, unknown: 1, ok: 2 },
  checks: [
    check({
      id: 'cloud_run',
      status: 'critical',
      title: 'Broken Cloud Run services and jobs',
      detail: '3 resources cannot run (24 services and 14 jobs checked).',
      value: 3,
      unit: 'count',
      link: 'https://console.cloud.google.com/run?project=example-project',
      items: [
        {
          label: 'job example-job',
          detail: "example-project · us-central1 — Image 'example' not found. (since 2026-11-30)",
          link: 'https://console.cloud.google.com/run/jobs/details/us-central1/example-job/executions?project=example-project',
        },
      ],
    }),
    check({
      id: 'unattributed',
      status: 'warning',
      title: 'Unattributed cost',
      detail: '12.5% of 2026-W48 has no product.',
      value: 12.5,
      unit: 'percent',
      link: '#attribution',
      items: [{ label: 'vm-1', detail: 'example-project · 100.00 USD (10.0% of the week)', link: '#attribution' }],
    }),
    check({ id: 'incidents', status: 'unknown', title: 'Open alert incidents', detail: 'Could not be checked: permission denied.', link: '#incidents', error: 'permission denied' }),
    check({ id: 'rightsizing', title: 'Rightsizing savings', detail: 'No rightsizing candidates.', value: 0, unit: 'currency', link: '#rightsizing' }),
    check({ id: 'data_freshness', title: 'Cost data freshness', detail: 'Refreshed 5 h ago.', value: 5, unit: 'hours' }),
  ],
};

function view(data: SummaryResponse = fixture): string {
  return renderToStaticMarkup(createElement(SummaryView, { data, currency: 'USD' }));
}

describe('SummaryView', () => {
  it('shows critical, warning and unknown checks as cards, most severe first, with values, items and links', () => {
    const html = view();
    expect(html).toContain('1 critical · 1 warning · 1 unknown · 2 OK');
    const order = ['summary-check-cloud_run', 'summary-check-unattributed', 'summary-check-incidents'].map((id) => html.indexOf(id));
    expect(order.every((i) => i > 0)).toBe(true);
    expect([...order].sort((a, b) => a - b)).toEqual(order);
    expect(html).toContain('data-status="critical"');
    expect(html).toContain('>Critical<');
    expect(html).toContain('job example-job');
    expect(html).toContain('Image &#x27;example&#x27; not found.');
    // External links open in a new tab; in-app links navigate by hash.
    expect(html).toContain('target="_blank" rel="noopener noreferrer"');
    expect(html).toContain('Details ↗');
    expect(html).toContain('href="#attribution"');
    expect(html).toContain('Open Attribution tab');
    expect(html).toContain('12.5 %');
    expect(html).toContain('Could not be checked: permission denied.');
  });

  it('collapses OK checks into a short checklist after the cards', () => {
    const html = view();
    expect(html).toContain('OK (2)');
    expect(html.indexOf('data-testid="summary-ok"')).toBeGreaterThan(html.indexOf('summary-check-incidents'));
    expect(html).toContain('Rightsizing savings');
    expect(html).toContain('Refreshed 5 h ago.');
  });

  it('says nothing needs attention when every check is OK', () => {
    const html = view({ ...fixture, counts: { critical: 0, warning: 0, unknown: 0, ok: 2 }, checks: fixture.checks.slice(3) });
    expect(html).toContain('data-testid="summary-all-clear"');
    expect(html).toContain('Nothing needs attention.');
    expect(html).not.toContain('summary-attention');
  });
});

describe('summary format', () => {
  it('splits and orders checks', () => {
    const { attention, ok } = splitChecks([check({ id: 'a', status: 'unknown' }), check({ id: 'b', status: 'critical' }), check({ id: 'c' })]);
    expect(attention.map((c) => c.id)).toEqual(['b', 'a']);
    expect(ok.map((c) => c.id)).toEqual(['c']);
  });
  it('formats values by unit', () => {
    expect(formatValue(check({ value: 3, unit: 'count' }), 'USD')).toBe('3');
    expect(formatValue(check({ value: 12.34, unit: 'percent' }), 'USD')).toBe('12.3 %');
    expect(formatValue(check({ value: 5.4, unit: 'hours' }), 'USD')).toBe('5 h');
    expect(formatValue(check({ value: 75, unit: 'hours' }), 'USD')).toBe('3 days');
    expect(formatValue(check({ value: 200, unit: 'currency' }), 'USD')).toContain('200.00 / month');
    expect(formatValue(check({ value: null }), 'USD')).toBeNull();
  });
  it('builds the counts line and link labels', () => {
    expect(countsLine({ critical: 0, warning: 2, unknown: 0, ok: 8 })).toBe('2 warnings · 8 OK');
    expect(linkLabel('#errors')).toBe('Open Errors tab');
    expect(linkLabel('https://console.cloud.google.com/run')).toBe('Details ↗');
  });
});

describe('tabs', () => {
  it('Summary is the first tab and the landing route', () => {
    expect(TABS[0]?.id).toBe('summary');
    expect(HOME_TAB).toBe('summary');
    expect(tabFromHash('')).toBe('summary');
    expect(tabFromHash('#nope')).toBe('summary');
    expect(tabFromHash('#cost')).toBe('cost');
  });
});
