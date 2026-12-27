/**
 * The HTTP layer, over the real use cases and a real database.
 *
 * PGlite only, deliberately: what varies between engines is SQL, and the SQL
 * is already covered on both by identity.test.ts and by the schema suite.
 * Nothing in this file would answer differently against a real server.
 *
 * `app.inject()` dispatches a request through Fastify's whole pipeline —
 * routing, body parsing, schema validation, the error handler, headers,
 * status codes — without opening a socket. So these are as fast as unit
 * tests and still test the thing a client will actually meet. No port, no
 * teardown, nothing to leak between runs.
 */
import { PGlite } from '@electric-sql/pglite';
import assert from 'node:assert/strict';
import { after, before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import type { FastifyInstance } from 'fastify';

import { migrate } from '@earshot/migrate';

import { argon2Hasher, refreshTokenMinter } from '../src/adapters/crypto.ts';
import { makeAccessTokenMinter } from '../src/adapters/jwt.ts';
import { makeSessionRepository, makeUserRepository, type Sql } from '../src/adapters/postgres.ts';
import { makeApp } from '../src/http/app.ts';
import { systemClock } from '../src/ports.ts';

const MIGRATIONS = fileURLToPath(new URL('../migrations', import.meta.url));
const SECRET = 'test-secret-at-least-32-chars-long';

let db: PGlite;
let app: FastifyInstance;
let unique = 0;
const anEmail = () => `http-${Date.now()}-${++unique}@example.com`;
const PASSWORD = 'correct horse battery';

before(async () => {
  db = new PGlite();
  const sql = db as unknown as Sql;
  await migrate(sql, MIGRATIONS, () => {}, 'identity');
  app = makeApp({
    users: makeUserRepository(sql),
    sessions: makeSessionRepository(sql),
    hasher: argon2Hasher,
    tokens: refreshTokenMinter,
    access: makeAccessTokenMinter(SECRET),
    clock: systemClock,
  });
  await app.ready();
});

after(async () => {
  await app.close();
  await db.close();
});

const register = (email = anEmail(), password = PASSWORD) =>
  app.inject({ method: 'POST', url: '/sessions/register', payload: { email, password } });

describe('identity over HTTP', () => {
  it('registers, and answers 201 with a session', async () => {
    const res = await register();
    assert.equal(res.statusCode, 201);
    const body = res.json();
    assert.ok(body.user.id);
    assert.ok(body.accessToken);
    assert.ok(body.refreshToken);
    assert.equal(body.user.email, body.user.email.toLowerCase());
  });

  it('never puts a password or a hash in a response', async () => {
    const res = await register();
    assert.doesNotMatch(res.body, /password/i, 'the word password appears in a response body');
    assert.doesNotMatch(res.body, /\$argon2/, 'a password hash reached a client');
  });

  it('mints an access token the service can verify', async () => {
    const body = (await register()).json();
    const { userId } = await makeAccessTokenMinter(SECRET).verify(body.accessToken, new Date());
    assert.equal(userId, body.user.id);
  });

  it('mints a different token every time, even within one second', async () => {
    // Two tokens for one user, as fast as the machine allows. Without a jti
    // claim these are identical: sub, iss and aud do not change and the
    // timestamps are whole seconds. Identical tokens cannot be told apart in
    // a log and cannot be revoked one at a time.
    const body = (await register()).json();
    const refreshed = (await app.inject({
      method: 'POST', url: '/sessions/refresh', payload: { refreshToken: body.refreshToken },
    })).json();
    assert.notEqual(refreshed.accessToken, body.accessToken);
  });

  it('refuses a token signed with a different secret', async () => {
    const body = (await register()).json();
    const other = makeAccessTokenMinter('a-completely-different-secret-32+');
    await assert.rejects(() => other.verify(body.accessToken, new Date()));
  });

  it('answers 409 and problem+json when the address is taken', async () => {
    const email = anEmail();
    await register(email);
    const res = await register(email);
    assert.equal(res.statusCode, 409);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
    assert.equal(res.json().code, 'email_taken');
  });

  it('gives one answer for a wrong password, an unknown address and a malformed one', async () => {
    const email = anEmail();
    await register(email);
    const attempts = await Promise.all([
      app.inject({ method: 'POST', url: '/sessions/login', payload: { email, password: 'wrong wrong wrong' } }),
      app.inject({ method: 'POST', url: '/sessions/login', payload: { email: anEmail(), password: PASSWORD } }),
      app.inject({ method: 'POST', url: '/sessions/login', payload: { email: 'not-an-address', password: PASSWORD } }),
    ]);
    // Identical status, identical code, identical title. Any difference here
    // tells a stranger whether an address has an account.
    const shapes = attempts.map((r) => `${r.statusCode} ${r.json().code} ${r.json().title}`);
    assert.equal(new Set(shapes).size, 1, `three different answers: ${shapes.join(' | ')}`);
    assert.equal(attempts[0]!.statusCode, 401);
  });

  it('rotates: the new refresh token works and the old one does not', async () => {
    const first = (await register()).json();
    const rotated = await app.inject({
      method: 'POST', url: '/sessions/refresh', payload: { refreshToken: first.refreshToken },
    });
    assert.equal(rotated.statusCode, 200);
    const second = rotated.json();
    assert.notEqual(second.refreshToken, first.refreshToken);
    assert.equal(second.user.id, first.user.id);

    const replay = await app.inject({
      method: 'POST', url: '/sessions/refresh', payload: { refreshToken: first.refreshToken },
    });
    assert.equal(replay.statusCode, 401);
    assert.equal(replay.json().code, 'refresh_reused');
  });

  it('kills the whole family when a spent token comes back', async () => {
    const first = (await register()).json();
    const second = (await app.inject({
      method: 'POST', url: '/sessions/refresh', payload: { refreshToken: first.refreshToken },
    })).json();

    // Replaying the first token revokes the family, so the token that was
    // still live a moment ago stops working too.
    await app.inject({ method: 'POST', url: '/sessions/refresh', payload: { refreshToken: first.refreshToken } });

    const after = await app.inject({
      method: 'POST', url: '/sessions/refresh', payload: { refreshToken: second.refreshToken },
    });
    assert.equal(after.statusCode, 401);
  });

  it('signs out, and signing out twice is not an error', async () => {
    const body = (await register()).json();
    for (const expected of [204, 204]) {
      const res = await app.inject({
        method: 'POST', url: '/sessions/logout', payload: { refreshToken: body.refreshToken },
      });
      assert.equal(res.statusCode, expected);
    }
  });

  it('answers 422 in problem+json for a body that is the wrong shape', async () => {
    const res = await app.inject({ method: 'POST', url: '/sessions/login', payload: { email: 'a@b.co' } });
    assert.equal(res.statusCode, 422);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
    assert.equal(res.json().code, 'validation_failed');
  });

  it('rejects a field nobody declared, rather than ignoring it', async () => {
    const res = await app.inject({
      method: 'POST',
      url: '/sessions/register',
      payload: { email: anEmail(), password: PASSWORD, isAdmin: true },
    });
    assert.equal(res.statusCode, 422);
  });

  it('renames, and 404s for somebody who does not exist', async () => {
    const { user } = (await register()).json();
    assert.equal(user.displayName, null, 'an account without a name must say so, not invent one');
    const rename = (id: string, displayName: string) =>
      app.inject({ method: 'PATCH', url: `/users/${id}`, payload: { displayName } });
    assert.equal((await rename(user.id, '  Nazira   K. ')).json().displayName, 'Nazira K.');
    assert.equal((await rename(crypto.randomUUID(), 'Nazira')).statusCode, 404);

    const refused = await rename(user.id, '\u202eevil');
    assert.equal(refused.statusCode, 422);
    assert.equal(refused.json().code, 'validation_failed');
  });

  it('names people by id without their email, and skips ids nobody has', async () => {
    const { user } = (await register()).json();
    const res = await app.inject({ url: `/users?ids=${user.id},${crypto.randomUUID()}` });
    assert.deepEqual(res.json(), { items: [{ id: user.id, displayName: null }] });
  });

  it('refuses more than a hundred ids, or something that is not one', async () => {
    const ids = Array.from({ length: 101 }, () => crypto.randomUUID()).join(',');
    for (const bad of [ids, 'nope', '']) {
      assert.equal((await app.inject({ url: `/users?ids=${bad}` })).statusCode, 422);
    }
  });

  it('answers problem+json for an unknown route too', async () => {
    const res = await app.inject({ method: 'GET', url: '/nope' });
    assert.equal(res.statusCode, 404);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
  });

  it('serves a user by id, and 404s for one that does not exist', async () => {
    const body = (await register()).json();
    const found = await app.inject({ method: 'GET', url: `/users/${body.user.id}` });
    assert.equal(found.statusCode, 200);
    assert.equal(found.json().email, body.user.email);

    const missing = await app.inject({ method: 'GET', url: `/users/${crypto.randomUUID()}` });
    assert.equal(missing.statusCode, 404);
    assert.equal(missing.json().code, 'not_found');
  });
});
