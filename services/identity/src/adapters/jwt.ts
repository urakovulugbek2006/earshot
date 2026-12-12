/**
 * The access token: a signed JWT, fifteen minutes, HS256.
 *
 * Hand-rolling JWT verification is a well-documented way to ship a hole — the
 * classic one is accepting `alg: none`, or letting the token choose its own
 * algorithm. `jose` refuses an algorithm the caller did not ask for, so that
 * class of bug is closed by the library rather than by remembering.
 *
 * HS256 (one shared secret) rather than RS256 (a key pair) because every
 * service that verifies these runs inside the same cluster and the secret
 * never leaves it. The day a third party has to verify one, this becomes
 * RS256 and only this file changes.
 */
import { randomUUID } from 'node:crypto';

import { SignJWT, jwtVerify, type JWTPayload } from 'jose';

import type { AccessTokenMinter, UserId } from '../ports.ts';

export const ACCESS_TTL_MS = 15 * 60 * 1000;

const ALG = 'HS256';
const ISSUER = 'earshot/identity';
const AUDIENCE = 'earshot/api';

export function makeAccessTokenMinter(secret: string, ttlMs = ACCESS_TTL_MS): AccessTokenMinter {
  if (secret.length < 32) {
    // A short secret makes HS256 brute-forceable offline, and the failure is
    // silent: everything works until someone forges a token.
    throw new Error('the access-token secret must be at least 32 characters');
  }
  const key = new TextEncoder().encode(secret);

  return {
    async mint(userId: UserId, now: Date) {
      const expiresAt = new Date(now.getTime() + ttlMs);
      const token = await new SignJWT({})
        .setProtectedHeader({ alg: ALG })
        // A unique id per token. Without it the claims are sub, iss, aud and
        // two timestamps in whole seconds -- so two tokens minted for one
        // user inside the same second are byte-identical. Found by running
        // the real thing: a refresh immediately after registering handed back
        // the token it was supposed to replace.
        //
        // It matters beyond tidiness: an access-token denylist, and any log
        // that wants to tell two issuances apart, needs something to key on.
        .setJti(randomUUID())
        .setSubject(userId)
        .setIssuer(ISSUER)
        .setAudience(AUDIENCE)
        .setIssuedAt(Math.floor(now.getTime() / 1000))
        .setExpirationTime(Math.floor(expiresAt.getTime() / 1000))
        .sign(key);
      return { token, expiresAt };
    },

    async verify(token: string, now: Date) {
      const { payload } = await jwtVerify(token, key, {
        algorithms: [ALG],
        issuer: ISSUER,
        audience: AUDIENCE,
        // jose reads the clock itself; handing it ours keeps expiry testable
        // at an exact instant rather than with sleeps.
        currentDate: now,
      });
      const sub = (payload as JWTPayload).sub;
      if (typeof sub !== 'string' || sub.length === 0) {
        throw new Error('access token has no subject');
      }
      return { userId: sub };
    },
  };
}
