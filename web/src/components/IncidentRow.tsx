import { formatTimestamp } from '@/lib/format';
import { durationSeconds, formatDuration, relativeTime, severityLabel, severityTone } from '@/lib/incidentsFormat';
import type { AlertSeverity, Incident } from '@/lib/types';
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
}

/** One open incident. Snoozes are read-only in cloud0: "Snooze in console" links to GCP. */
export function IncidentRow({ incident, now }: Props) {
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
        <a
          className={styles.link}
          href={`https://console.cloud.google.com/monitoring/alerting/snoozes?project=${encodeURIComponent(incident.project)}`}
          target="_blank"
          rel="noopener noreferrer"
          data-testid="incident-snooze"
          title="Snoozes are read-only in cloud0: create them in Cloud Console."
        >
          Snooze in console
        </a>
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
