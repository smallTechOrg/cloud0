import crypto from 'node:crypto';

// e2e signs in without a real Zer0: the server runs with this throwaway Zer0
// config (the issuer is never contacted) and the browser carries a cloud0_user
// session minted for its client secret, as cloud0 issues one after "Sign in
// with Google" (internal/httpapi/auth_zer0.go: seal; internal/testenv is the Go twin).

export const E2E_ZER0_ENV = {
  CLOUD0_ZER0_ISSUER: 'https://zer0.invalid',
  CLOUD0_ZER0_TENANT: 'e2e',
  CLOUD0_ZER0_CLIENT_ID: 'cloud0',
  CLOUD0_ZER0_CLIENT_SECRET: 'e2e-throwaway-client-secret',
};

const b64url = (b: Buffer) => b.toString('base64url');

/** A cloud0_user cookie (admin, valid for a day) for the e2e server at host. */
export function e2eSessionCookie(host: string) {
  const key = crypto.createHash('sha256').update(`cloud0 zer0 session key\0${E2E_ZER0_ENV.CLOUD0_ZER0_CLIENT_SECRET}`).digest();
  const payload = b64url(
    Buffer.from(
      JSON.stringify({
        sub: 'u_e2e',
        email: 'e2e@example.com',
        name: 'E2E',
        tenant: E2E_ZER0_ENV.CLOUD0_ZER0_TENANT,
        role: 'admin',
        exp: Math.floor(Date.now() / 1000) + 24 * 3600,
      }),
    ),
  );
  const sig = b64url(crypto.createHmac('sha256', key).update(`cloud0-user|${payload}`).digest());
  return {
    name: 'cloud0_user',
    value: `${payload}.${sig}`,
    domain: host,
    path: '/',
    expires: -1,
    httpOnly: true,
    secure: false,
    sameSite: 'Lax' as const,
  };
}
