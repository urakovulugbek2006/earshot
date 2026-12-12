#!/usr/bin/env node
/**
 * identity-svc, listening on an address only the cluster can reach.
 */
import pg from 'pg';

import { argon2Hasher, refreshTokenMinter } from '../adapters/crypto.ts';
import { makeAccessTokenMinter } from '../adapters/jwt.ts';
import { makeSessionRepository, makeUserRepository, type Sql } from '../adapters/postgres.ts';
import { makeApp } from '../http/app.ts';
import { systemClock } from '../ports.ts';

const need = (name: string): string => {
  const v = process.env[name];
  if (!v) {
    console.error(`${name} is not set. See docs/10-local-setup.md`);
    process.exit(1);
  }
  return v;
};

// A pool, not a client: every request needs a connection and opening one per
// request would spend more time on the handshake than on the query.
const pool = new pg.Pool({ connectionString: need('DATABASE_URL'), max: 10 });
const sql = pool as unknown as Sql;

const app = makeApp({
  users: makeUserRepository(sql),
  sessions: makeSessionRepository(sql),
  hasher: argon2Hasher,
  tokens: refreshTokenMinter,
  access: makeAccessTokenMinter(need('ACCESS_TOKEN_SECRET')),
  clock: systemClock,
});

const port = Number(process.env['PORT'] ?? 4001);
await app.listen({ port, host: '0.0.0.0' });
console.log(`identity listening on :${port}`);
