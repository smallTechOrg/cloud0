import { useCallback, useEffect, useState } from 'react';
import {
  ACCESS_REQUEST_FILTERS,
  STATUS_LABELS,
  getAccessRequests,
  patchAccessRequest,
  type AccessRequest,
  type AccessRequestFilter,
  type AccessRequestStatus,
} from '@/lib/accessRequests';
import { toApiError } from '@/lib/api';
import { formatTimestamp } from '@/lib/format';
import { ErrorBanner, bannerFromError, type BannerData } from './ErrorBanner';
import styles from './AccessRequestsPanel.module.css';

const PAGE_SIZE = 50;

export interface AccessRequestsViewProps {
  requests: AccessRequest[];
  counts: Record<AccessRequestStatus, number> | null;
  filter: AccessRequestFilter;
  /** Id of the request whose decision is being saved, if any. */
  busyId: number | null;
  hasMore: boolean;
  loadingMore: boolean;
  onFilter: (f: AccessRequestFilter) => void;
  onDecide: (id: number, status: AccessRequestStatus) => void;
  onMore: () => void;
}

function filterCount(f: AccessRequestFilter, counts: Record<AccessRequestStatus, number> | null): number | null {
  if (!counts) return null;
  return f === 'all' ? counts.new + counts.approved + counts.declined : counts[f];
}

function RequestRow({ r, busy, onDecide }: { r: AccessRequest; busy: boolean; onDecide: AccessRequestsViewProps['onDecide'] }) {
  const who = [r.role, r.company].filter(Boolean).join(' · ');
  return (
    <li className={styles.card} data-testid={`access-request-${r.id}`} data-status={r.status}>
      <div className={styles.head}>
        <h3 className={styles.name}>{r.name}</h3>
        <a className={styles.email} href={`mailto:${r.email}`}>
          {r.email}
        </a>
        <span className={`${styles.badge} ${styles[`badge_${r.status}`] ?? ''}`}>{STATUS_LABELS[r.status]}</span>
        <span className={styles.spacer} />
        <span className={styles.muted}>Requested {formatTimestamp(r.created_at)}</span>
      </div>
      {who ? <p className={styles.who}>{who}</p> : null}
      {r.message ? <p className={styles.message}>{r.message}</p> : null}
      <div className={styles.actions}>
        {r.status !== 'approved' ? (
          <button type="button" className={`${styles.button} ${styles.approve}`} disabled={busy} onClick={() => onDecide(r.id, 'approved')} data-testid="access-approve">
            Approve
          </button>
        ) : null}
        {r.status !== 'declined' ? (
          <button type="button" className={styles.button} disabled={busy} onClick={() => onDecide(r.id, 'declined')} data-testid="access-decline">
            Decline
          </button>
        ) : null}
        {r.status !== 'new' ? (
          <button type="button" className={styles.linkButton} disabled={busy} onClick={() => onDecide(r.id, 'new')} data-testid="access-reset">
            Mark as new
          </button>
        ) : null}
        {r.handled_at ? <span className={styles.muted}>Decided {formatTimestamp(r.handled_at)}</span> : null}
      </div>
    </li>
  );
}

/** Pure view of the loaded requests (render-tested with react-dom/server). */
export function AccessRequestsView(p: AccessRequestsViewProps) {
  return (
    <div className={styles.view}>
      <div role="group" aria-label="Filter by status" className={styles.filters} data-testid="access-filter">
        {ACCESS_REQUEST_FILTERS.map((f) => {
          const n = filterCount(f.id, p.counts);
          return (
            <button
              key={f.id}
              type="button"
              className={styles.filter}
              aria-pressed={p.filter === f.id}
              onClick={() => p.onFilter(f.id)}
              data-testid={`access-filter-${f.id}`}
            >
              {f.label}
              {n !== null ? <span className={styles.count}> {n}</span> : null}
            </button>
          );
        })}
      </div>
      {p.requests.length === 0 ? (
        <p className={styles.empty} data-testid="access-empty">
          {p.filter === 'all' ? 'No access requests yet.' : `No ${STATUS_LABELS[p.filter].toLowerCase()} requests.`}
        </p>
      ) : (
        <ul className={styles.list} data-testid="access-list">
          {p.requests.map((r) => (
            <RequestRow key={r.id} r={r} busy={p.busyId === r.id} onDecide={p.onDecide} />
          ))}
        </ul>
      )}
      {p.hasMore ? (
        <button type="button" className={styles.button} disabled={p.loadingMore} onClick={p.onMore} data-testid="access-more">
          {p.loadingMore ? 'Loading…' : 'Show older requests'}
        </button>
      ) : null}
    </div>
  );
}

