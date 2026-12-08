import { formatTimestamp } from '@/lib/format';
import { durationSeconds, formatDuration, relativeTime, severityLabel, severityTone, snoozeCountdown } from '@/lib/incidentsFormat';
import type { AlertSeverity, Incident, Snooze } from '@/lib/types';
import SnoozeControl from './SnoozeControl';
import styles from './IncidentsPanel.module.css';

export function SeverityBadge({ severity }: { severity: AlertSeverity | '' }) {
  const tone = severityTone(severity);
  return (
    <span className={`${styles.badge} ${styles[`badge_${tone}`] ?? ''}`} data-testid="severity-badge" data-severity={severity}>
      {severityLabel(severity)}
    </span>
  );
}

interface Props {
  incident: Incident;
  now: Date;
  /** The active snooze covering this incident's policy, if any. */
  snooze?: Snooze;
  /** Called after a snooze was created from this row. */
  onSnoozed?: (s: Snooze) => void;
  /** Open the snooze form initially (tests). */
  snoozeOpen?: boolean;
}

/** One open incident, with "Snooze…" for its policy (written directly to Cloud Monitoring). */
export function IncidentRow({ incident, now, snooze, onSnoozed, snoozeOpen = false }: Props) {
  const dur = durationSeconds(incident.opened_at, incident.closed_at, now);
  const resource = incident.resource_name || '—';

  return (
    <li className={`${styles.incident} ${styles[`tone_${severityTone(incident.severity)}`] ?? ''}`} data-testid="incident-row" data-incident-id={incident.id}>
      <div className={styles.incHead}>
        <SeverityBadge severity={incident.severity} />
        <span className={styles.policy} data-testid="incident-policy">
          {incident.policy_display_name}
        </span>
        <span className={styles.muted}>{incident.project}</span>
        <span className={styles.spacer} />
        <a className={styles.link} href={incident.url} target="_blank" rel="noopener noreferrer" data-testid="incident-link">
          Open in GCP
        </a>
{snooze ? (
          <span className={styles.snoozedChip} data-testid="incident-snoozed" title={`${snooze.display_name} · until ${snooze.end_time}`}>
            Snoozed · {snoozeCountdown(snooze, now)}
          </span>
        ) : null}
        <SnoozeControl
          policyName={incident.policy_name}
          policyDisplayName={incident.policy_display_name}
          onSnoozed={onSnoozed}
          initialOpen={snoozeOpen}
          testId="incident-snooze"
        />
      </div>
      <div className={styles.facts}>
        <span data-testid="incident-resource">
          Resource: <strong>{resource}</strong>
          {incident.resource_type ? <span className={styles.muted}> ({incident.resource_type})</span> : null}
        </span>
        <span data-testid="incident-started" title={incident.opened_at}>
          Started {relativeTime(incident.opened_at, now)} · {formatTimestamp(incident.opened_at)}
        </span>
        <span data-testid="incident-duration">Open for {dur === null ? '—' : formatDuration(dur)}</span>
      </div>
      {incident.summary ? <div className={styles.muted}>{incident.summary}</div> : null}
    </li>
  );
}
