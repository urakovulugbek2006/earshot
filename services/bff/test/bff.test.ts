/**
 * The BFF against the real identity service, in one process.
 *
 * The `IdentityClient` port is backed here by identity-svc's own Fastify
 * `inject()`, so these tests exercise real registration, real argon2, real
 * refresh-token rotation and a real database — with no socket, no port and
 * nothing to tear down. A stubbed identity would have agreed with whatever
 * this file expected, which is the opposite of useful.
 */
import { PGlite } from '@electric-sql/pglite';
import assert from 'node:assert/strict';
import { after, before, describe, it } from 'node:test';
import type { FastifyInstance } from 'fastify';

import { migrate } from '@earshot/migrate';
import {
  argon2Hasher,
  makeAccessTokenMinter,
  makeApp as makeIdentityApp,
  makeSessionRepository,
  makeUserRepository,
  refreshTokenMinter,
  systemClock,
  type Sql,
} from '@earshot/identity';

import { makeVerifier } from '../src/access-token.ts';
import { makeApp, REFRESH_COOKIE } from '../src/app.ts';
import type { Answer, IdentityClient } from '../src/identity-client.ts';

const MIGRATIONS = new URL('../../identity/migrations', import.meta.url).pathname;
const SECRET = 'test-secret-at-least-32-chars-long';
const PASSWORD = 'correct horse battery';

let db: PGlite;
let identity: FastifyInstance;
let app: FastifyInstance;
let unique = 0;
const anEmail = () => `bff-${Date.now()}-${++unique}@example.com`;

/** The port, wired to the real service instead of the network. */
function injectingClient(svc: FastifyInstance): IdentityClient {
  const call = async <T>(url: string, payload?: object): Promise<Answer<T>> => {
    // Branching at the call site rather than building a union: `inject` is
    // overloaded, and a union of option objects makes it pick the chainable
    // overload, which has no statusCode on it.
    const res =
      payload === undefined
        ? await svc.inject({ method: 'GET', url })
        : await svc.inject({ method: 'POST', url, payload });
    if (res.statusCode === 204) return { ok: true, status: 204, body: null as T };
    const body = res.body ? res.json() : null;
    return res.statusCode < 400
      ? { ok: true, status: res.statusCode, body: body as T }
      : { ok: false, status: res.statusCode, problem: body };
  };
  return {
    register: (i) => call('/sessions/register', i),
    login: (i) => call('/sessions/login', i),
    refresh: (t) => call('/sessions/refresh', { refreshToken: t }),
    logout: (t) => call('/sessions/logout', { refreshToken: t }),
    user: (id) => call(`/users/${id}`),
  };
}

before(async () => {
  db = new PGlite();
  const sql = db as unknown as Sql;
  await migrate(sql, MIGRATIONS, () => {}, 'identity');

  identity = makeIdentityApp({
    users: makeUserRepository(sql),
    sessions: makeSessionRepository(sql),
    hasher: argon2Hasher,
    tokens: refreshTokenMinter,
    access: makeAccessTokenMinter(SECRET),
    clock: systemClock,
  });
  await identity.ready();

  app = makeApp({
    identity: injectingClient(identity),
    verifyAccessToken: makeVerifier(SECRET),
    secureCookies: true,
  });
  await app.ready();
});

after(async () => {
  await app.close();
  await identity.close();
  await db.close();
});

const register = (email = anEmail()) =>
  app.inject({ method: 'POST', url: '/api/v1/auth/register', payload: { email, password: PASSWORD } });

/** Pulls the refresh cookie out of a Set-Cookie header the way a browser would. */
const cookieFrom = (res: { headers: Record<string, unknown> }): string => {
  const raw = res.headers['set-cookie'];
  const line = Array.isArray(raw) ? raw.find((c) => c.startsWith(REFRESH_COOKIE)) : (raw as string);
  assert.ok(line, 'no refresh cookie was set');
  return line.split(';')[0]!.split('=').slice(1).join('=');
};