/** The Access requests tab: what the landing page's "Request access" form collected. */
export default function AccessRequestsPanel({ refreshToken }: { refreshToken: number }) {
  const [filter, setFilter] = useState<AccessRequestFilter>('new');
  const [requests, setRequests] = useState<AccessRequest[] | null>(null);
  const [counts, setCounts] = useState<Record<AccessRequestStatus, number> | null>(null);
  const [nextBefore, setNextBefore] = useState<number | null>(null);
  const [loadingMore, setLoadingMore] = useState(false);
  const [busyId, setBusyId] = useState<number | null>(null);
  const [banner, setBanner] = useState<BannerData | null>(null);

  useEffect(() => {
    let cancelled = false;
    setRequests(null);
    getAccessRequests({ status: filter, limit: PAGE_SIZE })
      .then((r) => {
        if (cancelled) return;
        setRequests(r.access_requests);
        setCounts(r.counts);
        setNextBefore(r.next_before);
        setBanner(null);
      })
      .catch((err: unknown) => {
        if (cancelled) return;
        setRequests([]);
        setBanner(bannerFromError('access-requests', 'Access requests', toApiError(err)));
      });
    return () => {
      cancelled = true;
    };
  }, [filter, refreshToken]);

  const more = useCallback(() => {
    if (nextBefore === null) return;
    setLoadingMore(true);
    getAccessRequests({ status: filter, before: nextBefore, limit: PAGE_SIZE })
      .then((r) => {
        setRequests((prev) => [...(prev ?? []), ...r.access_requests]);
        setCounts(r.counts);
        setNextBefore(r.next_before);
      })
      .catch((err: unknown) => setBanner(bannerFromError('access-requests', 'Access requests', toApiError(err))))
      .finally(() => setLoadingMore(false));
  }, [filter, nextBefore]);

  const decide = useCallback(
    (id: number, status: AccessRequestStatus) => {
      const old = requests?.find((r) => r.id === id);
      setBusyId(id);
      patchAccessRequest(id, status)
        .then((updated) => {
          if (old) setCounts((c) => (c ? { ...c, [old.status]: c[old.status] - 1, [updated.status]: c[updated.status] + 1 } : c));
          // A decided request leaves a filtered list; "All" keeps it in place.
          setRequests((prev) =>
            prev === null ? prev : filter === 'all' || filter === updated.status ? prev.map((r) => (r.id === id ? updated : r)) : prev.filter((r) => r.id !== id),
          );
          setBanner(null);
        })
        .catch((err: unknown) => setBanner(bannerFromError('access-requests', 'Saving the decision', toApiError(err))))
        .finally(() => setBusyId(null));
    },
    [filter, requests],
  );

  return (
    <div className={styles.panel} data-testid="access-requests-panel">
      <div className={styles.titleRow}>
        <h2 className={styles.title}>Access requests</h2>
      </div>
      <p className={styles.note} data-testid="access-note">
        Sent with the Request access form on the public landing page. <strong>Approve</strong> and <strong>Decline</strong> only record your decision here:
        nothing is emailed and no account is created. Onboarding is manual for now, so reply to the requester yourself. To let
        someone in, a Zer0 admin gives their Google account a cloud0 role in Zer0 (viewer to look, editor to change notes
        and rules, admin for refresh and settings); they then use Sign in with Google.
      </p>
      {banner ? <ErrorBanner banner={banner} onDismiss={() => setBanner(null)} /> : null}
      {requests === null ? (
        <div className={styles.skeleton} aria-busy="true" aria-label="loading access requests" data-testid="loading" />
      ) : (
        <AccessRequestsView
          requests={requests}
          counts={counts}
          filter={filter}
          busyId={busyId}
          hasMore={nextBefore !== null}
          loadingMore={loadingMore}
          onFilter={setFilter}
          onDecide={decide}
          onMore={more}
        />
      )}
    </div>
  );
}
