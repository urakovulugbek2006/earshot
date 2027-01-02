/**
 * These run against real PostgreSQL — PGlite, the engine compiled to WASM —
 * so the constraints, the transactions and the error codes are the real ones.
 * No repository is mocked. A mock would have proved nothing about the only
 * question that matters here: whether the rotation is actually atomic.
 *
 * (The container this was written in has no Docker daemon, so testcontainers
 * was not an option. It turned out to be the better default anyway: these run
 * in about a second with no daemon, which means they run on every save.)
 */
import { PGlite } from '@electric-sql/pglite';
import assert from 'node:assert/strict';
import { after, before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import pg from 'pg';

import { migrate } from '@earshot/migrate';

import { DisplayName } from '../src/domain/display-name.ts';
import { Email } from '../src/domain/email.ts';
import { Password } from '../src/domain/password.ts';
import {
  EmailAlreadyRegistered,
  InvalidCredentials,
  InvalidDisplayName,
  InvalidEmail,
  RefreshTokenExpired,
  RefreshTokenInvalid,
  RefreshTokenReused,
  WeakPassword,
} from '../src/domain/errors.ts';
import { decideRotation, type StoredRefreshToken } from '../src/domain/session.ts';
import { argon2Hasher, refreshTokenMinter } from '../src/adapters/crypto.ts';
import { makeAccessTokenMinter } from '../src/adapters/jwt.ts';
import { makeSessionRepository, makeUserRepository, type Sql } from '../src/adapters/postgres.ts';
import {
  refreshSession,
  registerUser,
  signIn,
  signOut,
  type Deps,
} from '../src/app/use-cases.ts';
import type { Clock } from '../src/ports.ts';

/* ── pure domain ──────────────────────────────────────────────────────── */

describe('Email', () => {
  it('normalises case and whitespace', () => {
    assert.equal(Email.parse('  Mara@Example.COM ').toString(), 'mara@example.com');
  });

  it('rejects what is not an address', () => {
    for (const bad of ['', '   ', 'mara', 'mara@', '@example.com', 'a b@c.d', 'mara@example']) {
      assert.throws(() => Email.parse(bad), InvalidEmail, `should reject ${JSON.stringify(bad)}`);
    }
  });

  it('rejects an address longer than the RFC limit', () => {
    assert.throws(() => Email.parse('a'.repeat(250) + '@b.co'), InvalidEmail);
  });

  it('tryParse returns null instead of throwing', () => {
    assert.equal(Email.tryParse('nope'), null);
    assert.ok(Email.tryParse('a@b.co'));
  });
});

describe('DisplayName', () => {
  const parse = (raw: string) => DisplayName.parse(raw).toString();

  it('takes any script, and tidies the spacing', () => {
    for (const ok of ['Nazira', 'Нигора', 'بهار', '\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645', '👨\u200d👩\u200d👧']) {
      assert.equal(parse(ok), ok);
    }
    assert.equal(parse('  Nazira   K. \n'), 'Nazira K.');
  });

  it('refuses a name nobody could see', () => {
    for (const blank of ['', '   ', '\u200d', '\u3164', '\u2800', '\u0301']) {
      assert.throws(() => parse(blank), InvalidDisplayName, JSON.stringify(blank));
    }
  });

  it('refuses a name that would disturb the line it is printed in', () => {
    for (const bad of ['a\nb', 'a\u2028b', '\u202eevil', 'a\u0000b', 'a\u200bb']) {
      assert.throws(() => parse(bad), InvalidDisplayName, JSON.stringify(bad));
    }
  });

  it('counts characters the way the column does', () => {
    assert.equal(parse('🎧'.repeat(40)), '🎧'.repeat(40));
    assert.throws(() => parse('a'.repeat(41)), InvalidDisplayName);
  });
});

describe('Password', () => {
  it('requires length, not composition', () => {
    assert.throws(() => Password.parse('short'), WeakPassword);
    assert.ok(Password.parse('correct horse battery'));
  });

  it('caps length, because argon2 is linear in input', () => {
    assert.throws(() => Password.parse('x'.repeat(1025)), WeakPassword);
  });

  it('never prints itself', () => {
    const p = Password.parse('super secret value');
    assert.equal(String(p), '[password]');
    assert.equal(JSON.stringify({ p }), '{"p":"[password]"}');
    assert.ok(!JSON.stringify({ p }).includes('secret'));
  });
});

describe('decideRotation', () => {
  const base: StoredRefreshToken = {
    id: 't1',
    sessionId: 's1',
    tokenHash: 'h',
    issuedAt: new Date('2026-01-01T00:00:00Z'),
    expiresAt: new Date('2026-02-01T00:00:00Z'),
    usedAt: null,
    unclaimed: false,
    revokedAt: null,
  };
  const now = new Date('2026-01-10T00:00:00Z');

  it('rotates a live, unspent token', () => {
    assert.deepEqual(decideRotation(base, now), {
      kind: 'rotate',
      spend: 't1',
      sessionId: 's1',
    });
  });

  it('refuses a token it has never seen', () => {
    assert.throws(() => decideRotation(null, now), RefreshTokenInvalid);
  });

  it('reports reuse for a spent token', () => {
    assert.deepEqual(decideRotation({ ...base, usedAt: now }, now), {
      kind: 'reuse-detected',
      revokeSession: 's1',
    });
  });

  it('treats a spent AND expired token as reuse, not as expiry', () => {
    // Order matters: a replay is still a leak even if the token had expired,
    // and the family still has to be revoked.
    const spentAndExpired = { ...base, usedAt: now, expiresAt: new Date('2026-01-02T00:00:00Z') };
    assert.equal(decideRotation(spentAndExpired, now).kind, 'reuse-detected');
  });

  it('refuses a revoked family', () => {
    assert.throws(() => decideRotation({ ...base, revokedAt: now }, now), RefreshTokenInvalid);
  });

  it('refuses an expired token', () => {
    const expired = { ...base, expiresAt: new Date('2026-01-05T00:00:00Z') };
    assert.throws(() => decideRotation(expired, now), RefreshTokenExpired);
  });

  it('answers again while the answer may have got lost, and not for long', () => {
    const lost = { ...base, usedAt: now, unclaimed: true };
    const after = (ms: number) => new Date(now.getTime() + ms);
    assert.equal(decideRotation(lost, after(30_000)).kind, 'rotate');
    assert.equal(decideRotation(lost, after(30_001)).kind, 'reuse-detected');
    assert.equal(decideRotation({ ...lost, revokedAt: now }, now).kind, 'reuse-detected');
  });

  it('treats the expiry instant itself as expired', () => {
    assert.throws(() => decideRotation({ ...base, expiresAt: now }, now), RefreshTokenExpired);
  });
});


/* ── the database under test ──────────────────────────────────────────── */

const MIGRATIONS = fileURLToPath(new URL('../migrations', import.meta.url));

let pglite: PGlite | null = null;
let pool: pg.Pool | null = null;

async function connect(): Promise<Sql> {
  const url = process.env['DATABASE_URL'];
  if (url) {
    const one = new pg.Client({ connectionString: url });
    await one.connect();
    await migrate(one as unknown as Sql, MIGRATIONS, () => {}, 'identity');
    await one.end();
    // As the service has it: several connections, so two requests are really at
    // it together, and nothing may count on the next query going to the same.
    pool = new pg.Pool({ connectionString: url, max: 10 });
    const sql = pool as unknown as Sql;
    // A real server keeps its rows between runs, and these tests assume an
    // empty table. Cascade reaches sessions and refresh_tokens.
    await sql.query('truncate identity.users cascade');
    return sql;
  }
  pglite = new PGlite();
  const sql = pglite as unknown as Sql;
  await migrate(sql, MIGRATIONS, () => {}, 'identity');
  return sql;
}

async function disconnect(): Promise<void> {
  if (pool) await pool.end();
  if (pglite) await pglite.close();
  pool = null;
  pglite = null;
}

/* ── against real Postgres ────────────────────────────────────────────── */

describe(`identity service [${process.env['DATABASE_URL'] ? 'real postgres' : 'pglite'}]`, () => {
  let deps: Deps;
  let clock: { current: Date } & Clock;

  before(async () => {
    // Same suite, either engine. Without DATABASE_URL it runs on PGlite
    // (PostgreSQL 19 in WASM, no daemon, ~2s). With it, the identical tests
    // run against a real server — which is what proves PGlite is not lying:
    // it is a different major version from the one production pins, and a
    // test suite that only ever sees one engine cannot tell you that.
    const sql = await connect();
    clock = {
      current: new Date('2026-03-01T12:00:00Z'),
      now() {
        return this.current;
      },
    };
    deps = {
      users: makeUserRepository(sql),
      sessions: makeSessionRepository(sql),
      hasher: argon2Hasher,
      tokens: refreshTokenMinter,
      // The real minter, not a stub: signing is cheap, and a stub here would
      // mean nothing ever checks that what we hand out can be verified.
      access: makeAccessTokenMinter('test-secret-at-least-32-chars-long'),
      clock,
    };
  });

  after(async () => {
    await disconnect();
  });

  it('registers a user and opens a session', async () => {
    const out = await registerUser(deps, {
      email: 'Mara@Example.com',
      password: 'correct horse battery',
    });
    assert.equal(out.user.email, 'mara@example.com', 'stored address is normalised');
    assert.ok(out.sessionId);
    assert.ok(out.refreshToken.length > 20);
    assert.ok(!out.user.passwordHash.includes('correct'), 'password is not stored in the clear');
    assert.ok(out.user.passwordHash.startsWith('$argon2id$'), 'hashed with argon2id');
  });

  it('refuses a second registration of the same address, ignoring case', async () => {
    await assert.rejects(
      registerUser(deps, { email: 'MARA@EXAMPLE.COM', password: 'another good one' }),
      EmailAlreadyRegistered
    );
  });

  it('signs in with the right password', async () => {
    const out = await signIn(deps, { email: 'mara@example.com', password: 'correct horse battery' });
    assert.ok(out.refreshToken);
    assert.equal(out.user.email, 'mara@example.com');
  });

  it('gives the same error for a wrong password, an unknown address and a malformed one', async () => {
    const errors: string[] = [];
    for (const input of [
      { email: 'mara@example.com', password: 'wrong password here' },
      { email: 'nobody@example.com', password: 'correct horse battery' },
      { email: 'not-an-address', password: 'correct horse battery' },
    ]) {
      await signIn(deps, input).then(
        () => assert.fail('should not sign in'),
        (e: Error) => errors.push(e.message)
      );
    }
    assert.equal(new Set(errors).size, 1, 'all three must be indistinguishable');
    assert.ok(errors[0]!.includes('email or password'));
  });

  it('rotates: the new token works and the old one stops working', async () => {
    const first = await signIn(deps, {
      email: 'mara@example.com',
      password: 'correct horse battery',
    });

    const second = await refreshSession(deps, { refreshToken: first.refreshToken });
    assert.notEqual(second.refreshToken, first.refreshToken, 'a fresh token is issued');
    assert.equal(second.sessionId, first.sessionId, 'still the same session');
    assert.ok(second.userId, 'the owner comes back with the rotation, in one round trip');

    const third = await refreshSession(deps, { refreshToken: second.refreshToken });
    assert.ok(third.refreshToken);
  });

  const refresh = (refreshToken: string) => refreshSession(deps, { refreshToken });
  const live = (sessionId: string) => deps.sessions.countActiveTokens(sessionId);
  const start = () => signIn(deps, { email: 'mara@example.com', password: 'correct horse battery' });

  it('detects reuse: a token whose answer was used revokes the whole family', async () => {
    const first = await start();
    const second = await refresh(first.refreshToken);
    const third = await refresh(second.refreshToken);

    // The leaked token comes back.
    await assert.rejects(refresh(first.refreshToken), RefreshTokenReused);

    // And the token the legitimate client was holding is dead too. That is the
    // point: we cannot tell victim from thief, so both are signed out.
    await assert.rejects(refresh(third.refreshToken), RefreshTokenInvalid);
    assert.equal(await live(first.sessionId), 0, 'no live tokens remain in the family');
  });

  it('detects it half a minute later, whether or not the answer was used', async () => {
    const first = await start();
    await refresh(first.refreshToken);
    clock.current = new Date(clock.current.getTime() + 31_000);
    await assert.rejects(refresh(first.refreshToken), RefreshTokenReused);
    assert.equal(await live(first.sessionId), 0);
  });

  it('keeps somebody signed in whose page was reloaded before the answer came', async () => {
    const first = await start();
    for (let i = 0; i < 3; i++) await refresh(first.refreshToken);
    const got = await refresh(first.refreshToken);
    assert.equal(await live(first.sessionId), 1, 'and only one of the four answers is good');
    assert.ok(await refresh(got.refreshToken));
  });

  it('finds the thief who was given another answer when the owner comes with the first', async () => {
    const stolen = await start();
    const owner = await refresh(stolen.refreshToken);
    const thief = await refresh(stolen.refreshToken);
    await assert.rejects(refresh(owner.refreshToken), RefreshTokenReused);
    await assert.rejects(refresh(thief.refreshToken), RefreshTokenInvalid);
  });

  it('gives two requests racing for the same token one live token between them', async () => {
    for (let i = 0; i < 20; i++) {
      const { sessionId, refreshToken } = await start();
      await Promise.all([refresh(refreshToken), refresh(refreshToken), refresh(refreshToken)]);
      assert.equal(await live(sessionId), 1);
    }
  });

  it('does not mix up the sessions of people who refresh at the same moment', async () => {
    const all = await Promise.all(Array.from({ length: 24 }, start));
    let now = all.map((s) => s.refreshToken);
    for (let round = 0; round < 5; round++) {
      now = (await Promise.all(now.map(refresh))).map((s) => s.refreshToken);
    }
    for (const s of all) assert.equal(await live(s.sessionId), 1);
  });

  it('expires a refresh token once its lifetime has passed', async () => {
    const out = await signIn(deps, {
      email: 'mara@example.com',
      password: 'correct horse battery',
    });
    clock.current = new Date(out.refreshExpiresAt.getTime() + 1000);
    await assert.rejects(
      refreshSession(deps, { refreshToken: out.refreshToken }),
      RefreshTokenExpired
    );
    clock.current = new Date('2026-03-01T12:00:00Z');
  });

  it('signs out, and signing out twice is not an error', async () => {
    const out = await signIn(deps, {
      email: 'mara@example.com',
      password: 'correct horse battery',
    });
    await signOut(deps, { refreshToken: out.refreshToken });
    await assert.rejects(
      refreshSession(deps, { refreshToken: out.refreshToken }),
      RefreshTokenInvalid
    );
    await signOut(deps, { refreshToken: out.refreshToken });
    await signOut(deps, { refreshToken: 'a token that never existed' });
  });

  it('rejects a credential that was never issued', async () => {
    await assert.rejects(
      refreshSession(deps, { refreshToken: 'definitely-not-a-real-token' }),
      RefreshTokenInvalid
    );
  });
});
