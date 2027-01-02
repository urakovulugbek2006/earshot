/**
 * Compile-time assertions about the generated types.
 *
 * These never run. If `pnpm typecheck` passes, the description says what we
 * think it says; if someone loosens the spec, this file stops compiling and
 * the pull request goes red before the frontend has been written against the
 * old shape.
 */
import type { components, operations } from '../dist/bff.d.ts';

type Schemas = components['schemas'];

/** Fails to compile unless A and B are exactly the same type. */
type Exact<A, B> = [A] extends [B] ? ([B] extends [A] ? true : false) : false;
const assertExact = <T extends true>(_: T): void => {};

/* The claim the description makes about nullability. The column is nullable,
   the contract is not, because no unpublished track is ever returned. */
assertExact<Exact<Schemas['Track']['durationMs'], number>>(true);

/* A track always has an album: a single is an album of one (Q2). */
assertExact<Exact<Schemas['Track']['album'], Schemas['Album']>>(true);

/* These genuinely can be absent, and the UI has to handle it. */
assertExact<Exact<Schemas['Artist']['bio'], string | null | undefined>>(true);
assertExact<Exact<Schemas['Playlist']['description'], string | null | undefined>>(true);

/* A withdrawn track keeps its place in a playlist, with nothing to show for it. */
assertExact<Exact<Schemas['PlaylistItem']['track'], Schemas['Track'] | null>>(true);

assertExact<Exact<Schemas['QueueItem']['track'], Schemas['Track'] | null>>(true);

/* The error code is a closed set, so a switch over it can be exhaustive. */
type Code = Schemas['Problem']['code'];
const describeFailure = (code: Code): string => {
  switch (code) {
    case 'not_published': return 'still being processed';
    case 'already_sent': return 'all of it is here already';
    case 'email_taken': return 'that address already has an account';
    case 'invalid_credentials': return 'wrong email or password';
    case 'session_expired': return 'signed out — sign in again';
    case 'refresh_reused': return 'this session was revoked for safety';
    case 'not_found': return 'not here';
    case 'forbidden': return 'not yours';
    case 'validation_failed': return 'check the form';
    case 'rate_limited': return 'too many tries — wait a moment';
    case 'track_unavailable': return 'this track is no longer available';
    case 'room_closed': return 'the host closed this room';
    case 'search_unavailable': return 'search is not answering';
    case 'playing_elsewhere': return 'playing on another device';
    // No default. Adding a code to the spec breaks this line, which is the
    // point: a new failure mode should force someone to write its wording.
  }
};
void describeFailure;

/* The room ticket carries a socket, because everything live happens there. */
assertExact<Exact<Schemas['RoomTicket']['socketUrl'], string>>(true);

/* A sign-in response must be able to produce a bearer token for later calls. */
type LoginBody =
  operations['login']['responses']['200']['content']['application/json'];
const authorize = (session: LoginBody): Record<string, string> => ({
  authorization: `Bearer ${session.accessToken}`,
});
void authorize;
