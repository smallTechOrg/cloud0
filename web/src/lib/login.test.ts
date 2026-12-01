import { describe, expect, it } from 'vitest';
import { APP_PATH, afterLogin, loginUrl, safeNext, signInErrorMessage, zer0SignInUrl } from './login';

describe('safeNext', () => {
  it('keeps same-site paths with their query and tab', () => {
    expect(safeNext('/app')).toBe('/app');
    expect(safeNext('/app?week=2026-W45')).toBe('/app?week=2026-W45');
    expect(safeNext('/app#alerts')).toBe('/app#alerts');
    expect(safeNext('/alerts?week=2026-W45')).toBe('/alerts?week=2026-W45');
  });

  it('sends "/" (the landing page, old /#tab links) to the dashboard', () => {
    expect(APP_PATH).toBe('/app');
    expect(safeNext('/')).toBe('/app');
    expect(safeNext('/#alerts')).toBe('/app#alerts');
    expect(safeNext('/?week=2026-W45#cost')).toBe('/app?week=2026-W45#cost');
  });

  it('falls back to the dashboard for anything that could leave the site or loop', () => {
    for (const bad of [null, undefined, '', 'alerts', 'https://evil.example', '//evil.example', '/\\evil.example', '/login', '/login?next=%2F']) {
      expect(safeNext(bad), String(bad)).toBe('/app');
    }
  });

  it('is not fooled by tabs or newlines the URL parser strips', () => {
    for (const bad of ['/\t/evil.example', '/\n/evil.example', '/\r/evil.example', '/\t\\evil.example', '/\t/evil.example/path?q=1']) {
      expect(safeNext(bad), JSON.stringify(bad)).toBe('/app');
    }
  });
});

describe('loginUrl', () => {
  it('returns to the current page, query and tab after sign-in', () => {
    expect(loginUrl({ pathname: '/app', search: '', hash: '' })).toBe('/login?next=%2Fapp');
    expect(loginUrl({ pathname: '/app', search: '?week=2026-W45', hash: '#alerts' })).toBe('/login?next=%2Fapp%3Fweek%3D2026-W45%23alerts');
  });

  it('round-trips through safeNext', () => {
    const url = new URL(loginUrl({ pathname: '/app', search: '?week=2026-W45', hash: '#alerts' }), 'http://cloud0.test');
    expect(safeNext(url.searchParams.get('next'))).toBe('/app?week=2026-W45#alerts');
  });
});

describe('afterLogin', () => {
  it('goes to the dashboard by default, keeping the tab the browser carried over from a server redirect', () => {
    expect(afterLogin(null, '')).toBe('/app');
    expect(afterLogin('/app', '#alerts')).toBe('/app#alerts');
  });

  it('prefers the tab already in next, and never leaves the site', () => {
    expect(afterLogin('/app#budgets', '#alerts')).toBe('/app#budgets');
    expect(afterLogin('//evil.example', '#alerts')).toBe('/app#alerts');
  });
});

describe('zer0SignInUrl', () => {
  it('starts the Zer0 sign-in with a safe next that keeps the tab', () => {
    expect(zer0SignInUrl('/app', '#cost')).toBe('/auth/zer0/login?next=%2Fapp%23cost');
    expect(zer0SignInUrl('https://evil.example', '')).toBe('/auth/zer0/login?next=%2Fapp');
  });
});

describe('signInErrorMessage', () => {
  it('explains each failure in plain words', () => {
    expect(signInErrorMessage(null)).toBeNull();
    expect(signInErrorMessage('no_access')).toContain('Request access');
    expect(signInErrorMessage('state')).toContain('Try again');
    expect(signInErrorMessage('exchange')).toContain('failed');
  });
});
