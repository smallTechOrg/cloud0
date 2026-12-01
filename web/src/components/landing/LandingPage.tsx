import { FEATURES, HERO_CHECKS } from '@/lib/landing';
import { LegacyHashRedirect } from './LegacyHashRedirect';
import { RequestAccessForm } from './RequestAccessForm';
import styles from './Landing.module.css';

function Mark() {
  return (
    <svg className={styles.mark} viewBox="0 0 64 64" aria-hidden="true" focusable="false">
      <rect width="64" height="64" rx="14" className={styles.markBg} />
      <circle cx="32" cy="32" r="15" fill="none" stroke="#fff" strokeWidth="7" />
      <path d="M22 42 42 22" stroke="#fff" strokeWidth="6" strokeLinecap="round" />
    </svg>
  );
}

const STATUS_TEXT = { critical: 'Critical', warning: 'Warning', ok: 'OK' } as const;

/** A static illustration of the Summary page: real check titles, no numbers. */
function SummaryIllustration() {
  return (
    <figure className={styles.shot} aria-labelledby="hero-shot-caption">
      <div className={styles.shotBar} aria-hidden="true">
        <span />
        <span />
        <span />
        <strong>Summary</strong>
      </div>
      <ul className={styles.shotList}>
        {HERO_CHECKS.map((c) => (
          <li key={c.title} className={`${styles.shotItem} ${styles[`tone_${c.status}`] ?? ''}`}>
            <span className={`${styles.pill} ${styles[`pill_${c.status}`] ?? ''}`}>{STATUS_TEXT[c.status]}</span>
            <span className={styles.shotText}>
              <strong>{c.title}</strong>
              <span>{c.detail}</span>
            </span>
          </li>
        ))}
      </ul>
      <figcaption id="hero-shot-caption" className={styles.shotCaption}>
        Illustration of the Summary page.
      </figcaption>
    </figure>
  );
}

const STEPS = [
  {
    title: 'Runs in your own GCP project',
    body: 'cloud0 is one Go binary with its web UI built in. It runs on Cloud Run in your project, next to your billing export, with Cloud SQL Postgres or a SQLite file. Your billing data stays where it is.',
  },
  {
    title: 'Read-only by default',
    body: 'A reader service account with viewer roles does every fetch: BigQuery, Cloud Monitoring, Logging, Error Reporting and budgets. Without the optional write setup, every change to GCP stops at a preview.',
  },
  {
    title: 'Changes go through your repository',
    body: 'When you do change alerts or budgets, cloud0 opens a pull request on your Terraform repository. Your CI plans it and applies it on merge, exactly like a change you wrote by hand.',
  },
];

const PRINCIPLES = [
  { title: 'Never click-ops', body: 'Monitoring config lives in Terraform, reviewed like code.' },
  { title: 'Labels are the standard', body: 'Products are plain GCP labels any tool can read, not a cloud0-only tag.' },
  { title: 'Every number has a source', body: 'Snapshots keep the query, the fetch time and the bytes billed behind each value.' },
  { title: 'Gaps are explicit', body: 'A missing value says why (no agent, no data, source failed) and how to fix it, never a silent zero.' },
];

/** The public landing page at "/". */
export function LandingPage() {
  return (
    <div className={styles.page} data-testid="landing">
      <LegacyHashRedirect />
      <a className={styles.skip} href="#main">
        Skip to content
      </a>
      <header className={styles.header}>
        <div className={styles.container + ' ' + styles.headerInner}>
          <a className={styles.brand} href="/" aria-label="cloud0 home">
            <Mark />
            <span className={styles.brandName}>cloud0</span>
            <span className={styles.brandBy}>by smallTech</span>
          </a>
          <nav aria-label="Main" className={styles.nav}>
            <a href="#features" className={styles.navLink}>
              Features
            </a>
            <a href="#how-it-works" className={styles.navLink}>
              How it works
            </a>
            <a href="/login" className={styles.navSignIn} data-testid="landing-sign-in">
              Sign in
            </a>
          </nav>
        </div>
      </header>

      <main id="main">
        <section className={styles.hero} aria-labelledby="hero-title">
          <div className={styles.container + ' ' + styles.heroGrid}>
            <div className={styles.heroCopy}>
              <p className={styles.eyebrow}>For small teams on Google Cloud</p>
              <h1 id="hero-title" className={styles.heroTitle}>
                Know what needs attention in your Google Cloud, every day.
              </h1>
              <p className={styles.lead}>
                cloud0 brings your billing export, Cloud Monitoring, Logging and Error Reporting together on one page: the major issues across your projects, what
                each product and environment costs, and what to fix first.
              </p>
              <div className={styles.ctas}>
                <a href="#request-access" className={styles.primary} data-testid="landing-request-access">
                  Request access
                </a>
                <a href="/login" className={styles.secondary}>
                  Sign in
                </a>
              </div>
              <ul className={styles.facts} aria-label="At a glance">
                <li>Access by request</li>
                <li>Runs in your own GCP project</li>
                <li>Read-only by default</li>
              </ul>
            </div>
            <SummaryIllustration />
          </div>
        </section>

        <section id="features" className={styles.section} aria-labelledby="features-title">
          <div className={styles.container}>
            <h2 id="features-title" className={styles.sectionTitle}>
              Cost, reliability and ownership in one review
            </h2>
            <p className={styles.sectionLead}>Built for the weekly review a small team actually does, and for a quick look every morning.</p>
            <ul className={styles.features}>
              {FEATURES.map((f) => (
                <li key={f.id} className={styles.feature}>
                  <h3 className={styles.featureTitle}>{f.title}</h3>
                  <p className={styles.featureBody}>{f.body}</p>
                </li>
              ))}
            </ul>
          </div>
        </section>

        <section id="how-it-works" className={styles.section + ' ' + styles.alt} aria-labelledby="how-title">
          <div className={styles.container}>
            <h2 id="how-title" className={styles.sectionTitle}>
              How it works
            </h2>
            <ol className={styles.steps}>
              {STEPS.map((s, i) => (
                <li key={s.title} className={styles.step}>
                  <span className={styles.stepNo} aria-hidden="true">
                    {i + 1}
                  </span>
                  <h3 className={styles.featureTitle}>{s.title}</h3>
                  <p className={styles.featureBody}>{s.body}</p>
                </li>
              ))}
            </ol>
            <ul className={styles.principles} aria-label="Principles">
              {PRINCIPLES.map((p) => (
                <li key={p.title}>
                  <strong>{p.title}.</strong> {p.body}
                </li>
              ))}
            </ul>
          </div>
        </section>

        <section id="request-access" className={styles.section} aria-labelledby="request-title">
          <div className={styles.container + ' ' + styles.requestGrid}>
            <div>
              <h2 id="request-title" className={styles.sectionTitle}>
                Request access
              </h2>
              <p className={styles.sectionLead}>
                cloud0 is available by request while we onboard teams one at a time. Tell us a little about your setup and we will get back to you.
              </p>
              <p className={styles.small}>
                Already have access? <a href="/login">Sign in</a>.
              </p>
            </div>
            <RequestAccessForm />
          </div>
        </section>
      </main>

      <footer className={styles.footer}>
        <div className={styles.container + ' ' + styles.footerInner}>
          <span>
            <strong>cloud0</strong> by smallTech
          </span>
          <nav aria-label="Footer" className={styles.footerNav}>
            <a href="#request-access">Request access</a>
            <a href="/login">Sign in</a>
          </nav>
        </div>
      </footer>
    </div>
  );
}
