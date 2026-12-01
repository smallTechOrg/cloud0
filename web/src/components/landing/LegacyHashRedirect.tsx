'use client';

import { useEffect } from 'react';
import { legacyAppRedirect } from '@/lib/landing';

/** Forwards old dashboard links ("/#cost") to the dashboard's new home ("/app#cost"). */
export function LegacyHashRedirect() {
  useEffect(() => {
    const target = legacyAppRedirect(window.location.hash);
    if (target) window.location.replace(target);
  }, []);
  return null;
}
