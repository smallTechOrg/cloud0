import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import type { AccessRequest } from '@/lib/accessRequests';
import { TABS } from '@/lib/tabs';
import AccessRequestsPanel, { AccessRequestsView, type AccessRequestsViewProps } from './AccessRequestsPanel';

const req = (over: Partial<AccessRequest>): AccessRequest => ({
  id: 1,
  created_at: '2026-12-01T09:00:00Z',
  name: 'Ada Lovelace',
  email: 'ada@example.com',
  company: 'Example Co',
  role: 'CTO',
  message: 'We run four projects.\nMostly Cloud Run.',
  user_agent: 'Mozilla/5.0',
  status: 'new',
  handled_at: null,
  ...over,
});

const noop = () => undefined;
function view(over: Partial<AccessRequestsViewProps> = {}): string {
  return renderToStaticMarkup(
    createElement(AccessRequestsView, {
      requests: [req({}), req({ id: 2, name: 'Grace', email: 'grace@example.com', company: null, role: null, message: null, status: 'approved', handled_at: '2026-12-01T10:00:00Z' })],
      counts: { new: 1, approved: 1, declined: 3 },
      filter: 'all',
      busyId: null,
      hasMore: false,
      loadingMore: false,
      onFilter: noop,
      onDecide: noop,
      onMore: noop,
      ...over,
    }),
  );
}

describe('Access requests tab', () => {
  it('is the last tab', () => {
    expect(TABS[TABS.length - 1]?.id).toBe('access-requests');
    expect(TABS[TABS.length - 1]?.label).toBe('Access requests');
  });

  it('says that approving only records the decision', () => {
    const html = renderToStaticMarkup(createElement(AccessRequestsPanel, { refreshToken: 0 }));
    expect(html).toContain('data-testid="access-note"');
    expect(html).toMatch(/only record your decision/);
    expect(html).toMatch(/Onboarding is manual/);
  });
});

describe('AccessRequestsView', () => {
  it('lists each request with its details and status', () => {
    const html = view();
    expect(html).toContain('data-testid="access-request-1"');
    expect(html).toContain('Ada Lovelace');
    expect(html).toContain('href="mailto:ada@example.com"');
    expect(html).toContain('CTO · Example Co');
    expect(html).toContain('We run four projects.\nMostly Cloud Run.');
    expect(html).toMatch(/data-testid="access-request-2" data-status="approved"/);
  });

  it('offers Approve and Decline on a new request, and the other choices once decided', () => {
    const html = view();
    const first = html.slice(html.indexOf('access-request-1'), html.indexOf('access-request-2'));
    expect(first).toContain('data-testid="access-approve"');
    expect(first).toContain('data-testid="access-decline"');
    expect(first).not.toContain('data-testid="access-reset"');
    const second = html.slice(html.indexOf('access-request-2'));
    expect(second).not.toContain('data-testid="access-approve"');
    expect(second).toContain('data-testid="access-decline"');
    expect(second).toContain('data-testid="access-reset"');
  });

  it('disables the buttons of the request being saved', () => {
    const html = view({ busyId: 1 });
    const first = html.slice(html.indexOf('access-request-1'), html.indexOf('access-request-2'));
    expect(first.match(/disabled=""/g)?.length).toBe(2);
  });

  it('shows the status filter with counts, pressed on the current one', () => {
    const html = view({ filter: 'new' });
    expect(html).toMatch(/aria-pressed="true"[^>]*data-testid="access-filter-new"/);
    expect(html).toMatch(/data-testid="access-filter-declined"[^>]*>Declined<span[^>]*> 3<\/span>/);
    expect(html).toMatch(/data-testid="access-filter-all"[^>]*>All<span[^>]*> 5<\/span>/);
  });

  it('has empty states and a load-more button', () => {
    expect(view({ requests: [], filter: 'declined' })).toContain('No declined requests.');
    expect(view({ requests: [], filter: 'all' })).toContain('No access requests yet.');
    expect(view({ hasMore: true })).toContain('data-testid="access-more"');
    expect(view()).not.toContain('data-testid="access-more"');
  });
});
