// Password access (spec/api.md → Password access): where /login sends you
// back to, and how a page gets to /login when the API says "unauthorized".

const LOGIN_PATH = '/login';
const ORIGIN = 'http://cloud0.invalid';

/** Where the dashboard lives; "/" is the public landing page. */
export const APP_PATH = '/app';

/**
 * The `next` target after sign-in: a path on this site only, else the
 * dashboard ("/app"). "/" (the landing page, or an old "/#tab" link) also
 * means the dashboard. Parsed with the same URL parser the browser uses for
 * navigation, so tricks like "/\t/evil.example" or "/\\evil.example" (which
 * the parser turns into "//evil.example") cannot leave the site.
 */
export function safeNext(next: string | null | undefined): string {
  if (!next || !next.startsWith('/')) return APP_PATH;
  let url: URL;
  try {
    url = new URL(next, ORIGIN);
  } catch {
    return APP_PATH;
  }
  if (url.origin !== ORIGIN || url.pathname === LOGIN_PATH) return APP_PATH;
  const pathname = url.pathname === '/' ? APP_PATH : url.pathname;
  return pathname + url.search + url.hash;
}

/** The sign-in URL that returns to the current page (tab included) afterwards. */
export function loginUrl(location: { pathname: string; search: string; hash: string }): string {
  return `${LOGIN_PATH}?next=${encodeURIComponent(location.pathname + location.search + location.hash)}`;
}

/**
 * Where to go after signing in. A server redirect cannot carry the #tab in
 * `next` (browsers never send it), but the browser keeps it on /login's own
 * URL, so it is used when `next` has none.
 */
export function afterLogin(next: string | null, loginHash: string): string {
  const target = safeNext(next);
  return target.includes('#') ? target : target + loginHash;
}

/** Where "Sign in with Google" starts: the server redirects to Zer0 and back. */
export const ZER0_START_PATH = '/auth/zer0/login';

/** Ends cloud0's own session (POST); Zer0's session is untouched. */
export const LOGOUT_PATH = '/auth/logout';

/** The "Sign in with Google" link, returning to the same place as the password form would. */
export function zer0SignInUrl(next: string | null, loginHash: string): string {
  return `${ZER0_START_PATH}?next=${encodeURIComponent(afterLogin(next, loginHash))}`;
}

/** What /login?error=<reason> (set by /auth/zer0/callback) tells the person. */
export function signInErrorMessage(reason: string | null): string | null {
  switch (reason) {
    case null:
    case '':
      return null;
    case 'no_access':
      return "You don't have access to cloud0 yet. Request access below, or ask a Zer0 admin to give you a cloud0 role.";
    case 'tenant':
      return 'Your Zer0 account belongs to a different organisation than this cloud0.';
    case 'denied':
      return 'Zer0 did not sign you in.';
    case 'state':
    case 'expired':
      return 'That sign-in took too long or was started in another tab. Try again.';
    default:
      return 'Signing in through Zer0 failed. Try again; if it keeps failing, tell a cloud0 admin.';
  }
}
