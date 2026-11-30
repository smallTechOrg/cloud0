// Pure helpers for the Alerts tab (templates, policies, routing, channels and
// the preview/apply drawer). No React, no fetch.

import type {
  AlertChannel,
  AlertsStatus,
  ChangeStatus,
  AlertSeverity,
  AlertTemplate,
  CoveredResource,
  ParamSpec,
  PolicyView,
  TemplateId,
  TemplateParams,
} from './types';

export const SEVERITIES: readonly AlertSeverity[] = ['CRITICAL', 'ERROR', 'WARNING'];

export type ErrorClass = 'stale' | 'not_configured' | 'read_only' | 'permission' | 'confirm' | 'api_disabled' | 'invalid' | 'other';

/** Maps an API error code to how the drawer presents it. */
export function classifyAlertError(code: string): ErrorClass {
  switch (code) {
    case 'preview_stale':
      return 'stale';
    case 'alerts_not_configured':
      return 'not_configured';
    case 'read_only':
      return 'read_only';
    case 'permission_denied':
      return 'permission';
    case 'confirm_required':
      return 'confirm';
    case 'api_disabled':
      return 'api_disabled';
    case 'invalid_params':
    case 'invalid_request':
      return 'invalid';
    default:
      return 'other';
  }
}

/** Env vars that enable "Open PR" (a GitHub App installed on the infra repo). */
export const IAC_ENV_VARS: readonly string[] = ['CLOUD0_IAC_REPO', 'CLOUD0_GITHUB_APP_ID', 'CLOUD0_GITHUB_APP_INSTALLATION_ID', 'CLOUD0_GITHUB_APP_KEY_FILE'];

export const NOT_CONFIGURED_TEXT =
  'cloud0 never writes alerting config to Google Cloud: changes are opened as pull requests on the Terraform infra repo, whose CI plans them and applies them on merge. Set ' +
  IAC_ENV_VARS.join(', ') +
  ' (a GitHub App installed on the infra repo) and restart cloud0 (README → Alerts setup). Previews still work without it.';

export const READ_ONLY_INFRA = 'Defined in the infra repo';

export const CHANNELS_READ_ONLY_TEXT =
  'Notification channels are read-only in cloud0: they can carry secrets that must not enter the infra repo. Create them in Cloud Console → Monitoring → Notification channels.';

export const SNOOZES_READ_ONLY_TEXT =
  'Snoozes are read-only in cloud0: they are short-lived and have no place in the infra repo. Create or end them in Cloud Console → Monitoring → Alerting → Snoozes.';

/** One line explaining how writes work, for the status strip and drawers. */
export function writesText(status: AlertsStatus | null): string {
  if (status === null) return '';
  const w = status.writes;
  if (status.alerts_configured) {
    const repo = w?.repo ? w.repo : 'the infra repo';
    const merge = w === undefined ? '' : w.automerge ? ' cloud0 merges it itself when the plan only touches its own alerting resources.' : ' Auto-merge is off: a human merges it.';
    return `Changes open a pull request on ${repo}; its CI plans it and applies it on merge.${merge}`;
  }
  const missing = w && w.missing.length > 0 ? w.missing : IAC_ENV_VARS;
  return `Read-only: to propose changes, set ${missing.join(', ')} (a GitHub App installed on the infra repo) and restart cloud0.`;
}

// ---- infra-repo changes (cloud0 pull requests) ----------------------------------

export const CHANGE_STATUS_LABEL: Record<ChangeStatus, string> = {
  proposed: 'waiting for CI',
  planning: 'planning',
  plan_failed: 'plan failed',
  merge_blocked: 'needs a human',
  merged: 'merged, applying',
  applied: 'applied',
  apply_failed: 'apply failed',
  closed: 'closed',
};

export function changeTone(s: ChangeStatus): 'ok' | 'warn' | 'bad' | 'neutral' {
  switch (s) {
    case 'applied':
      return 'ok';
    case 'plan_failed':
    case 'apply_failed':
      return 'bad';
    case 'merge_blocked':
      return 'warn';
    default:
      return 'neutral';
  }
}

export const STALE_TEXT = 'Live state changed since this preview — preview again and review the new diff. Nothing was applied.';

export function severityTone(s: AlertSeverity | ''): 'critical' | 'error' | 'warning' | 'none' {
  switch (s) {
    case 'CRITICAL':
      return 'critical';
    case 'ERROR':
      return 'error';
    case 'WARNING':
      return 'warning';
    default:
      return 'none';
  }
}

export function severityLabel(s: AlertSeverity | ''): string {
  return s === '' ? 'unset' : s.toLowerCase();
}

// ---- diff -----------------------------------------------------------------

export interface DiffLine {
  kind: 'add' | 'remove' | 'ctx';
  text: string;
}

