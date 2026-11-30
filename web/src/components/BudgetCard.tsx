import { useState } from 'react';
import { formatBudgetAmount, formatThresholdLabel, scopeLabel, sortThresholds, spendProgress } from '@/lib/budgetsFormat';
import { formatMoney, formatPct } from '@/lib/format';
import type { BudgetView } from '@/lib/types';
import styles from './BudgetsPanel.module.css';

export interface BudgetCardProps {
  budget: BudgetView;
  /** service id -> display name (from the suggestions). */
  serviceNames?: Readonly<Record<string, string>>;
  /** channel resource name -> display name. */
  channelNames?: Readonly<Record<string, string>>;
  currency: string;
  /** Month-to-date net for this budget's scope; null/undefined = not available. */
  spent?: number | null;
  /** Month id of `spent`, shown next to the bar. */
  month?: string;
  /** False when the infra repo (GitHub App) is not configured: write actions are disabled with the setup hint. */
  canWrite: boolean;
  onEdit: (b: BudgetView) => void;
  onDelete: (b: BudgetView) => void;
  /** Initial state of the inline delete confirmation (tests render it statically). */
  initialConfirmDelete?: boolean;
}

export const WRITE_HINT =
  'Changes are opened as pull requests on the infra repo: set CLOUD0_IAC_REPO, CLOUD0_GITHUB_APP_ID, CLOUD0_GITHUB_APP_INSTALLATION_ID and CLOUD0_GITHUB_APP_KEY_FILE and restart — see README → Alerts setup.';

export function BudgetCard({
  budget: b,
  serviceNames = {},
  channelNames = {},
  currency,
  spent = null,
  month,
  canWrite,
  onEdit,
  onDelete,
  initialConfirmDelete = false,
}: BudgetCardProps) {
  const [confirming, setConfirming] = useState(initialConfirmDelete);
  const progress = spent !== null && b.amount_kind === 'specified' ? spendProgress(spent, b.amount) : null;
  const title = canWrite ? undefined : WRITE_HINT;
  return (
    <article className={styles.card} data-testid="budget-card" data-managed={b.managed} aria-label={b.display_name}>
      <div className={styles.cardHead}>
        <h4 className={styles.cardName} data-testid="budget-name">
          {b.display_name}
        </h4>
        <span className={`${styles.badge} ${b.managed ? styles.managed : styles.unmanaged}`} data-testid="budget-badge">
          {b.managed ? 'Managed' : 'Unmanaged'}
        </span>
        <span className={styles.amount} data-testid="budget-amount">
          {formatBudgetAmount({ ...b, currency })}
          {b.amount_kind === 'specified' ? <span className={styles.muted}> / month</span> : null}
        </span>
      </div>

      <dl className={styles.facts}>
        <dt>Scope</dt>
        <dd data-testid="budget-scope">{scopeLabel(b, serviceNames)}</dd>
        <dt>Thresholds</dt>
        <dd data-testid="budget-thresholds">
          {sortThresholds(b.thresholds).map((t) => (
            <span key={`${t.percent}-${t.basis}`} className={`${styles.chip} ${t.basis === 'forecasted_spend' ? styles.chipForecast : ''}`}>
              {formatThresholdLabel(t)}
            </span>
          ))}
        </dd>
        <dt>Notifies</dt>
        <dd data-testid="budget-channels">
          {b.channel_names.length > 0
            ? b.channel_names.map((n) => channelNames[n] ?? n.split('/').pop() ?? n).join(', ')
            : 'No monitoring channels'}
          {b.default_iam_recipients ? ' · billing admins (default recipients)' : ''}
        </dd>
      </dl>

      {progress ? (
        <div className={styles.barWrap} title={`Month-to-date net ${formatMoney(spent ?? 0, currency)} of ${formatMoney(b.amount ?? 0, currency)}`}>
          <span className={styles.track}>
            <span
              className={`${styles.fill} ${progress.tone === 'ok' ? '' : styles[`fill_${progress.tone}`] ?? ''}`}
              style={{ width: `${progress.width}%` }}
              data-testid="budget-bar"
              data-tone={progress.tone}
            />
          </span>
          <span className={styles.pct} data-testid="budget-pct">
            {formatPct(progress.pct)}
          </span>
          <span className={styles.muted}>
            {formatMoney(spent ?? 0, currency)} spent{month ? ` in ${month}` : ''}
          </span>
        </div>
      ) : (
        <p className={styles.hint} data-testid="budget-no-progress">
          Month-to-date progress is shown for account-wide and single-project budgets with data in the Month tab.
        </p>
      )}

      {b.warnings.map((w) => (
        <p key={w} className={styles.warning} data-testid="budget-warning">
          {w}
        </p>
      ))}

      {confirming ? (
        <div className={styles.confirm} role="alertdialog" aria-label={`Confirm delete ${b.display_name}`} data-testid="budget-delete-confirm">
          <span>
            Delete <strong>{b.display_name}</strong>? A delete preview opens; nothing is removed until its pull request is merged and applied.
          </span>
          <button
            type="button"
            className={styles.danger}
            data-testid="budget-delete-confirm-yes"
            onClick={() => {
              setConfirming(false);
              onDelete(b);
            }}
          >
            Preview delete
          </button>
          <button type="button" className={styles.btn} onClick={() => setConfirming(false)}>
            Cancel
          </button>
        </div>
      ) : b.managed ? (
        <div className={styles.actions}>
          <button type="button" className={styles.btn} data-testid="budget-edit" disabled={!canWrite} title={title} onClick={() => onEdit(b)}>
            Edit
          </button>
          <button type="button" className={styles.danger} data-testid="budget-delete" disabled={!canWrite} title={title} onClick={() => setConfirming(true)}>
            Delete
          </button>
        </div>
      ) : (
        <div className={styles.actions}>
          <span className={styles.hint} data-testid="budget-readonly">
            Defined in the infra repo: not managed by cloud0 (its name does not start with cloud0-), so it is read-only here.
          </span>
        </div>
      )}
    </article>
  );
}
