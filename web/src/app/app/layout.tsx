import type { Metadata } from 'next';
import type { ReactNode } from 'react';

// The dashboard (behind the password gate). The public landing page is "/".
export const metadata: Metadata = {
  title: 'cloud0 — dashboard',
  robots: { index: false, follow: false },
};

export default function AppLayout({ children }: { children: ReactNode }) {
  return children;
}