describe('the BFF', () => {
  it('registers and answers with a session', async () => {
    const res = await register();
    assert.equal(res.statusCode, 201);
    const body = res.json();
    assert.ok(body.user.id);
    assert.ok(body.accessToken);
    assert.ok(body.expiresAt);
  });

  it('never returns the refresh token in a body', async () => {
    // The whole reason the cookie is httpOnly. If it is also in the body,
    // the cookie is decoration.
    for (const res of [await register(), await register()]) {
      assert.doesNotMatch(res.body, /refreshToken/i);
      assert.doesNotMatch(res.body, /refresh_token/i);
    }
  });

  it('sets the cookie httpOnly, secure, same-site and path-scoped', async () => {
    const raw = (await register()).headers['set-cookie'];
    const line = (Array.isArray(raw) ? raw[0] : raw) as string;
    assert.match(line, /HttpOnly/i, 'page JavaScript could read the session');
    assert.match(line, /Secure/i);
    assert.match(line, /SameSite=Strict/i);
    assert.match(line, /Path=\/api\/v1\/auth/i, 'the cookie would ride on every request');
  });

  it('accepts a token identity minted — the two implementations agree', async () => {
    // This is the guard that lets the BFF verify locally instead of sharing a
    // module with identity. Change either side's issuer, audience or
    // algorithm and this goes red.
    const body = (await register()).json();
    const { userId } = await makeVerifier(SECRET)(body.accessToken);
    assert.equal(userId, body.user.id);
  });

  it('refreshes from the cookie, not from the body', async () => {
    const first = await register();
    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/auth/refresh',
      cookies: { [REFRESH_COOKIE]: cookieFrom(first) },
    });
    assert.equal(res.statusCode, 200);
    assert.notEqual(cookieFrom(res), cookieFrom(first), 'the cookie was not rotated');
    assert.ok(res.json().accessToken);
  });

  it('answers 401 when there is no cookie at all', async () => {
    const res = await app.inject({ method: 'POST', url: '/api/v1/auth/refresh' });
    assert.equal(res.statusCode, 401);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
    assert.equal(res.json().code, 'session_expired');
  });

  it('clears the cookie when a replayed token revokes the family', async () => {
    const first = await register();
    const token = cookieFrom(first);
    await app.inject({ method: 'POST', url: '/api/v1/auth/refresh', cookies: { [REFRESH_COOKIE]: token } });

    const replay = await app.inject({
      method: 'POST', url: '/api/v1/auth/refresh', cookies: { [REFRESH_COOKIE]: token },
    });
    assert.equal(replay.statusCode, 401);
    assert.equal(replay.json().code, 'refresh_reused');
    // A dead cookie the browser keeps presenting is how a client ends up in a
    // 401 loop it cannot explain.
    const cleared = replay.headers['set-cookie'];
    assert.ok(cleared, 'the revoked cookie was left in the browser');
  });

  it('passes an inner problem through with its code intact', async () => {
    const email = anEmail();
    await register(email);
    const again = await register(email);
    assert.equal(again.statusCode, 409);
    assert.equal(again.json().code, 'email_taken');
  });

  it('serves /me to a bearer token and refuses without one', async () => {
    const body = (await register()).json();

    const mine = await app.inject({
      method: 'GET', url: '/api/v1/me', headers: { authorization: `Bearer ${body.accessToken}` },
    });
    assert.equal(mine.statusCode, 200);
    assert.equal(mine.json().id, body.user.id);

    for (const headers of [{}, { authorization: 'Bearer nonsense' }, { authorization: body.accessToken }]) {
      const res = await app.inject({ method: 'GET', url: '/api/v1/me', headers });
      assert.equal(res.statusCode, 401, `expected 401 for ${JSON.stringify(headers)}`);
    }
  });

  it('refuses a token signed by somebody else', async () => {
    const other = makeAccessTokenMinter('a-completely-different-secret-32+');
    const forged = await other.mint(crypto.randomUUID(), new Date());
    const res = await app.inject({
      method: 'GET', url: '/api/v1/me', headers: { authorization: `Bearer ${forged.token}` },
    });
    assert.equal(res.statusCode, 401);
  });

  it('logs out, and logging out without a session is still 204', async () => {
    const first = await register();
    const out = await app.inject({
      method: 'POST', url: '/api/v1/auth/logout', cookies: { [REFRESH_COOKIE]: cookieFrom(first) },
    });
    assert.equal(out.statusCode, 204);

    const again = await app.inject({ method: 'POST', url: '/api/v1/auth/logout' });
    assert.equal(again.statusCode, 204);
  });

  it('answers problem+json for an unknown route', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/v1/nope' });
    assert.equal(res.statusCode, 404);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
  });
});
