'use client';

import { type FormEvent, useEffect, useState } from 'react';
import { getSession, postLogin, type SessionInfo, toApiError } from '@/lib/api';
import { APP_PATH, afterLogin, signInErrorMessage, zer0SignInUrl } from '@/lib/login';
import styles from './LoginForm.module.css';

type Offer = SessionInfo['sign_in'] | 'loading';

/**
 * The /login card. With Zer0 sign-in on, "Sign in with Google" (through Zer0);
 * the password field (there is no username) appears when the server still
 * accepts CLOUD0_PASSWORD — alone, or as the break-glass path next to Google.
 */
export function LoginForm() {
  const [offer, setOffer] = useState<Offer>('loading');
  const [password, setPassword] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [googleHref, setGoogleHref] = useState(zer0SignInUrl(null, ''));

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    setGoogleHref(zer0SignInUrl(params.get('next'), window.location.hash));
    setError(signInErrorMessage(params.get('error')));
    getSession()
      .then((s) => setOffer(s.sign_in))
      .catch(() => setOffer({ zer0: false, password: true })); // older server: the password form, as before
  }, []);

  async function onSubmit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await postLogin(password);
      window.location.replace(afterLogin(new URLSearchParams(window.location.search).get('next'), window.location.hash));
    } catch (err) {
      const apiErr = toApiError(err);
      if (apiErr.code === 'not_found') {
        // No CLOUD0_PASSWORD on this server: nothing to sign in to.
        window.location.replace(APP_PATH);
        return;
      }
      setError(apiErr.message);
      setBusy(false);
    }
  }

  const zer0 = offer !== 'loading' && offer.zer0;
  const pw = offer !== 'loading' && (offer.password || !offer.zer0);

  return (
    <main className={styles.page}>
      <form className={styles.card} onSubmit={onSubmit} data-testid="login-form">
        <div>
          <h1 className={styles.brand}>cloud0</h1>
          <p className={styles.lead}>Cost and reliability review for Google Cloud</p>
        </div>
        {offer === 'loading' && <p className={styles.lead}>Loading sign-in…</p>}
        {zer0 && (
          <a className={styles.primary} href={googleHref} data-testid="zer0-sign-in">
            Sign in with Google
          </a>
        )}
        {zer0 && pw && <p className={styles.divider}>or, break-glass</p>}
        {pw && (
          <>
            <label className={styles.field}>
              <span>Password</span>
              <input
                type="password"
                name="password"
                autoComplete="current-password"
                autoFocus={!zer0}
                required
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                aria-invalid={error !== null}
              />
            </label>
          </>
        )}
        {error !== null && (
          <p className={styles.error} role="alert">
            {error}
          </p>
        )}
        {pw && (
          <button type="submit" className={zer0 ? styles.secondary : styles.primary} disabled={busy || password === ''}>
            {busy ? 'Signing in…' : 'Sign in'}
          </button>
        )}
        <p className={styles.alt}>
          No access yet? <a href="/#request-access">Request access</a>
        </p>
      </form>
    </main>
  );
}
