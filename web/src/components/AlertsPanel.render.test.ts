import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { alertsStatusFixture, applyFixture, changesFixture, channelsFixture, policiesFixture, previewFixture, routingFixture, templatesFixture } from '@/lib/fixtures3';
import type { AlertPreview, ChangeStatus, ChangesResponse, PolicyView } from '@/lib/types';
import { ChannelsSection, StatusStrip } from './AlertsPanel';
import { ChangesView } from './ChangesSection';
import PolicyTable from './PolicyTable';
import { PreviewApplyView, type DrawerError, type PreviewApplyViewProps } from './PreviewApplyDrawer';
import RoutingEditor from './RoutingEditor';
import TemplateCard from './TemplateCard';

const noop = () => undefined;
const cpu = templatesFixture.templates[0]!;

function drawer(over: Partial<PreviewApplyViewProps> = {}): string {
  return renderToStaticMarkup(
    createElement(PreviewApplyView, {
      phase: 'preview',
      preview: previewFixture,
      result: null,
      error: null,
      applying: false,
      confirm: false,
      onConfirm: noop,
      onApply: noop,
      onRepreview: noop,
      onClose: noop,
      ...over,
    }),
  );
}

const err = (cls: DrawerError['cls'], code: string, hint: string | null = null): DrawerError => ({ cls, code, message: 'boom', hint });