/** Splits the server's unified diff into classified lines ("+ x" / "- x" / context). */
export function parseUnifiedDiff(unified: string): DiffLine[] {
  if (unified.trim() === '') return [];
  return unified.split('\n').map((line) => {
    if (line.startsWith('+')) return { kind: 'add', text: line };
    if (line.startsWith('-')) return { kind: 'remove', text: line };
    return { kind: 'ctx', text: line };
  });
}

export function formatDiffValue(v: unknown): string {
  if (v === null || v === undefined) return '∅';
  if (typeof v === 'string') return JSON.stringify(v);
  return JSON.stringify(v);
}

export function prettyJson(v: unknown): string {
  return JSON.stringify(v, null, 2) ?? 'null';
}

// ---- durations -------------------------------------------------------------

export function formatSeconds(n: number): string {
  if (n % 3600 === 0 && n >= 3600) return `${n / 3600} h`;
  if (n % 60 === 0 && n >= 60) return `${n / 60} min`;
  return `${n} s`;
}

// ---- templates --------------------------------------------------------------

export type TemplateGroup = 'VM' | 'Errors' | 'Database' | 'Uptime';
export const TEMPLATE_GROUPS: readonly TemplateGroup[] = ['VM', 'Errors', 'Database', 'Uptime'];

export function templateGroup(id: TemplateId): TemplateGroup {
  if (id.startsWith('vm_')) return 'VM';
  if (id.startsWith('sql_')) return 'Database';
  if (id.startsWith('uptime_')) return 'Uptime';
  return 'Errors';
}

export function groupTemplates(templates: AlertTemplate[]): { group: TemplateGroup; templates: AlertTemplate[] }[] {
  return TEMPLATE_GROUPS.map((group) => ({ group, templates: templates.filter((t) => templateGroup(t.id) === group) })).filter(
    (g) => g.templates.length > 0,
  );
}

export function coverageSummary(t: AlertTemplate): { covered: number; total: number; skipped: CoveredResource[] } {
  const skipped = t.covered_resources.filter((r) => !r.covered);
  return { covered: t.covered_resources.length - skipped.length, total: t.covered_resources.length, skipped };
}

export function skippedLabel(r: CoveredResource): string {
  return r.note ? `${r.name}: ${r.note}` : `${r.name}: skipped`;
}

/** "80 % for 5 min" style one-liner for the param keys a template has. */
export function paramsSummary(t: AlertTemplate, p: TemplateParams): string {
  const parts: string[] = [];
  for (const spec of t.param_specs) {
    if (spec.key === 'severity') continue;
    const v = (p as Record<string, unknown>)[spec.key];
    if (v === undefined || v === null) continue;
    parts.push(`${spec.label} ${formatParamValue(spec, v)}`);
  }
  if (p.enabled === false) parts.push('disabled');
  return parts.join(' · ');
}

export function formatParamValue(spec: ParamSpec, v: unknown): string {
  if (spec.unit === 'seconds' && typeof v === 'number') return formatSeconds(v);
  if (spec.unit) return `${String(v)} ${spec.unit}`;
  return String(v);
}

export type FormValue = string | boolean | string[];
export type TemplateForm = Record<string, FormValue>;

const SPECIAL_KEYS = new Set(['enabled', 'channel_override']);

/** Initial form state: installed params if present, else the defaults. */
export function initialTemplateForm(t: AlertTemplate): TemplateForm {
  const src: TemplateParams = { ...t.defaults, ...(t.params ?? {}) };
  const form: TemplateForm = {};
  for (const spec of t.param_specs) {
    const v = (src as Record<string, unknown>)[spec.key];
    form[spec.key] = v === undefined || v === null ? '' : String(v);
  }
  if (!('severity' in form)) form.severity = src.severity ?? t.severity;
  form.enabled = src.enabled ?? t.default_enabled;
  form.channel_override = src.channel_override ?? [];
  if (t.id === 'uptime_down') form.instance = src.instance ?? 'warning';
  return form;
}

export type BuildResult<T> = { ok: true; value: T } | { ok: false; error: string };

