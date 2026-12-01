// Access requests (spec/api.md → Access requests): the landing page's public
// "Request access" form and the dashboard's Access requests tab.

import { request } from './api';

export type AccessRequestStatus = 'new' | 'approved' | 'declined';
export type AccessRequestFilter = AccessRequestStatus | 'all';

export interface AccessRequest {
  id: number;
  created_at: string;
  name: string;
  email: string;
  company: string | null;
  role: string | null;
  message: string | null;
  user_agent: string | null;
  status: AccessRequestStatus;
  handled_at: string | null;
}

export interface AccessRequestsResponse {
  access_requests: AccessRequest[];
  /** Pass as `before` to get the next (older) page; null on the last page. */
  next_before: number | null;
  counts: Record<AccessRequestStatus, number>;
}

/** The landing page form. `website` is the honeypot and stays empty. */
export interface AccessRequestInput {
  name: string;
  email: string;
  company?: string;
  role?: string;
  message?: string;
  website: string;
}

/** Field limits, mirrored from the server (internal/httpapi/access_requests.go). */
export const ACCESS_REQUEST_LIMITS = {
  name: 200,
  email: 254,
  company: 200,
  role: 200,
  message: 2000,
} as const;

export const ACCESS_REQUEST_FILTERS: readonly { id: AccessRequestFilter; label: string }[] = [
  { id: 'new', label: 'New' },
  { id: 'approved', label: 'Approved' },
  { id: 'declined', label: 'Declined' },
  { id: 'all', label: 'All' },
];

const json = (method: 'POST' | 'PATCH', body: unknown): RequestInit => ({
  method,
  body: JSON.stringify(body),
  headers: { 'Content-Type': 'application/json' },
});

/** POST /access-requests: 202 `{ok: true}` whatever happens to the request (duplicates and spam included). */
export function postAccessRequest(input: AccessRequestInput): Promise<{ ok: true }> {
  const body: Record<string, string> = { name: input.name.trim(), email: input.email.trim(), website: input.website };
  for (const k of ['company', 'role', 'message'] as const) {
    const v = input[k]?.trim();
    if (v) body[k] = v;
  }
  return request<{ ok: true }>('/access-requests', json('POST', body));
}

export function getAccessRequests(params: { status?: AccessRequestFilter; before?: number; limit?: number } = {}): Promise<AccessRequestsResponse> {
  const q = new URLSearchParams();
  if (params.status && params.status !== 'all') q.set('status', params.status);
  if (params.before !== undefined) q.set('before', String(params.before));
  if (params.limit !== undefined) q.set('limit', String(params.limit));
  const s = q.toString();
  return request<AccessRequestsResponse>(`/access-requests${s ? `?${s}` : ''}`);
}

export function patchAccessRequest(id: number, status: AccessRequestStatus): Promise<AccessRequest> {
  return request<AccessRequest>(`/access-requests/${id}`, json('PATCH', { status }));
}

export const STATUS_LABELS: Record<AccessRequestStatus, string> = {
  new: 'New',
  approved: 'Approved',
  declined: 'Declined',
};

/** Client-side check before posting; the server validates again. Null when fine. */
export function validateAccessRequest(input: AccessRequestInput): { field: keyof typeof ACCESS_REQUEST_LIMITS; message: string } | null {
  const name = input.name.trim();
  const email = input.email.trim();
  if (name === '') return { field: 'name', message: 'Please enter your name.' };
  if (email === '') return { field: 'email', message: 'Please enter your work email.' };
  if (!/^[^\s@<>()[\]\\,;:"]+@[^\s@<>()[\]\\,;:"]+\.[^\s@<>()[\]\\,;:".]+$/.test(email)) {
    return { field: 'email', message: 'That does not look like an email address.' };
  }
  for (const k of Object.keys(ACCESS_REQUEST_LIMITS) as (keyof typeof ACCESS_REQUEST_LIMITS)[]) {
    const v = (input[k] ?? '').trim();
    if (v.length > ACCESS_REQUEST_LIMITS[k]) return { field: k, message: `Please keep the ${k} under ${ACCESS_REQUEST_LIMITS[k]} characters.` };
  }
  return null;
}