describe('PreviewApplyView', () => {
  it('shows diff, changed paths, desired JSON, infra files, gcloud with copy, and an enabled Open PR', () => {
    const html = drawer();
    expect(html).toContain('data-testid="preview-diff"');
    expect(html).toContain('+ displayName: cloud0: VM CPU high');
    expect(html).toContain('data-testid="preview-changes"');
    expect(html).toContain('<code>displayName</code>');
    expect(html).toContain('data-testid="preview-desired"');
    expect(html).toContain('&quot;managed-by&quot;: &quot;cloud0&quot;');
    expect(html).toContain('gcloud alpha monitoring policies create');
    expect(html).toContain('data-testid="preview-gcloud-copy"');
    expect(html).toMatch(/data-testid="preview-apply"(?![^>]*disabled)/);
    expect(html).toContain('>Open PR</button>');
    expect(html).toContain('pull request on the infra repo');
    expect(html).toContain('Equivalent gcloud command (reference only)');
    expect(html).toContain('data-testid="preview-iac-files"');
    expect(html).toContain('gcp/proj-a/cloud0_policy_vm_cpu_high.tf.json');
    expect(html).toContain('cloud0_vm_cpu_high');
    expect(html).not.toContain('data-testid="preview-confirm"');
  });
  it('says when the infra files are not known yet', () => {
    const html = drawer({ preview: { ...previewFixture, iac_files: [] } });
    expect(html).toContain('data-testid="preview-iac-none"');
  });
  it('renders preview warnings', () => {
    const html = drawer({ preview: { ...previewFixture, warnings: ['No notification channel resolved for severity ERROR in proj-a: the policy would notify nobody.'] } });
    expect(html).toContain('data-testid="preview-warnings"');
    expect(html).toContain('would notify nobody');
  });
  it('requires a confirm checkbox for deletes and disables Apply until ticked', () => {
    const del: AlertPreview = { ...previewFixture, action: 'delete', target: 'projects/proj-a/alertPolicies/333', desired: null, requires_confirm: true };
    const off = drawer({ preview: del });
    expect(off).toContain('data-testid="preview-confirm"');
    expect(off).toMatch(/data-testid="preview-apply" disabled/);
    expect(off).toContain('Open PR to delete');
    const on = drawer({ preview: del, confirm: true });
    expect(on).not.toMatch(/data-testid="preview-apply" disabled/);
  });
  it('shows the loading state', () => {
    const html = drawer({ phase: 'loading', preview: null });
    expect(html).toContain('data-testid="preview-loading"');
    expect(html).not.toContain('data-testid="preview-apply"');
  });
  it('409 preview_stale: explains and offers a re-preview; Apply is disabled', () => {
    const html = drawer({ error: err('stale', 'preview_stale') });
    expect(html).toContain('Live state changed');
    expect(html).toContain('data-testid="preview-repreview"');
    expect(html).toMatch(/data-testid="preview-apply" disabled/);
  });
  it('503 alerts_not_configured: names the GitHub App variables', () => {
    const html = drawer({ error: err('not_configured', 'alerts_not_configured') });
    expect(html).toContain('data-testid="preview-not-configured"');
    for (const v of ['CLOUD0_IAC_REPO', 'CLOUD0_GITHUB_APP_ID', 'CLOUD0_GITHUB_APP_INSTALLATION_ID', 'CLOUD0_GITHUB_APP_KEY_FILE']) expect(html).toContain(v);
    expect(html).not.toContain('CLOUD0_ALERTS_CREDENTIALS');
  });
  it('409 read_only: explains the object is read-only in cloud0', () => {
    const html = drawer({ phase: 'error', preview: null, error: { cls: 'read_only', code: 'read_only', message: 'the alert policy "x" is not managed by cloud0', hint: 'change it in the infra repo' } });
    expect(html).toContain('Read-only in cloud0');
    expect(html).toContain('data-testid="preview-read-only"');
    expect(html).toContain('change it in the infra repo');
  });
  it('403 permission_denied: shows the role hint and keeps the preview open', () => {
    const html = drawer({ error: err('permission', 'permission_denied', 'Grant roles/monitoring.alertPolicyEditor to the cloud0-alerts service account on proj-a') });
    expect(html).toContain('data-testid="preview-permission-hint"');
    expect(html).toContain('roles/monitoring.alertPolicyEditor');
    expect(html).toContain('data-testid="preview-diff"');
  });
  it('preview-phase failure shows the error and a retry, no Apply', () => {
    const html = drawer({ phase: 'error', preview: null, error: err('other', 'upstream_error') });
    expect(html).toContain('upstream_error');
    expect(html).toContain('data-testid="preview-retry"');
    expect(html).not.toContain('data-testid="preview-apply"');
  });
  it('read-only mode disables Apply with the reason', () => {
    const html = drawer({ applyDisabledReason: 'Read-only: set CLOUD0_GITHUB_APP_KEY_FILE.' });
    expect(html).toMatch(/data-testid="preview-apply" disabled/);
    expect(html).toContain('Read-only: set CLOUD0_GITHUB_APP_KEY_FILE.');
  });
  it('success links the pull request and shows the change-history id', () => {
    const html = drawer({ phase: 'applied', result: applyFixture });
    expect(html).toContain('data-testid="preview-success"');
    expect(html).toContain('Pull request opened');
    expect(html).not.toContain('Applied.');
    expect(html).toMatch(/href="https:\/\/github.com\/acme\/infra\/pull\/42" target="_blank" rel="noreferrer" data-testid="preview-pr-link">#42</);
    expect(html).toContain('cloud0/policy-create-vm-cpu-high-20261027-090200');
    expect(html).toContain('gcp/proj-a/cloud0_policy_vm_cpu_high.tf.json');
    expect(html).toContain('#12');
    expect(html).not.toContain('data-testid="preview-apply"');
    expect(html).toContain('Done');
  });
});

describe('TemplateCard', () => {
  const card = (over: Partial<Parameters<typeof TemplateCard>[0]> = {}) =>
    renderToStaticMarkup(createElement(TemplateCard, { template: cpu, installed: [], projects: ['proj-a'], channels: channelsFixture.channels, onPreview: noop, ...over }));

  it('shows title, severity chip, default vs current, coverage and an Install button', () => {
    const html = card();
    expect(html).toContain('VM CPU high');
    expect(html).toContain('data-severity="WARNING"');
    expect(html).toContain('CPU % 80 % · For 5 min');
    expect(html).toContain('not installed');
    expect(html).toContain('1 of 1 resource');
    expect(html).toContain('data-testid="template-install-vm_cpu_high"');
  });
  it('lists skipped resources with their notes', () => {
    const t = { ...cpu, covered_resources: [{ project: 'proj-a', resource_type: 'vm' as const, name: 'vm-a', covered: false, note: 'no Ops Agent → CPU only' }] };
    const html = card({ template: t });
    expect(html).toContain('vm-a: no Ops Agent → CPU only');
    expect(html).toContain('0 of 1 resource');
  });
  it('generates the install form from ParamSpecs with bounds and an enum select', () => {
    const html = card({ initialForm: { mode: 'install' } });
    expect(html).toContain('data-testid="template-form-vm_cpu_high"');
    expect(html).toMatch(/data-testid="param-threshold"[^>]*min="1"[^>]*max="100"/);
    expect(html).toMatch(/data-testid="param-duration_seconds"[^>]*min="60"[^>]*max="86400"/);
    expect(html).toContain('data-testid="param-severity"');
    expect(html).toContain('<option value="CRITICAL">CRITICAL</option>');
    expect(html).toContain('data-testid="param-enabled"');
    expect(html).toContain('data-testid="param-channel-Alert"');
    expect(html).toContain('Preview change');
  });
  it('installed templates show Edit, Disable and Delete…, and no Install', () => {
    const managed: PolicyView = { ...policiesFixture.policies[0]!, name: 'projects/proj-a/alertPolicies/333', display_name: 'cloud0: VM CPU high', managed: true, template_id: 'vm_cpu_high' };
    const html = card({ installed: [managed], template: { ...cpu, params: cpu.defaults, installed: [managed.name] } });
    expect(html).toContain('data-testid="template-edit-projects/proj-a/alertPolicies/333"');
    expect(html).toContain('Disable');
    expect(html).toContain('Delete…');
    expect(html).not.toContain('template-install-vm_cpu_high');
    expect(html).toContain('installed');
  });
});

describe('PolicyTable', () => {
  const managed: PolicyView = { ...policiesFixture.policies[0]!, name: 'projects/proj-a/alertPolicies/333', display_name: 'cloud0: VM CPU high', managed: true, template_id: 'vm_cpu_high', severity: 'WARNING', adopt_shape: '', warnings: [] };
  it('renders managed vs unmanaged badges, severity, channels and warnings', () => {
    const html = renderToStaticMarkup(createElement(PolicyTable, { policies: [...policiesFixture.policies, managed], onPreview: noop }));
    expect(html).toContain('data-managed="false"');
    expect(html).toContain('>unmanaged<');
    expect(html).toContain('>managed<');
    expect(html).toContain('Covers one VM only');
    expect(html).toContain('>unset<');
    expect(html).toContain('Alert');
  });
  it('unmanaged policies are read-only: defined in the infra repo, no edit/toggle/delete', () => {
    const html = renderToStaticMarkup(createElement(PolicyTable, { policies: [...policiesFixture.policies, managed], onPreview: noop }));
    const un = policiesFixture.policies[0]!.name;
    expect(html).toContain(`data-testid="policy-readonly-${un}"`);
    expect(html).toContain('Defined in the infra repo');
    expect(html).not.toContain(`policy-toggle-${un}`);
    expect(html).not.toContain(`policy-delete-${un}`);
    expect(html).not.toContain('policy-edit-raw');
    expect(html).toContain(`data-testid="policy-toggle-${managed.name}"`);
    expect(html).toContain(`data-testid="policy-delete-${managed.name}"`);
  });
  it('shows an empty state', () => {
    const html = renderToStaticMarkup(createElement(PolicyTable, { policies: [], onPreview: noop }));
    expect(html).toContain('data-testid="policies-empty"');
  });
});

describe('ChangesView', () => {
  it('lists open and recent cloud0 pull requests with status, reason, plan and resources', () => {
    const html = renderToStaticMarkup(createElement(ChangesView, { data: changesFixture }));
    expect(html).toContain('data-testid="changes-open"');
    expect(html).toContain('data-testid="change-43"');
    expect(html).toContain('needs a human');
    expect(html).toContain('hand-written in the infra repo');
    expect(html).toContain('href="https://github.com/acme/infra/pull/43#issuecomment-1"');
    expect(html).toContain('Plan: 0 to add, 2 to change, 0 to destroy.');
    expect(html).toContain('google_monitoring_alert_policy.run_5xx');
    expect(html).toContain('data-testid="changes-recent"');
    expect(html).toContain('>applied<');
    expect(html).toContain('merges its own pull requests');
    expect(html).not.toContain('data-testid="changes-error"');
  });
  it('labels every status', () => {
    const labels: Record<ChangeStatus, string> = {
      proposed: 'waiting for CI',
      planning: 'planning',
      plan_failed: 'plan failed',
      merge_blocked: 'needs a human',
      merged: 'merged, applying',
      applied: 'applied',
      apply_failed: 'apply failed',
      closed: 'closed',
    };
    for (const [status, label] of Object.entries(labels) as [ChangeStatus, string][]) {
      const data: ChangesResponse = { ...changesFixture, open: [{ ...changesFixture.open[0]!, status, checks_url: 'https://ci/run/1' }], recent: [] };
      const html = renderToStaticMarkup(createElement(ChangesView, { data }));
      expect(html).toContain(`data-status="${status}"`);
      expect(html).toContain(`>${label}<`);
      expect(html).toContain('href="https://ci/run/1"');
    }
  });
  it('shows the empty, error and unconfigured states', () => {
    const empty = renderToStaticMarkup(createElement(ChangesView, { data: { ...changesFixture, open: [], recent: [], error: 'rate limited', automerge: false } }));
    expect(empty).toContain('data-testid="changes-open-empty"');
    expect(empty).toContain('rate limited');
    expect(empty).toContain('Auto-merge is off');
    const un = renderToStaticMarkup(
      createElement(ChangesView, {
        data: { ...changesFixture, configured: false, open: [], recent: [], missing: ['CLOUD0_IAC_REPO'], hint: 'Set CLOUD0_IAC_REPO and restart.' },
      }),
    );
    expect(un).toContain('data-testid="changes-unconfigured"');
    expect(un).toContain('Set CLOUD0_IAC_REPO and restart.');
  });
});

describe('RoutingEditor, ChannelsSection, StatusStrip', () => {
  it('routing editor renders three severities with verification warnings', () => {
    const html = renderToStaticMarkup(createElement(RoutingEditor, { data: routingFixture, onSaved: noop }));
    for (const s of ['CRITICAL', 'ERROR', 'WARNING']) expect(html).toContain(`data-testid="routing-${s}"`);
    expect(html).toContain('data-testid="routing-unverified"');
    expect(html).toContain('data-testid="routing-warning"');
    expect(html).toContain('Defaults: every severity');
  });
  it('routing editor shows an inline error', () => {
    const html = renderToStaticMarkup(createElement(RoutingEditor, { data: routingFixture, onSaved: noop, initialError: 'invalid_params — routing.ERROR: unknown channel' }));
    expect(html).toContain('data-testid="routing-error"');
    expect(html).toContain('unknown channel');
  });
  it('channels are listed read-only (masked), with no add or delete', () => {
    const html = renderToStaticMarkup(createElement(ChannelsSection, { data: channelsFixture }));
    expect(html).toContain('a***@example.com');
    expect(html).toContain('data-testid="channels-list"');
    expect(html).toContain('data-testid="channels-read-only"');
    expect(html).toContain('Notification channels are read-only in cloud0');
    expect(html).not.toContain('Add channel');
    expect(html).not.toContain('Delete…');
  });
  it('status strip says changes go via PR, names missing vars when read-only, and shows channel warnings', () => {
    const ro = renderToStaticMarkup(
      createElement(StatusStrip, {
        status: { ...alertsStatusFixture, alerts_configured: false, writes: { ...alertsStatusFixture.writes!, configured: false, missing: ['CLOUD0_IAC_REPO', 'CLOUD0_GITHUB_APP_KEY_FILE'] } },
        channels: channelsFixture.channels,
        policies: policiesFixture,
      }),
    );
    expect(ro).toContain('data-writable="false"');
    expect(ro).toContain('>read-only<');
    expect(ro).toContain('set CLOUD0_IAC_REPO, CLOUD0_GITHUB_APP_KEY_FILE');
    expect(ro).not.toContain('CLOUD0_ALERTS_CREDENTIALS');
    expect(ro).toContain('email channel “Alert” unverified');
    const rw = renderToStaticMarkup(createElement(StatusStrip, { status: alertsStatusFixture, channels: [], policies: null }));
    expect(rw).toContain('data-writable="true"');
    expect(rw).toContain('changes via PR');
    expect(rw).toContain('pull request on acme/infra');
  });
});
