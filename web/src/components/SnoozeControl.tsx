import { useState } from 'react';
import { createSnooze, toApiError } from '@/lib/api';
import { formatTimestamp } from '@/lib/format';
import { SNOOZE_EXPLAIN, SNOOZE_PRESETS, SNOOZE_REASON_MAX, snoozeCreateBody } from '@/lib/incidentsFormat';
import type { Snooze } from '@/lib/types';
import styles from './IncidentsPanel.module.css';

export interface SnoozeError {
  message: string;
  hint: string | null;
}

export interface SnoozeFormViewProps {
  /** Unique per control (used for element ids). */
  idBase: string;
  policyLabel: string;
  seconds: number;
  reason: string;
  busy: boolean;
  error: SnoozeError | null;
  onSeconds: (s: number) => void;
  onReason: (r: string) => void;
  onSubmit: () => void;
  onCancel: () => void;
}

/** The snooze form: preset lengths, an optional reason, Snooze / Cancel. Pure presentation. */
export function SnoozeFormView({ idBase, policyLabel, seconds, reason, busy, error, onSeconds, onReason, onSubmit, onCancel }: SnoozeFormViewProps) {
  const reasonId = `${idBase}-reason`;
  return (
    <form
      className={styles.snoozeForm}
      data-testid="snooze-form"
      aria-label={`Snooze ${policyLabel}`}
      onSubmit={(e) => {
        e.preventDefault();
        onSubmit();
      }}
    >
      <div className={styles.snoozeBox} role="group" aria-label="Snooze for">
        <span className={styles.muted}>Snooze for</span>
        {SNOOZE_PRESETS.map((p) => (
          <button
            key={p.seconds}
            type="button"
            className={`${styles.btn} ${p.seconds === seconds ? styles.btnOn : ''}`}
            aria-pressed={p.seconds === seconds}
            data-testid={`snooze-preset-${p.seconds}`}
            disabled={busy}
            onClick={() => onSeconds(p.seconds)}
          >
            {p.label}
          </button>
        ))}
      </div>
      <div className={styles.snoozeBox}>
        <label htmlFor={reasonId} className={styles.muted}>
          Reason (optional)
        </label>
        <input
          id={reasonId}
          className={styles.input}
          data-testid="snooze-reason"
          value={reason}
          maxLength={SNOOZE_REASON_MAX}
          placeholder="e.g. deploy in progress"
          disabled={busy}
          onChange={(e) => onReason(e.target.value)}
        />
        <button type="submit" className={styles.btn} data-testid="snooze-submit" disabled={busy}>
          {busy ? 'Snoozing…' : 'Snooze'}
        </button>
        <button type="button" className={styles.btn} data-testid="snooze-cancel" disabled={busy} onClick={onCancel}>
          Cancel
        </button>
      </div>
      <p className={styles.muted} data-testid="snooze-explain">
        {SNOOZE_EXPLAIN}
      </p>
      {error ? (
        <div role="alert" data-testid="snooze-error">
          <span className={styles.fieldError}>{error.message}</span>
          {error.hint ? <div className={styles.hint}>{error.hint}</div> : null}
        </div>
      ) : null}
    </form>
  );
}

export interface SnoozeControlProps {
  policyName: string;
  policyDisplayName: string;
  /** Called after a snooze was created (e.g. to reload the snooze list). */
  onSnoozed?: (s: Snooze) => void;
  /** Start with the form open (tests). */
  initialOpen?: boolean;
  /** data-testid of the "Snooze…" button. */
  testId?: string;
}

/** "Snooze…" on an incident or policy: opens the form and creates the snooze directly in Cloud Monitoring. */
export default function SnoozeControl({ policyName, policyDisplayName, onSnoozed, initialOpen = false, testId = 'snooze-open' }: SnoozeControlProps) {
  const [open, setOpen] = useState(initialOpen);
  const [seconds, setSeconds] = useState<number>(SNOOZE_PRESETS[0]!.seconds);
  const [reason, setReason] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<SnoozeError | null>(null);
  const [done, setDone] = useState<Snooze | null>(null);

  if (!policyName) return null;

  async function submit() {
    setBusy(true);
    setError(null);
    try {
      const res = await createSnooze(snoozeCreateBody(policyName, policyDisplayName, seconds, reason));
      setDone(res.snooze);
      setOpen(false);
      setReason('');
      onSnoozed?.(res.snooze);
    } catch (err) {
      const e = toApiError(err);
      setError({ message: e.message, hint: e.hint });
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className={styles.snoozeControl} data-testid="snooze-control">
      {open ? null : (
        <button
          type="button"
          className={styles.btn}
          data-testid={testId}
          title="Silence notifications from this policy for a while"
          onClick={() => {
            setOpen(true);
            setDone(null);
          }}
        >
          Snooze…
        </button>
      )}
      {done && !open ? (
        <span className={styles.copied} role="status" data-testid="snooze-done">
          Snoozed until {formatTimestamp(done.end_time)}
        </span>
      ) : null}
      {open ? (
        <SnoozeFormView
          idBase={`snooze-${policyName.replace(/[^A-Za-z0-9_-]/g, '-')}`}
          policyLabel={policyDisplayName || policyName}
          seconds={seconds}
          reason={reason}
          busy={busy}
          error={error}
          onSeconds={setSeconds}
          onReason={setReason}
          onSubmit={() => void submit()}
          onCancel={() => {
            setOpen(false);
            setError(null);
          }}
        />
      ) : null}
    </div>
  );
}
