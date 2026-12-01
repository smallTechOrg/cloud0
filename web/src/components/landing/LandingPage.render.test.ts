import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { legacyAppRedirect, FEATURES } from '@/lib/landing';
import { validateAccessRequest } from '@/lib/accessRequests';
import { TABS } from '@/lib/tabs';
import { LandingPage } from './LandingPage';

const html = renderToStaticMarkup(createElement(LandingPage));

describe('LandingPage', () => {
  it('has one h1 and a section heading per section', () => {
    expect(html.match(/<h1[\s>]/g)).toHaveLength(1);
    for (const id of ['features-title', 'how-title', 'request-title']) expect(html).toContain(`id="${id}"`);
  });

  it('offers Request access (to the form on the page) and Sign in (to /login)', () => {
    expect(html).toContain('href="#request-access"');
    expect(html).toContain('id="request-access"');
    expect(html).toMatch(/href="\/login"[^>]*>Sign in/);
    expect(html).toContain('data-testid="request-access-form"');
  });

  it('names cloud0 and smallTech and every feature', () => {
    expect(html).toContain('cloud0');
    expect(html).toContain('by smallTech');
    for (const f of FEATURES) expect(html).toContain(f.title.replace(/&/g, '&amp;'));
    expect(html).toContain('Alerts as Terraform pull requests');
    expect(html).toContain('Runs in your own GCP project');
    expect(html).toContain('Read-only by default');
  });

  it('labels every visible form field and hides the honeypot from people and screen readers', () => {
    for (const name of ['name', 'email', 'company', 'role', 'message']) {
      const id = html.match(new RegExp(`id="([^"]+)"[^>]*name="${name}"`))?.[1];
      expect(id, name).toBeTruthy();
      expect(html).toContain(`for="${id}"`);
    }
    expect(html).toMatch(/aria-hidden="true"><label[^>]*>Leave this field empty<\/label><input[^>]*tabindex="-1"[^>]*name="website"/);
  });

  it('loads nothing from other origins', () => {
    expect(html).not.toMatch(/(src|href)="https?:\/\//);
  });
});

describe('legacyAppRedirect', () => {
  it('forwards every old dashboard tab link to /app', () => {
    for (const t of TABS) expect(legacyAppRedirect(`#${t.id}`)).toBe(`/app#${t.id}`);
  });

  it('leaves the landing page anchors and empty hashes alone', () => {
    for (const h of ['', '#', '#request-access', '#features', '#how-it-works', '#main', '#nope']) expect(legacyAppRedirect(h)).toBeNull();
  });
});

describe('validateAccessRequest', () => {
  const ok = { name: 'Ada', email: 'ada@example.com', website: '' };
  it('accepts a name and an email', () => {
    expect(validateAccessRequest(ok)).toBeNull();
    expect(validateAccessRequest({ ...ok, email: 'a.b@mail.example.co.uk' })).toBeNull();
  });
  it('names the field that is wrong', () => {
    expect(validateAccessRequest({ ...ok, name: '  ' })?.field).toBe('name');
    expect(validateAccessRequest({ ...ok, email: '' })?.field).toBe('email');
    expect(validateAccessRequest({ ...ok, email: 'nope' })?.field).toBe('email');
    expect(validateAccessRequest({ ...ok, email: 'a@localhost' })?.field).toBe('email');
    expect(validateAccessRequest({ ...ok, message: 'x'.repeat(2001) })?.field).toBe('message');
  });
});
