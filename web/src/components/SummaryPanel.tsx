import { useEffect, useState, type ReactNode } from 'react';
import { getSummary, toApiError } from '@/lib/api';
import { useCurrency } from '@/lib/currency';
import { formatTimestamp } from '@/lib/format';
import { STATUS_LABEL, countsLine, formatValue, isExternal, linkLabel, splitChecks } from '@/lib/summaryFormat';
import type { SummaryCheck, SummaryResponse, SummaryStatus } from '@/lib/summaryTypes';
import { ErrorBanner, bannerFromError, type BannerData } from './ErrorBanner';
import styles from './SummaryPanel.module.css';

function Badge({ status }: { status: SummaryStatus }) {
  return (
    <span className={`${styles.badge} ${styles[`badge_${status}`] ?? ''}`} data-status={status}>
      {STATUS_LABEL[status]}
    </span>
  );
}

function Link({ href, className, children, testId }: { href: string; className?: string; children: ReactNode; testId?: string }) {
  return isExternal(href) ? (
    <a href={href} className={className} target="_blank" rel="noopener noreferrer" data-testid={testId}>
      {children}
    </a>
  ) : (
    <a href={href} className={className} data-testid={testId}>
      {children}
    </a>
  );
}

function CheckCard({ check, currency }: { check: SummaryCheck; currency: string }) {
  const value = formatValue(check, currency);
  return (
    <li className={`${styles.card} ${styles[`tone_${check.status}`] ?? ''}`} data-testid={`summary-check-${check.id}`} data-status={check.status}>
      <div className={styles.cardHead}>
        <Badge status={check.status} />
        <h3 className={styles.checkTitle}>{check.title}</h3>
        {value !== null ? (
          <span className={styles.value} data-testid="summary-value">
            {value}
          </span>
        ) : null}
        <span className={styles.spacer} />
        {check.link ? (
          <Link href={check.link} className={styles.more} testId="summary-link">
            {linkLabel(check.link)}
          </Link>
        ) : null}
      </div>
      <p className={styles.detail}>{check.detail}</p>
      {check.items.length > 0 ? (
        <ul className={styles.items}>
          {check.items.map((it, i) => (
            <li key={`${it.label}-${i}`} className={styles.item}>
              {it.link ? (
                <Link href={it.link} className={styles.itemLabel}>
                  {it.label}
                </Link>
              ) : (
                <span className={styles.itemLabel}>{it.label}</span>
              )}
              <span className={styles.itemDetail}>{it.detail}</span>
            </li>
          ))}
        </ul>
      ) : null}
    </li>
  );
}

export interface SummaryViewProps {
  data: SummaryResponse;
  currency: string;
}

/** Pure view of a loaded summary (render-tested with react-dom/server). */
export function SummaryView({ data, currency }: SummaryViewProps) {
  const { attention, ok } = splitChecks(data.checks);
  return (
    <div className={styles.view}>
      <p className={styles.counts} data-testid="summary-counts">
        {countsLine(data.counts)}
        <span className={styles.muted}> · checked {formatTimestamp(data.generated_at)}</span>
      </p>
      {attention.length === 0 ? (
        <div className={styles.allClear} role="status" data-testid="summary-all-clear">
          <span aria-hidden="true">✓</span> Nothing needs attention.
        </div>
      ) : (
        <ul className={styles.cards} data-testid="summary-attention">
          {attention.map((c) => (
            <CheckCard key={c.id} check={c} currency={currency} />
          ))}
        </ul>
      )}
      {ok.length > 0 ? (
        <section aria-labelledby="summary-ok-h" className={styles.okBox}>
          <h3 className={styles.okTitle} id="summary-ok-h">
            OK ({ok.length})
          </h3>
          <ul className={styles.okList} data-testid="summary-ok">
            {ok.map((c) => (
              <li key={c.id} className={styles.okRow} data-testid={`summary-check-${c.id}`} data-status="ok">
                <span className={styles.tick} aria-hidden="true">
                  ✓
                </span>
                <Link href={c.link} className={styles.okName}>
                  {c.title}
                </Link>
                <span className={styles.okDetail}>{c.detail}</span>
              </li>
            ))}
          </ul>
        </section>
      ) : null}
    </div>
  );
}

interface Props {
  refreshToken: number;
}

/** The home page: major issues across the configured projects, most severe first. */
export default function SummaryPanel({ refreshToken }: Props) {
  const currency = useCurrency();
  const [data, setData] = useState<SummaryResponse | null>(null);
  const [banner, setBanner] = useState<BannerData | null>(null);
  const [loading, setLoading] = useState(true);
  const [version, setVersion] = useState(0);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    getSummary()
      .then((r) => {
        if (cancelled) return;
        setData(r);
        setBanner(null);
      })
      .catch((err: unknown) => {
        if (!cancelled) setBanner(bannerFromError('summary', 'Summary', toApiError(err)));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [refreshToken, version]);

  return (
    <div className={styles.panel} data-testid="summary-panel">
      <div className={styles.titleRow}>
        <h2 className={styles.title}>Summary</h2>
        <span className={styles.muted}>Major issues across the configured projects, most severe first.</span>
        <span className={styles.spacer} />
        <button type="button" className={styles.button} disabled={loading} onClick={() => setVersion((v) => v + 1)} data-testid="summary-refresh">
          {loading ? 'Checking…' : 'Check again'}
        </button>
      </div>
      {banner ? <ErrorBanner banner={banner} onDismiss={() => setBanner(null)} /> : null}
      {data ? (
        <SummaryView data={data} currency={data.currency || currency} />
      ) : loading ? (
        <div className={styles.skeleton} aria-busy="true" aria-label="loading summary" data-testid="loading" />
      ) : null}
    </div>
  );
}
