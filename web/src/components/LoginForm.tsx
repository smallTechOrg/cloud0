'use client';

import { useEffect, useState } from 'react';
import { signInErrorMessage, zer0SignInUrl } from '@/lib/login';
import styles from './LoginForm.module.css';

/**
 * The /login card: "Sign in with Google" through Zer0, the only way into
 * cloud0. Zer0 sends the browser back to where it was going.
 */
export function LoginForm() {
  const [error, setError] = useState<string | null>(null);
  const [googleHref, setGoogleHref] = useState(zer0SignInUrl(null, ''));

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    setGoogleHref(zer0SignInUrl(params.get('next'), window.location.hash));
    setError(signInErrorMessage(params.get('error')));
  }, []);

  return (
    <main className={styles.page}>
      <div className={styles.card} data-testid="login-form">
        <div>
          <h1 className={styles.brand}>cloud0</h1>
          <p className={styles.lead}>Cost and reliability review for Google Cloud</p>
        </div>
        <a className={styles.primary} href={googleHref} data-testid="zer0-sign-in">
          Sign in with Google
        </a>
        {error !== null && (
          <p className={styles.error} role="alert">
            {error}
          </p>
        )}
        <p className={styles.alt}>
          No access yet? <a href="/#request-access">Request access</a>
        </p>
      </div>
    </main>
  );
}
