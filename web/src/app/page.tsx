import type { Metadata } from 'next';
import { LandingPage } from '@/components/landing/LandingPage';

// The public landing page. The dashboard lives at /app (src/app/app/page.tsx).
export const metadata: Metadata = {
  title: 'cloud0 — know what needs attention in your Google Cloud',
  description:
    'cloud0 by smallTech: one page of the major issues across your Google Cloud projects, cost by product and environment, spend increases, budgets against forecast, alert coverage, error triage and rightsizing. Runs in your own GCP project, read-only by default. Access by request.',
};

export default function Home() {
  return <LandingPage />;
}
