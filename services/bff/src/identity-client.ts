/**
 * How the BFF reaches identity-svc.
 *
 * A port, so the tests can put the real identity service behind it without a
 * socket — `test/bff.test.ts` backs this with that service's own Fastify
 * `inject()`. The BFF therefore runs against real registration, real argon2
 * and real rotation, while staying in one process.
 */
export type IdentityUser = {
  id: string;
  email: string;
  displayName: string | null;
  emailVerified: boolean;
  createdAt: string;
};

/** What one listener may learn about another. */
export type Person = { id: string; displayName: string | null };

export type IssuedSession = {
  user: IdentityUser;
  accessToken: string;
  accessExpiresAt: string;
  refreshToken: string;
  refreshExpiresAt: string;
};

/** What identity answered. `ok: false` carries its problem body through unchanged. */
export type Answer<T> =
  | { ok: true; status: number; body: T }
  | { ok: false; status: number; problem: unknown };

export interface IdentityClient {
  register(input: {
    email: string;
    password: string;
    displayName?: string;
    userAgent: string | null;
  }): Promise<Answer<IssuedSession>>;
  login(input: { email: string; password: string; userAgent: string | null }): Promise<Answer<IssuedSession>>;
  refresh(refreshToken: string): Promise<Answer<IssuedSession>>;
  logout(refreshToken: string): Promise<Answer<null>>;
  user(userId: string): Promise<Answer<IdentityUser>>;
  rename(userId: string, displayName: string): Promise<Answer<IdentityUser>>;
  people(ids: string): Promise<Answer<{ items: Person[] }>>;
}

/** The real one: plain HTTP to an address only reachable inside the cluster. */
export function httpIdentityClient(baseUrl: string, timeoutMs = 2000): IdentityClient {
  const call = async <T>(path: string, init?: RequestInit): Promise<Answer<T>> => {
    // A timeout on every call, because the default is to wait forever and a
    // BFF that waits forever is a BFF that takes the whole site down with one
    // slow dependency (docs/11-networking.md, Part 5).
    const res = await fetch(new URL(path, baseUrl), {
      ...init,
      headers: { 'content-type': 'application/json', ...(init?.headers ?? {}) },
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (res.status === 204) return { ok: true, status: 204, body: null as T };
    const body = await res.json().catch(() => null);
    return res.ok
      ? { ok: true, status: res.status, body: body as T }
      : { ok: false, status: res.status, problem: body };
  };

  return {
    register: (input) => call('/sessions/register', { method: 'POST', body: JSON.stringify(input) }),
    login: (input) => call('/sessions/login', { method: 'POST', body: JSON.stringify(input) }),
    refresh: (refreshToken) =>
      call('/sessions/refresh', { method: 'POST', body: JSON.stringify({ refreshToken }) }),
    logout: (refreshToken) =>
      call('/sessions/logout', { method: 'POST', body: JSON.stringify({ refreshToken }) }),
    user: (userId) => call(`/users/${encodeURIComponent(userId)}`),
    rename: (userId, displayName) =>
      call(`/users/${encodeURIComponent(userId)}`, {
        method: 'PATCH',
        body: JSON.stringify({ displayName }),
      }),
    people: (ids) => call(`/users?ids=${encodeURIComponent(ids)}`),
  };
}
