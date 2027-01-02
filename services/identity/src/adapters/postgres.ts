/**
 * Infrastructure: the Postgres implementations of the repository ports.
 *
 * Written against a minimal `Sql` interface rather than the `pg` Pool type, so
 * the same code runs against real Postgres in production and against PGlite
 * in tests. The tests therefore exercise real SQL — real constraints, real
 * transactions, real error codes — with no database server and no mocks. A
 * mocked repository would have proved nothing about the one thing that
 * matters here, which is whether the rotation is actually atomic.
 */
import type { Sql } from '@earshot/migrate';

import { Email } from '../domain/email.ts';
import { EmailAlreadyRegistered } from '../domain/errors.ts';
import type { StoredRefreshToken } from '../domain/session.ts';
import type { SessionRepository, User, UserId, UserRepository } from '../ports.ts';

export type { Sql };

/** Postgres raises this on any unique-index violation. */
const UNIQUE_VIOLATION = '23505';

/* ── users ────────────────────────────────────────────────────────────── */

export function makeUserRepository(sql: Sql): UserRepository {
  const toName = (r: Record<string, unknown>) =>
    r['display_name'] === null ? null : String(r['display_name']);
  const toUser = (r: Record<string, unknown>): User => ({
    id: String(r['id']),
    email: String(r['email']),
    passwordHash: String(r['password_hash']),
    displayName: toName(r),
    createdAt: new Date(String(r['created_at'])),
  });

  return {
    async findByEmail(email: Email) {
      // lower() on both sides so the functional unique index is actually used
      // rather than the planner falling back to a sequential scan.
      const { rows } = await sql.query(
        `select id, email, password_hash, display_name, created_at
           from identity.users
          where lower(email) = lower($1)
          limit 1`,
        [email.toString()]
      );
      return rows[0] ? toUser(rows[0]) : null;
    },

    async findById(id: UserId) {
      const { rows } = await sql.query(
        `select id, email, password_hash, display_name, created_at
           from identity.users
          where id = $1`,
        [id]
      );
      return rows[0] ? toUser(rows[0]) : null;
    },

    async insert({ email, passwordHash, displayName }) {
      try {
        const { rows } = await sql.query(
          `insert into identity.users (email, password_hash, display_name)
                values ($1, $2, $3)
             returning id, email, password_hash, display_name, created_at`,
          [email.toString(), passwordHash, displayName?.toString() ?? null]
        );
        return toUser(rows[0]!);
      } catch (err) {
        // No check-then-insert: the index decides, so two concurrent
        // registrations of the same address cannot both succeed.
        if ((err as { code?: string }).code === UNIQUE_VIOLATION) {
          throw new EmailAlreadyRegistered('that email is already registered');
        }
        throw err;
      }
    },

    async rename(id, displayName, at) {
      const { rows } = await sql.query(
        `update identity.users
            set display_name = $2, updated_at = $3
          where id = $1
      returning id, email, password_hash, display_name, created_at`,
        [id, displayName.toString(), at]
      );
      return rows[0] ? toUser(rows[0]) : null;
    },

    async people(ids) {
      const { rows } = await sql.query(
        `select id, display_name from identity.users where id = any($1::uuid[])`,
        [ids]
      );
      return rows.map((r) => ({ id: String(r['id']), displayName: toName(r) }));
    },
  };
}

/* ── sessions and refresh tokens ──────────────────────────────────────── */

export function makeSessionRepository(sql: Sql): SessionRepository {
  return {
    async open({ userId, tokenHash, issuedAt, expiresAt, userAgent }) {
      const { rows: s } = await sql.query(
        `insert into identity.sessions (user_id, user_agent, created_at)
              values ($1, $2, $3)
           returning id`,
        [userId, userAgent, issuedAt]
      );
      const sessionId = String(s[0]!['id']);

      const { rows: t } = await sql.query(
        `insert into identity.refresh_tokens (session_id, token_hash, issued_at, expires_at)
              values ($1, $2, $3, $4)
           returning id`,
        [sessionId, tokenHash, issuedAt, expiresAt]
      );
      return { sessionId, tokenId: String(t[0]!['id']) };
    },

    async findTokenByHash(tokenHash) {
      // Revocation lives on the session, because it is a property of the
      // whole family. Joining it in here means the domain sees one coherent
      // token record and never has to ask a second question.
      const { rows } = await sql.query(
        `select t.id, t.session_id, t.token_hash, t.issued_at, t.expires_at,
                t.used_at, s.revoked_at,
                exists (select from identity.refresh_tokens a where a.succeeds = t.id)
                and not exists (
                  select from identity.refresh_tokens a
                    join identity.refresh_tokens b on b.succeeds = a.id
                   where a.succeeds = t.id) as unclaimed
           from identity.refresh_tokens t
           join identity.sessions s on s.id = t.session_id
          where t.token_hash = $1`,
        [tokenHash]
      );
      const r = rows[0];
      if (!r) return null;

      const stored: StoredRefreshToken = {
        id: String(r['id']),
        sessionId: String(r['session_id']),
        tokenHash: String(r['token_hash']),
        issuedAt: new Date(String(r['issued_at'])),
        expiresAt: new Date(String(r['expires_at'])),
        usedAt: r['used_at'] ? new Date(String(r['used_at'])) : null,
        unclaimed: r['unclaimed'] === true,
        revokedAt: r['revoked_at'] ? new Date(String(r['revoked_at'])) : null,
      };
      return stored;
    },

    async rotate({ spendTokenId, nextTokenHash, at, expiresAt }) {
      // One statement, because `begin` sent to a pool opens a transaction on
      // one of its connections and the next query goes to another.
      //
      // `used_at is null` is what makes this safe under concurrency: a family
      // has one live token, two requests both reach for it, and exactly one
      // updates a row. The other waits, finds it spent, and gets nothing.
      const { rows } = await sql.query(
        `with spent as (
           update identity.refresh_tokens
              set used_at = $2
            where (id = $1 or succeeds = $1) and used_at is null
        returning session_id
         ), next as (
           insert into identity.refresh_tokens
                       (session_id, token_hash, issued_at, expires_at, succeeds)
                select session_id, $3, $2, $4, $1 from spent
             returning id, session_id
         )
         select next.id, s.user_id
           from next join identity.sessions s on s.id = next.session_id`,
        [spendTokenId, at, nextTokenHash, expiresAt]
      );
      const r = rows[0];
      return r ? { tokenId: String(r['id']), userId: String(r['user_id']) } : null;
    },

    async revokeSession(sessionId, at) {
      // Marking the family is enough — findTokenByHash joins it, so every
      // token in the family becomes unusable in one write.
      await sql.query(
        `update identity.sessions
            set revoked_at = $2
          where id = $1 and revoked_at is null`,
        [sessionId, at]
      );
    },

    async countActiveTokens(sessionId) {
      const { rows } = await sql.query(
        `select count(*)::int as n
           from identity.refresh_tokens t
           join identity.sessions s on s.id = t.session_id
          where t.session_id = $1
            and t.used_at is null
            and s.revoked_at is null`,
        [sessionId]
      );
      return Number(rows[0]!['n']);
    },
  };
}
