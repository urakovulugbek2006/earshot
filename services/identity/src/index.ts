/**
 * What identity-svc offers to anything that imports it as a library.
 *
 * In production nothing does: the BFF reaches it over HTTP. This exists for
 * tests in other packages, which can then run against the real registration,
 * the real argon2 and the real rotation instead of a stub that agrees with
 * whatever the test expects.
 */
export { makeApp } from './http/app.ts';
export { argon2Hasher, refreshTokenMinter } from './adapters/crypto.ts';
export { makeAccessTokenMinter, ACCESS_TTL_MS } from './adapters/jwt.ts';
export { makeSessionRepository, makeUserRepository } from './adapters/postgres.ts';
export type { Sql } from './adapters/postgres.ts';
export { systemClock } from './ports.ts';
export type { Deps } from './app/use-cases.ts';
