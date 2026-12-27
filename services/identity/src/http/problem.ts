/**
 * Domain errors -> RFC 9457 problem details.
 *
 * This mapping is the whole reason the domain throws typed errors instead of
 * returning strings. It lives at the edge, in one table, so nothing deeper
 * than this file knows that HTTP status codes exist — and so the set of codes
 * a client can meet is something you can read rather than grep for.
 *
 * The `code` values are the ones in `packages/contracts`. They are machine
 * stable; `title` and `detail` are for people and may be reworded.
 */
import {
  EmailAlreadyRegistered,
  InvalidCredentials,
  InvalidDisplayName,
  InvalidEmail,
  RefreshTokenExpired,
  RefreshTokenInvalid,
  RefreshTokenReused,
  WeakPassword,
} from '../domain/errors.ts';

export type ProblemCode =
  | 'email_taken'
  | 'invalid_credentials'
  | 'session_expired'
  | 'refresh_reused'
  | 'not_found'
  | 'forbidden'
  | 'validation_failed'
  | 'rate_limited';

export type Problem = {
  type: string;
  title: string;
  status: number;
  code: ProblemCode;
  detail?: string;
};

export function problem(status: number, code: ProblemCode, title: string, detail?: string): Problem {
  return {
    type: `https://earshot.app/problems/${code.replace(/_/g, '-')}`,
    title,
    status,
    code,
    ...(detail === undefined ? {} : { detail }),
  };
}

/** Returns null for anything that is not a domain error — those are bugs, not answers. */
export function problemFor(err: unknown): Problem | null {
  if (err instanceof EmailAlreadyRegistered) {
    return problem(409, 'email_taken', 'That email is already registered');
  }
  if (err instanceof InvalidCredentials) {
    // Deliberately the same answer for a wrong password, an unknown address
    // and a malformed one. Telling them apart says whether an address has an
    // account here, which is exactly what sign-in must not reveal.
    return problem(401, 'invalid_credentials', 'Wrong email or password');
  }
  if (
    err instanceof InvalidEmail ||
    err instanceof WeakPassword ||
    err instanceof InvalidDisplayName
  ) {
    return problem(422, 'validation_failed', 'That will not do', err.message);
  }
  if (err instanceof RefreshTokenReused) {
    // The family is already revoked by the time this is built. Saying so is
    // not a leak: whoever is holding this token has lost it either way, and
    // the real owner needs to know their session ended for a reason.
    return problem(
      401,
      'refresh_reused',
      'This session was ended for safety',
      'A refresh token was presented twice, which means a copy of it exists somewhere else.'
    );
  }
  if (err instanceof RefreshTokenInvalid || err instanceof RefreshTokenExpired) {
    return problem(401, 'session_expired', 'Please sign in again');
  }
  return null;
}
