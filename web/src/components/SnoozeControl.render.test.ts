import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { endSnoozePath } from '@/lib/api';
import type { PolicyView } from '@/lib/types';
import PolicyTable from './PolicyTable';
import SnoozeControl, { SnoozeFormView, type SnoozeFormViewProps } from './SnoozeControl';

const noop = () => undefined;
const POL = 'projects/proj-a/alertPolicies/123';

function form(over: Partial<SnoozeFormViewProps> = {}): string {
  return renderToStaticMarkup(
    createElement(SnoozeFormView, {
      idBase: 'x',
      policyLabel: 'CPU high',
      seconds: 4 * 3600,
      reason: '',
      busy: false,
      error: null,
      onSeconds: noop,
      onReason: noop,
      onSubmit: noop,
      onCancel: noop,
      ...over,
    }),
  );
}

describe('SnoozeControl', () => {
  it('is a closed "Snooze…" button by default', () => {
    const html = renderToStaticMarkup(createElement(SnoozeControl, { policyName: POL, policyDisplayName: 'CPU high' }));
    expect(html).toContain('Snooze…');
    expect(html).toContain('data-testid="snooze-open"');
    expect(html).not.toContain('snooze-form');
  });
  it('renders nothing without a policy', () => {
    expect(renderToStaticMarkup(createElement(SnoozeControl, { policyName: '', policyDisplayName: '' }))).toBe('');
  });
  it('opens with 1 h selected', () => {
    const html = renderToStaticMarkup(createElement(SnoozeControl, { policyName: POL, policyDisplayName: 'CPU high', initialOpen: true }));
    expect(html).toMatch(/aria-pressed="true"[^>]*data-testid="snooze-preset-3600"/);
    expect(html).not.toContain('Snooze…');
  });
});

describe('SnoozeFormView', () => {
  it('shows the four presets with the selected one pressed', () => {
    const html = form();
    expect(html).toContain('aria-label="Snooze CPU high"');
    for (const s of [3600, 14400, 86400, 604800]) expect(html).toContain(`data-testid="snooze-preset-${s}"`);
    expect(html).toMatch(/aria-pressed="true"[^>]*data-testid="snooze-preset-14400"/);
    expect(html).toMatch(/aria-pressed="false"[^>]*data-testid="snooze-preset-3600"/);
    expect(html).toContain('maxLength="500"');
    expect(html).toContain('It does not close incidents: they close automatically when the condition clears.');
  });
  it('busy disables the controls and says Snoozing…', () => {
    const html = form({ busy: true });
    expect(html).toContain('Snoozing…');
    expect(html).toMatch(/data-testid="snooze-submit" disabled=""/);
  });
  it('shows a permission error with its hint', () => {
    const html = form({ error: { message: "cloud0's service account may not change snoozes in proj-a: it needs roles/monitoring.snoozeEditor.", hint: 'Grant roles/monitoring.snoozeEditor to the cloud0 service account on proj-a' } });
    expect(html).toContain('role="alert"');
    expect(html).toContain('roles/monitoring.snoozeEditor');
    expect(html).toContain('Grant roles/monitoring.snoozeEditor');
  });
});

describe('PolicyTable snooze', () => {
  it('offers Snooze… on every policy, managed or not', () => {
    const base: PolicyView = {
      name: POL, project: 'proj-a', display_name: 'CPU high', enabled: true, managed: false, severity: 'WARNING',
      conditions: [], channels: [], warnings: [], updated_at: '', template_id: '', params: null, raw_json: null,
    } as unknown as PolicyView;
    const html = renderToStaticMarkup(createElement(PolicyTable, { policies: [base, { ...base, name: POL + '9', managed: true }], onPreview: noop }));
    expect(html).toContain(`data-testid="policy-snooze-${POL}"`);
    expect(html).toContain(`data-testid="policy-snooze-${POL}9"`);
  });
});

describe('endSnoozePath', () => {
  it('maps a snooze name to the end endpoint', () => {
    expect(endSnoozePath('projects/proj-a/snoozes/abc_1')).toBe('/alerts/snoozes/proj-a/abc_1/end');
  });
});
