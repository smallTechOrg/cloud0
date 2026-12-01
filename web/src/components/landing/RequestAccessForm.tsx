'use client';

import { type FormEvent, useId, useState } from 'react';
import { ACCESS_REQUEST_LIMITS, postAccessRequest, validateAccessRequest, type AccessRequestInput } from '@/lib/accessRequests';
import { toApiError } from '@/lib/api';
import styles from './Landing.module.css';

type State = { kind: 'idle' } | { kind: 'sending' } | { kind: 'sent' } | { kind: 'error'; field: string | null; message: string };

const EMPTY: AccessRequestInput = { name: '', email: '', company: '', role: '', message: '', website: '' };

/** The landing page's "Request access" form (POST /api/v1/access-requests). */
export function RequestAccessForm() {
  const [input, setInput] = useState<AccessRequestInput>(EMPTY);
  const [state, setState] = useState<State>({ kind: 'idle' });
  const id = useId();
  const set = (k: keyof AccessRequestInput) => (e: { target: { value: string } }) => setInput((v) => ({ ...v, [k]: e.target.value }));

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const invalid = validateAccessRequest(input);
    if (invalid) {
      setState({ kind: 'error', field: invalid.field, message: invalid.message });
      document.getElementById(`${id}-${invalid.field}`)?.focus();
      return;
    }
    setState({ kind: 'sending' });
    try {
      await postAccessRequest(input);
      setState({ kind: 'sent' });
    } catch (err) {
      const apiErr = toApiError(err);
      const message =
        apiErr.code === 'rate_limited'
          ? 'Too many requests right now. Please try again later.'
          : apiErr.code === 'unreachable'
            ? 'We could not reach cloud0. Check your connection and try again.'
            : apiErr.message;
      setState({ kind: 'error', field: null, message });
    }
  }

  if (state.kind === 'sent') {
    return (
      <div className={styles.formDone} role="status" data-testid="request-access-sent">
        <h3 className={styles.formDoneTitle}>Thanks, your request is in.</h3>
        <p>We review every request personally and reply by email. There is nothing else you need to do.</p>
      </div>
    );
  }

  const fieldError = (f: string) => (state.kind === 'error' && state.field === f ? state.message : null);
  const describedBy = (f: string) => (fieldError(f) ? `${id}-error` : undefined);
  const sending = state.kind === 'sending';

  return (
    <form className={styles.form} onSubmit={onSubmit} noValidate data-testid="request-access-form" aria-label="Request access">
      <div className={styles.formRow}>
        <label className={styles.field} htmlFor={`${id}-name`}>
          <span>
            Name <span className={styles.required}>(required)</span>
          </span>
          <input
            id={`${id}-name`}
            name="name"
            autoComplete="name"
            required
            maxLength={ACCESS_REQUEST_LIMITS.name}
            value={input.name}
            onChange={set('name')}
            aria-invalid={fieldError('name') !== null}
            aria-describedby={describedBy('name')}
          />
        </label>
        <label className={styles.field} htmlFor={`${id}-email`}>
          <span>
            Work email <span className={styles.required}>(required)</span>
          </span>
          <input
            id={`${id}-email`}
            name="email"
            type="email"
            autoComplete="email"
            inputMode="email"
            required
            maxLength={ACCESS_REQUEST_LIMITS.email}
            value={input.email}
            onChange={set('email')}
            aria-invalid={fieldError('email') !== null}
            aria-describedby={describedBy('email')}
          />
        </label>
      </div>
      <div className={styles.formRow}>
        <label className={styles.field} htmlFor={`${id}-company`}>
          <span>Company</span>
          <input
            id={`${id}-company`}
            name="company"
            autoComplete="organization"
            maxLength={ACCESS_REQUEST_LIMITS.company}
            value={input.company}
            onChange={set('company')}
          />
        </label>
        <label className={styles.field} htmlFor={`${id}-role`}>
          <span>Role</span>
          <input
            id={`${id}-role`}
            name="role"
            autoComplete="organization-title"
            maxLength={ACCESS_REQUEST_LIMITS.role}
            value={input.role}
            onChange={set('role')}
          />
        </label>
      </div>
      <label className={styles.field} htmlFor={`${id}-message`}>
        <span>What do you run on Google Cloud?</span>
        <textarea
          id={`${id}-message`}
          name="message"
          rows={4}
          maxLength={ACCESS_REQUEST_LIMITS.message}
          value={input.message}
          onChange={set('message')}
          placeholder="For example: a few projects, Cloud Run and Cloud SQL, billing export already in BigQuery."
        />
      </label>
      {/* Honeypot: people never see or fill it; bots that do are quietly ignored. */}
      <div className={styles.honeypot} aria-hidden="true">
        <label htmlFor={`${id}-website`}>Leave this field empty</label>
        <input id={`${id}-website`} name="website" tabIndex={-1} autoComplete="off" value={input.website} onChange={set('website')} />
      </div>
      {state.kind === 'error' ? (
        <p id={`${id}-error`} className={styles.formError} role="alert" data-testid="request-access-error">
          {state.message}
        </p>
      ) : null}
      <div className={styles.formActions}>
        <button type="submit" className={styles.primary} disabled={sending}>
          {sending ? 'Sending…' : 'Request access'}
        </button>
        <p className={styles.formFine}>We use these details only to reply to your request.</p>
      </div>
    </form>
  );
}
