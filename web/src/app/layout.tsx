import type { Metadata } from 'next';
import type { ReactNode } from 'react';
import './globals.css';

export const metadata: Metadata = {
  title: 'cloud0 — cost and reliability review for Google Cloud',
  description:
    'cloud0 shows small teams on Google Cloud what needs attention across their projects: cost by product and environment, spend increases, budgets vs forecast, alert coverage, errors and rightsizing.',
};

export default function RootLayout({ children }: { children: ReactNode }) {
  return (
    <html lang="en">
      <body data-cloud0-ui="real">{children}</body>
    </html>
  );
}
