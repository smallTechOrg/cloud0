import { CHANGE_STATUS_LABEL, changeTone } from '@/lib/alertsFormat';
import { formatTimestamp } from '@/lib/format';
import type { ChangeView, ChangesResponse } from '@/lib/types';
import styles from './AlertsPanel.module.css';

export function ChangeStatusChip({ status }: { status: ChangeView['status'] }) {
  return (
    <span className={`${styles.chip} ${styles[`change_${changeTone(status)}`] ?? ''}`} data-testid="change-status" data-status={status}>
      {CHANGE_STATUS_LABEL[status] ?? status}
    </span>
  );
}

export function ChangeItem({ c }: { c: ChangeView }) {
  return (
    <li className={styles.changeItem} data-testid={`change-${c.number}`} data-status={c.status}>
      <div>
        <a className={styles.linkA} href={c.url} target="_blank" rel="noreferrer">
          #{c.number}
        </a>{' '}
        {c.title} <ChangeStatusChip status={c.status} />
      </div>
      {c.reason ? <div className={c.status === 'plan_failed' || c.status === 'apply_failed' || c.status === 'merge_blocked' ? styles.warnText : styles.muted}>{c.reason}</div> : null}
      <div className={styles.muted}>
        {c.plan_summary ? (
          c.plan_url ? (
            <a className={styles.linkA} href={c.plan_url} target="_blank" rel="noreferrer">
              {c.plan_summary}
            </a>
          ) : (
            c.plan_summary
          )
        ) : null}
        {c.checks_url ? (
          <>
            {c.plan_summary ? ' · ' : ''}
            <a className={styles.linkA} href={c.checks_url} target="_blank" rel="noreferrer">
              checks
            </a>
          </>
        ) : null}
        {c.plan_summary || c.checks_url ? ' · ' : ''}
        {c.merged_at ? `merged ${formatTimestamp(c.merged_at)}` : `opened ${formatTimestamp(c.created_at)}`}
      </div>
      {c.resources.length > 0 ? <div className={styles.resources}>{c.resources.join(', ')}</div> : null}
    </li>
  );
}

/** Pure render of GET /alerts/changes: open and recent cloud0 pull requests on the infra repo. */
export function ChangesView({ data, loading = false }: { data: ChangesResponse | null; loading?: boolean }) {
  return (
    <section className={styles.section} aria-labelledby="changes-h" data-testid="changes-section">
      <div className={styles.sectionHead}>
        <h3 id="changes-h" className={styles.h3}>
          Changes
        </h3>
        {data?.configured && data.repo_url ? (
          <a className={styles.linkA} href={data.repo_url} target="_blank" rel="noreferrer">
            {data.repo}
          </a>
        ) : null}
      </div>
      {data === null ? (
        loading ? (
          <div className={styles.skeleton} aria-busy="true" aria-label="loading changes" />
        ) : (
          <p className={styles.muted}>Pull requests could not be loaded.</p>
        )
      ) : !data.configured ? (
        <p className={styles.muted} data-testid="changes-unconfigured">
          cloud0 proposes alerting changes as pull requests on the infra repo. {data.hint}
        </p>
      ) : (
        <>
          <p className={styles.muted}>
            Every change is a pull request: the infra CI plans it and applies it on merge.{' '}
            {data.automerge
              ? 'cloud0 merges its own pull requests when the checks pass and the plan only touches cloud0 alerting resources.'
              : 'Auto-merge is off: merge the pull requests on GitHub.'}
          </p>
          {data.error ? (
            <p className={styles.warnText} data-testid="changes-error">
              ⚠ Could not refresh from GitHub: {data.error}
            </p>
          ) : null}
          <h4 className={styles.groupTitle}>Open</h4>
          {data.open.length === 0 ? (
            <p className={styles.muted} data-testid="changes-open-empty">
              No open cloud0 pull requests.
            </p>
          ) : (
            <ul className={styles.changeList} data-testid="changes-open">
              {data.open.map((c) => (
                <ChangeItem key={c.number} c={c} />
              ))}
            </ul>
          )}
          {data.recent.length > 0 ? (
            <>
              <h4 className={styles.groupTitle}>Recent</h4>
              <ul className={styles.changeList} data-testid="changes-recent">
                {data.recent.map((c) => (
                  <ChangeItem key={c.number} c={c} />
                ))}
              </ul>
            </>
          ) : null}
        </>
      )}
    </section>
  );
}
