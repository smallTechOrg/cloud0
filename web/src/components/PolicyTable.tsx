import { useState } from 'react';
import { READ_ONLY_INFRA, conditionText, filterPolicies, policyConsoleUrl, type PolicyFilter } from '@/lib/alertsFormat';
import { formatTimestamp } from '@/lib/format';
import type { PolicyView, PreviewRequest } from '@/lib/types';
import SnoozeControl from './SnoozeControl';
import { SeverityChip } from './TemplateCard';
import styles from './AlertsPanel.module.css';

export function ManagedBadge({ managed }: { managed: boolean }) {
  return (
    <span
      className={`${styles.chip} ${managed ? styles.managed : styles.unmanaged}`}
      data-testid="managed-badge"
      data-managed={managed}
      title={managed ? 'created from a cloud0 template; changes open a pull request on the infra repo' : 'not managed by cloud0: defined in the infra repo (or by hand), read-only here'}
    >
      {managed ? 'managed' : 'unmanaged'}
    </span>
  );
}

export interface PolicyTableProps {
  policies: PolicyView[];
  onPreview: (req: PreviewRequest) => void;
}

export default function PolicyTable({ policies, onPreview }: PolicyTableProps) {
  const [filter, setFilter] = useState<PolicyFilter>('all');
  const rows = filterPolicies(policies, filter);

  return (
    <section className={styles.section} aria-labelledby="policies-h" data-testid="policies-section">
      <div className={styles.sectionHead}>
        <h3 id="policies-h" className={styles.h3}>
          Policies
        </h3>
        <label className={styles.inlineLabel}>
          Show{' '}
          <select data-testid="policies-filter" value={filter} onChange={(e) => setFilter(e.target.value as PolicyFilter)}>
            <option value="all">all</option>
            <option value="managed">managed</option>
            <option value="unmanaged">unmanaged</option>
          </select>
        </label>
      </div>
      {rows.length === 0 ? (
        <p className={styles.muted} data-testid="policies-empty">
          {policies.length === 0 ? 'No alert policies in the configured projects yet. Install a template below.' : 'No policies match this filter.'}
        </p>
      ) : (
        <div className={styles.scroller}>
          <table className={styles.table} data-testid="policies-table">
            <thead>
              <tr>
                <th scope="col">Policy</th>
                <th scope="col">Origin</th>
                <th scope="col">Enabled</th>
                <th scope="col">Severity</th>
                <th scope="col">Condition</th>
                <th scope="col">Channels</th>
                <th scope="col">Actions</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((p) => (
                <PolicyRow key={p.name} p={p} onPreview={onPreview} />
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function PolicyRow({ p, onPreview }: { p: PolicyView; onPreview: (req: PreviewRequest) => void }) {
  return (
    <tr data-testid={`policy-row-${p.name}`} data-managed={p.managed} data-enabled={p.enabled}>
      <th scope="row" className={styles.rowHead}>
        <div>{p.display_name}</div>
        <div className={styles.muted}>
          {p.project}
          {p.updated_at ? ` · updated ${formatTimestamp(p.updated_at)}` : ''}
        </div>
        {p.warnings.map((w) => (
          <div key={w} className={styles.warnText} data-testid="policy-warning">
            {w}
          </div>
        ))}
      </th>
      <td>
        <ManagedBadge managed={p.managed} />
      </td>
      <td data-testid="policy-enabled">{p.enabled ? 'yes' : 'no'}</td>
      <td>{p.severity === '' ? <span className={styles.muted}>unset</span> : <SeverityChip severity={p.severity} />}</td>
      <td className={styles.condCell}>{conditionText(p)}</td>
      <td>
        {p.channels.length === 0 ? (
          <span className={styles.warnText}>none</span>
        ) : (
          p.channels.map((c) => (
            <span key={c.name} className={styles.channelTag} title={c.verification_status}>
              {c.display_name}
            </span>
          ))
        )}
      </td>
      <td className={styles.actionsCell}>
        <a className={styles.linkA} href={policyConsoleUrl(p)} target="_blank" rel="noreferrer">
          Console
        </a>
        <SnoozeControl policyName={p.name} policyDisplayName={p.display_name} testId={`policy-snooze-${p.name}`} />
        {p.managed ? (
          <>
            <button
              type="button"
              className={styles.link}
              data-testid={`policy-toggle-${p.name}`}
              onClick={() => onPreview({ kind: 'policy', action: p.enabled ? 'disable' : 'enable', target: p.name, project: p.project })}
            >
              {p.enabled ? 'Disable' : 'Enable'}
            </button>
            <button
              type="button"
              className={`${styles.link} ${styles.dangerLink}`}
              data-testid={`policy-delete-${p.name}`}
              onClick={() => onPreview({ kind: 'policy', action: 'delete', target: p.name, project: p.project })}
            >
              Delete…
            </button>
          </>
        ) : (
          <span className={styles.muted} data-testid={`policy-readonly-${p.name}`} title="Not managed by cloud0: change it in the infra repo (or the console).">
            {READ_ONLY_INFRA}
          </span>
        )}
      </td>
    </tr>
  );
}
