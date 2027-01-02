/**
 * The application layer: one function per thing a user can do.
 *
 * These hold WORKFLOW, not rules. "Only a non-expired, unspent token may be
 * rotated" is a rule and lives in `domain/session.ts`. "Look it up, ask the
 * domain, revoke on reuse, otherwise rotate" is workflow and lives here.
 */
import { DisplayName } from '../domain/display-name.ts';
import { Email } from '../domain/email.ts';
import { Password } from '../domain/password.ts';
import {
  EmailAlreadyRegistered,
  InvalidCredentials,
  RefreshTokenReused,
} from '../domain/errors.ts';
import { decideRotation, refreshExpiryFrom } from '../domain/session.ts';
import type {
  AccessTokenMinter,
  Clock,
  PasswordHasher,
  RefreshTokenMinter,
  SessionRepository,
  User,
  UserRepository,
} from '../ports.ts';

export type Deps = {
  users: UserRepository;
  sessions: SessionRepository;
  hasher: PasswordHasher;
  tokens: RefreshTokenMinter;
  access: AccessTokenMinter;
  clock: Clock;
};

export type IssuedSession = {
  user: User;
  sessionId: string;
  /** Returned to the client exactly once. Never stored, never logged. */
  refreshToken: string;
  refreshExpiresAt: Date;
  /** Fifteen minutes. Held in memory by the client, never in storage. */
  accessToken: string;
  accessExpiresAt: Date;
};

/* ── register ─────────────────────────────────────────────────────────── */

export async function registerUser(
  deps: Deps,
  input: {
    email: string;
    password: string;
    displayName?: string | undefined;
    userAgent?: string | null;
  }
): Promise<IssuedSession> {
  const email = Email.parse(input.email);
  const password = Password.parse(input.password);
  const displayName =
    input.displayName === undefined ? null : DisplayName.parse(input.displayName);

  const passwordHash = await deps.hasher.hash(password.expose());

  // No "does this email exist?" check first. That would be a race: two
  // concurrent registrations could both pass it. The unique index is the
  // authority, and the repository turns its violation into this error.
  const user = await deps.users.insert({ email, passwordHash, displayName });

  return openSession(deps, user, input.userAgent ?? null);
}

/* ── sign in ──────────────────────────────────────────────────────────── */

export async function signIn(
  deps: Deps,
  input: { email: string; password: string; userAgent?: string | null }
): Promise<IssuedSession> {
  const email = Email.tryParse(input.email);

  // A malformed address and an unknown one must be indistinguishable, and so
  // must a wrong password. Anything else is an account-enumeration oracle.
  const user = email === null ? null : await deps.users.findByEmail(email);

  if (user === null) {
    // Hash anyway. Returning early on an unknown address makes the response
    // measurably faster than a wrong password, which leaks exactly what the
    // uniform error message is there to hide.
    await deps.hasher.hash(input.password);
    throw new InvalidCredentials();
  }

  const ok = await deps.hasher.verify(user.passwordHash, input.password);
  if (!ok) throw new InvalidCredentials();

  return openSession(deps, user, input.userAgent ?? null);
}

/* ── refresh ──────────────────────────────────────────────────────────── */

const MOST_AT_ONCE = 10;

export async function refreshSession(
  deps: Deps,
  input: { refreshToken: string }
): Promise<{
  sessionId: string;
  refreshToken: string;
  refreshExpiresAt: Date;
  userId: string;
  accessToken: string;
  accessExpiresAt: Date;
}> {
  const now = deps.clock.now();
  const presentedHash = deps.tokens.hashOf(input.refreshToken);
  const next = deps.tokens.mint();
  const expiresAt = refreshExpiryFrom(now);

  for (let tries = 0; ; tries++) {
    const outcome = decideRotation(await deps.sessions.findTokenByHash(presentedHash), now);

    // As many at once with one token are not tabs of one browser.
    if (outcome.kind === 'reuse-detected' || tries === MOST_AT_ONCE) {
      // Revoke first, then refuse. If this threw before revoking, a thief could
      // keep replaying the same leaked token against an intact family.
      const session = outcome.kind === 'rotate' ? outcome.sessionId : outcome.revokeSession;
      await deps.sessions.revokeSession(session, now);
      throw new RefreshTokenReused(session);
    }

    const rotated = await deps.sessions.rotate({
      spendTokenId: outcome.spend,
      nextTokenHash: next.hash,
      at: now,
      expiresAt,
    });
    // Another request with this token was between our read and our write. What
    // that makes of this one is for the rule to say, and not for the race.
    if (rotated === null) continue;

    const access = await deps.access.mint(rotated.userId, now);
    return {
      sessionId: outcome.sessionId,
      refreshToken: next.value,
      refreshExpiresAt: expiresAt,
      userId: rotated.userId,
      accessToken: access.token,
      accessExpiresAt: access.expiresAt,
    };
  }
}

/* ── sign out ─────────────────────────────────────────────────────────── */

export async function signOut(deps: Deps, input: { refreshToken: string }): Promise<void> {
  const stored = await deps.sessions.findTokenByHash(deps.tokens.hashOf(input.refreshToken));
  if (stored === null) return; // already gone; signing out twice is not an error
  await deps.sessions.revokeSession(stored.sessionId, deps.clock.now());
}

/* ── names ────────────────────────────────────────────────────────────── */

export async function renameUser(
  deps: Deps,
  input: { userId: string; displayName: string }
): Promise<User | null> {
  return deps.users.rename(input.userId, DisplayName.parse(input.displayName), deps.clock.now());
}

/* ── shared ───────────────────────────────────────────────────────────── */

async function openSession(deps: Deps, user: User, userAgent: string | null): Promise<IssuedSession> {
  const now = deps.clock.now();
  const token = deps.tokens.mint();
  const expiresAt = refreshExpiryFrom(now);

  const { sessionId } = await deps.sessions.open({
    userId: user.id,
    tokenHash: token.hash,
    issuedAt: now,
    expiresAt,
    userAgent,
  });

  const access = await deps.access.mint(user.id, now);

  return {
    user,
    sessionId,
    refreshToken: token.value,
    refreshExpiresAt: expiresAt,
    accessToken: access.token,
    accessExpiresAt: access.expiresAt,
  };
}

export { EmailAlreadyRegistered };