/** Validates the form against ParamSpecs (min/max, int) and builds TemplateParams. */
export function buildTemplateParams(t: AlertTemplate, form: TemplateForm): BuildResult<TemplateParams> {
  const out: Record<string, unknown> = {};
  for (const spec of t.param_specs) {
    const raw = form[spec.key];
    const text = typeof raw === 'string' ? raw.trim() : '';
    if (spec.type === 'bool') {
      out[spec.key] = raw === true;
      continue;
    }
    if (text === '') return { ok: false, error: `${spec.label} is required.` };
    if (spec.type === 'enum') {
      if (spec.options.length > 0 && !spec.options.includes(text)) return { ok: false, error: `${spec.label} must be one of ${spec.options.join(', ')}.` };
      out[spec.key] = text;
      continue;
    }
    const n = Number(text);
    if (!Number.isFinite(n)) return { ok: false, error: `${spec.label} must be a number.` };
    if (spec.type === 'int' && !Number.isInteger(n)) return { ok: false, error: `${spec.label} must be a whole number.` };
    if (spec.min !== null && n < spec.min) return { ok: false, error: `${spec.label} must be at least ${spec.min}${spec.unit ? ` ${spec.unit}` : ''}.` };
    if (spec.max !== null && n > spec.max) return { ok: false, error: `${spec.label} must be at most ${spec.max}${spec.unit ? ` ${spec.unit}` : ''}.` };
    if (spec.key === 'duration_seconds' && n % 60 !== 0) return { ok: false, error: `${spec.label} must be a multiple of 60 seconds.` };
    out[spec.key] = n;
  }
  if (!t.param_specs.some((s) => s.key === 'severity')) {
    const sev = form.severity;
    if (typeof sev === 'string' && (SEVERITIES as readonly string[]).includes(sev)) out.severity = sev;
  }
  out.enabled = form.enabled !== false;
  const ov = form.channel_override;
  if (Array.isArray(ov) && ov.length > 0) out.channel_override = ov;
  if (t.id === 'uptime_down' && typeof form.instance === 'string' && form.instance !== '') out.instance = form.instance;
  return { ok: true, value: out as TemplateParams };
}

export function isSpecialKey(key: string): boolean {
  return SPECIAL_KEYS.has(key);
}

/** Uptime template: switching the instance prefills the frozen escalation defaults. */
export function uptimeInstanceDefaults(instance: string): { duration_seconds: number; severity: AlertSeverity } {
  return instance === 'critical' ? { duration_seconds: 7200, severity: 'CRITICAL' } : { duration_seconds: 600, severity: 'WARNING' };
}

/** Managed policies installed from a template. */
export function installedPolicies(policies: PolicyView[], id: TemplateId): PolicyView[] {
  return policies.filter((p) => p.managed && p.template_id === id);
}

// ---- policies ---------------------------------------------------------------

export type PolicyFilter = 'all' | 'managed' | 'unmanaged';

export function filterPolicies(policies: PolicyView[], f: PolicyFilter): PolicyView[] {
  if (f === 'all') return policies;
  return policies.filter((p) => (f === 'managed' ? p.managed : !p.managed));
}

export function conditionText(p: PolicyView): string {
  if (p.conditions.length === 0) return 'no conditions';
  return p.conditions.map((c) => c.summary || c.display_name).join('; ');
}

/** The id part of a resource name (`projects/p/alertPolicies/123` → `123`). */
export function resourceId(name: string): string {
  const i = name.lastIndexOf('/');
  return i < 0 ? name : name.slice(i + 1);
}

/** Cloud Console deep link for a policy (projects are ids, not secrets of this repo). */
export function policyConsoleUrl(p: PolicyView): string {
  return `https://console.cloud.google.com/monitoring/alerting/policies/${encodeURIComponent(resourceId(p.name))}?project=${encodeURIComponent(p.project)}`;
}

// ---- channels / routing ---------------------------------------------------------

/**
 * True only for an explicit UNVERIFIED. VERIFICATION_STATUS_UNSPECIFIED means
 * verification does not apply to the channel (normal for email channels).
 */
export function isUnverified(c: Pick<AlertChannel, 'verification_status'>): boolean {
  return c.verification_status === 'UNVERIFIED';
}

export function verificationLabel(c: Pick<AlertChannel, 'type' | 'verification_status'>): string {
  switch (c.verification_status) {
    case 'VERIFIED':
      return 'verified';
    case 'UNVERIFIED':
      return 'unverified';
    default:
      return 'n/a';
  }
}

export function channelIsWarned(c: AlertChannel): boolean {
  return c.warnings.length > 0 || isUnverified(c);
}

/** Short warnings for the status strip, e.g. "email channel “Alert” unverified". */
export function channelWarningLines(channels: AlertChannel[]): string[] {
  return channels.filter(channelIsWarned).map((c) => `${c.type} channel “${c.display_name}” ${isUnverified(c) ? 'unverified' : 'needs attention'}`);
}

export function toggleName(list: string[], name: string): string[] {
  return list.includes(name) ? list.filter((n) => n !== name) : [...list, name];
}

export function validateRouting(routing: Record<AlertSeverity, string[]>): BuildResult<Record<AlertSeverity, string[]>> {
  for (const s of SEVERITIES) {
    if (routing[s].length === 0) return { ok: false, error: `${severityLabel(s)} needs at least one channel.` };
  }
  return { ok: true, value: routing };
}

export function routingEqual(a: Record<AlertSeverity, string[]>, b: Record<AlertSeverity, string[]>): boolean {
  return SEVERITIES.every((s) => [...a[s]].sort().join('|') === [...b[s]].sort().join('|'));
}
