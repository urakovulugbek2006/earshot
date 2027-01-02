/**
 * The BFF: the only HTTP surface a browser reaches.
 *
 * Three jobs, and none of them is deciding anything:
 *
 *   1. **Hold the session.** The refresh token goes into an httpOnly cookie
 *      here and is never returned in a body. Page JavaScript cannot read it,
 *      so an XSS does not become a stolen session.
 *   2. **Forward an identity, never a permission.** It passes "this is user
 *      7" inward. Whether user 7 may delete playlist 3 is decided by the
 *      service that owns playlists — see the confused-deputy note in
 *      docs/09-threat-model.md.
 *   3. **Put together what two services know halves of**, which is so far the
 *      library and the catalogue (./library.ts, ADR-0026).
 *
 * Request and response shapes are the ones in packages/contracts.
 */
import cookie from '@fastify/cookie';
import Fastify, { type FastifyError, type FastifyInstance, type FastifyReply, type FastifyRequest } from 'fastify';

import type { Verifier } from './access-token.ts';
import type { AnalyticsClient } from './analytics-client.ts';
import type { CatalogClient, CatalogFound, SearchQuery, Track, TrackPage } from './catalog-client.ts';
import type { Answer, IdentityClient, IssuedSession } from './identity-client.ts';
import { registerLibrary } from './library.ts';
import * as limits from './limits.ts';
import { registerPlayback } from './playback.ts';
import type { PlaybackClient } from './playback-client.ts';
import type { LibraryClient, SocialClient } from './social-client.ts';
import { registerUploads } from './uploads.ts';
import { makeJoin } from './with-tracks.ts';

export const REFRESH_COOKIE = 'earshot_refresh';

declare module 'fastify' {
  interface FastifyRequest {
    /** Set by requireSession, read by the room handlers. */
    earshotUser?: string;
    /** Who the token says it is, or null. Read once, before anything else. */
    claim: { userId: string } | null;
  }
}

/** Scoped to the one path that uses it, so it is not sent with every request. */
const COOKIE_PATH = '/api/v1/auth';

export type BffDeps = {
  identity: IdentityClient;
  catalog: CatalogClient;
  social: SocialClient;
  library: LibraryClient;
  playback: PlaybackClient;
  analytics: AnalyticsClient;
  verifyAccessToken: Verifier;
  /** False in development, where there is no TLS to be Secure about. */
  secureCookies: boolean;
  limiter: limits.Limiter;
  /**
   * Whose word to take for where a request is from: the proxy's addresses. With
   * none, the other end of the connection is the client (docs/09, boundary 2).
   */
  trustProxy?: string | undefined;
};

const credentials = {
  type: 'object',
  required: ['email', 'password'],
  additionalProperties: false,
  properties: {
    email: { type: 'string', minLength: 3, maxLength: 254 },
    password: { type: 'string', minLength: 1, maxLength: 256 },
  },
} as const;

// Bounded here, judged by identity: the rule for a name is its rule.
const displayName = { type: 'string', maxLength: 200 } as const;

const registration = {
  ...credentials,
  properties: { ...credentials.properties, displayName },
} as const;

const problem = (status: number, code: string, title: string) => ({
  type: `https://earshot.app/problems/${code.replace(/_/g, '-')}`,
  title,
  status,
  code,
});

export function makeApp(deps: BffDeps): FastifyInstance {
  const app = Fastify({
    logger: false,
    ajv: { customOptions: { removeAdditional: false } },
    trustProxy: deps.trustProxy ?? false,
  });

  app.register(cookie);

  app.setErrorHandler<FastifyError>((err, _req, reply) => {
    if (err.validation) {
      return send(reply, 422, problem(422, 'validation_failed', 'That will not do'));
    }
    // Fastify's own, for what it cannot read: not JSON, too long, of no known type.
    if (err.statusCode !== undefined && err.statusCode >= 400 && err.statusCode < 500) {
      return send(reply, err.statusCode, problem(err.statusCode, 'validation_failed', 'That will not do'));
    }
    return send(reply, 500, problem(500, 'internal', 'Something went wrong'));
  });

  app.setNotFoundHandler((_req, reply) =>
    send(reply, 404, problem(404, 'not_found', 'No such route'))
  );

  app.addHook('onSend', async (_req, reply) => {
    // Nobody is to guess that an answer is a page, or keep one: half of them are
    // about whoever asked.
    reply.header('x-content-type-options', 'nosniff').header('cache-control', 'no-store');
  });

  /** Answers 429 if that is too much, and says whether it did. */
  const tooMuch = async (reply: FastifyReply, buckets: readonly limits.Bucket[]): Promise<boolean> => {
    const wait = await deps.limiter.take(buckets);
    if (wait === 0) return false;
    reply.header('retry-after', String(Math.ceil(wait / 1000)));
    send(reply, 429, problem(429, 'rate_limited', 'Too much at once. Wait a moment.'));
    return true;
  };

  // Of everybody together and not of each route, and before anything is read:
  // an account is counted wherever it is, and an address only for whoever does
  // not say who they are, or a town behind one would be one listener.
  let told = false;
  app.decorateRequest('claim', null);
  app.addHook('onRequest', async (req, reply) => {
    if (req.url === '/api/v1/health') return;
    if (!told && req.headers['x-forwarded-for'] !== undefined && req.ips === undefined) {
      told = true;
      console.warn('bff: there is a proxy in front, and without TRUST_PROXY everybody behind it is one address');
    }
    req.claim = await identify(req, deps);
    const who = req.claim;
    const all = who ? limits.anything.account(who.userId) : limits.anything.address(req.ip);
    if (await tooMuch(reply, [all])) return reply;
  });

  /** For what costs more than most. Goes after whatever finds out who it is. */
  const only = (of: (who: string) => limits.Bucket) => async (req: FastifyRequest, reply: FastifyReply) => {
    if (await tooMuch(reply, [of(req.claim?.userId ?? limits.networkOf(req.ip))])) return reply;
  };

  app.get('/api/v1/health', async () => ({ ok: true }));

  /**
   * `preValidation`, not the handler: the session is checked *before* the
   * body schema, so an anonymous caller gets 401 and learns nothing about
   * our schemas. Fastify validates before the handler runs, so doing this
   * inside the handler would answer 422 to a stranger with a bad body.
   */
  const requireSession = async (req: FastifyRequest, reply: FastifyReply) => {
    if (req.claim === null) {
      return send(reply, 401, problem(401, 'session_expired', 'Please sign in again'));
    }
    req.earshotUser = req.claim.userId;
  };

  const forward = async (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => {
    // preValidation has already run and refused anyone without a session.
    const answer = await then(req.earshotUser as string);
    if (!answer.ok) return passThrough(reply, answer);
    if (answer.status === 204) return reply.code(204).send();
    return reply.code(answer.status).send(answer.body);
  };

  /* ── auth ──────────────────────────────────────────────────────────── */

  const open = async (
    reply: FastifyReply,
    answer: Answer<IssuedSession>,
    status: number
  ): Promise<FastifyReply> => {
    if (!answer.ok) return passThrough(reply, answer);

    const { user, accessToken, accessExpiresAt, refreshToken, refreshExpiresAt } = answer.body;
    reply.setCookie(REFRESH_COOKIE, refreshToken, {
      httpOnly: true,
      secure: deps.secureCookies,
      sameSite: 'strict',
      path: COOKIE_PATH,
      expires: new Date(refreshExpiresAt),
    });
    // Note what is NOT here: refreshToken. It exists in the cookie and
    // nowhere a script can reach.
    return reply.code(status).send({ user, accessToken, expiresAt: accessExpiresAt });
  };

  app.post('/api/v1/auth/register', { schema: { body: registration } }, async (req, reply) => {
    const body = req.body as { email: string; password: string; displayName?: string };
    if (await tooMuch(reply, [limits.newAccounts(req.ip)])) return reply;
    return open(reply, await deps.identity.register({ ...body, userAgent: ua(req) }), 201);
  });

  app.post('/api/v1/auth/login', { schema: { body: credentials } }, async (req, reply) => {
    const { email, password } = req.body as { email: string; password: string };
    // Taken before the password is looked at, or a hundred at once would all be.
    const guesses = limits.guesses(req.ip, email);
    if (await tooMuch(reply, guesses)) return reply;
    const answer = await deps.identity.login({ email, password, userAgent: ua(req) });
    if (answer.ok) await deps.limiter.giveBack(guesses);
    return open(reply, answer, 200);
  });

  app.post('/api/v1/auth/refresh', async (req, reply) => {
    const token = req.cookies[REFRESH_COOKIE];
    if (!token) {
      return send(reply, 401, problem(401, 'session_expired', 'Please sign in again'));
    }
    const answer = await deps.identity.refresh(token);
    if (!answer.ok) {
      // The session is over however it ended, so the cookie goes. Leaving a
      // dead one behind means the browser keeps presenting it and the client
      // keeps seeing 401 without understanding why. Identity having a bad moment
      // is not the end of anybody's session.
      if (answer.status === 401) reply.clearCookie(REFRESH_COOKIE, { path: COOKIE_PATH });
      return passThrough(reply, answer);
    }
    return open(reply, answer, 200);
  });

  app.post('/api/v1/auth/logout', async (req, reply) => {
    const token = req.cookies[REFRESH_COOKIE];
    if (token) await deps.identity.logout(token);
    reply.clearCookie(REFRESH_COOKIE, { path: COOKIE_PATH });
    // Signing out twice is not an error, and neither is signing out when you
    // were never signed in.
    return reply.code(204).send();
  });

  app.get('/api/v1/me', async (req, reply) => {
    const { claim } = req;
    if (claim === null) {
      return send(reply, 401, problem(401, 'session_expired', 'Please sign in again'));
    }
    const answer = await deps.identity.user(claim.userId);
    if (!answer.ok) return passThrough(reply, answer);
    return answer.body;
  });

  app.patch(
    '/api/v1/me',
    {
      preValidation: requireSession,
      schema: {
        body: {
          type: 'object',
          required: ['displayName'],
          additionalProperties: false,
          properties: { displayName },
        },
      },
    },
    async (req, reply) => {
      const { displayName: name } = req.body as { displayName: string };
      return forward(req, reply, (userId) => deps.identity.rename(userId, name));
    }
  );

  // Any signed-in listener may ask about any id. The ids are random, so the
  // only ones anybody holds are of people they have shared a room with, and
  // the answer is a name those people chose to be seen under.
  app.get(
    '/api/v1/users',
    {
      preValidation: requireSession,
      schema: {
        querystring: {
          type: 'object',
          required: ['ids'],
          additionalProperties: false,
          properties: { ids: { type: 'string', minLength: 36, maxLength: 3699 } },
        },
      },
    },
    async (req, reply) => {
      const { ids } = req.query as { ids: string };
      return forward(req, reply, () => deps.identity.people(ids));
    }
  );

  /* ── catalogue ─────────────────────────────────────────────────────── */

  /**
   * Browsing is open; playing is not.
   *
   * Anyone may see what is in the catalogue — that is a shop window, and
   * requiring an account to look at one is how an app gets no users. A
   * playback ticket is different: it is bandwidth, and bandwidth is a bill.
   * The contract says the same thing (`401` on the ticket, not on the
   * listing).
   *
   * Whoever does say who they are is told which of the tracks they like. A
   * token that is no good is refused rather than ignored: ignoring it would
   * show somebody whose token had just expired that they like nothing.
   */
  const whoIfAnyone = async (req: FastifyRequest, reply: FastifyReply) => {
    if (req.headers.authorization !== undefined) return requireSession(req, reply);
  };

  const markLiked = async (req: FastifyRequest, tracks: Track[]): Promise<Track[]> => {
    if (req.earshotUser === undefined || tracks.length === 0) return tracks;
    // The catalogue does not go down with the library: without an answer the
    // tracks go out saying nothing about it.
    const answer = await deps.library
      .likedAmong(req.earshotUser, tracks.map((t) => t.id))
      .catch(() => null);
    if (!answer?.ok) return tracks;
    const liked = new Set(answer.body.trackIds);
    return tracks.map((t) => ({ ...t, liked: liked.has(t.id) }));
  };

  /** Where people come to see whose tracks they are, and so not in every list. */
  const markPlayed = async (tracks: Track[]): Promise<Track[]> => {
    if (tracks.length === 0) return tracks;
    const answer = await deps.analytics.plays(tracks.map((t) => t.id)).catch(() => null);
    // As with likes. Saying none would be saying something.
    if (!answer?.ok) return tracks;
    const { plays } = answer.body;
    return tracks.map((t) => ({ ...t, plays: plays[t.id] ?? 0 }));
  };
  const markBoth = async (req: FastifyRequest, tracks: Track[]): Promise<Track[]> => {
    const [liked, played] = await Promise.all([markLiked(req, tracks), markPlayed(tracks)]);
    return liked.map((t, i) => ({ ...played[i], ...t }));
  };

  type AskForPage<P> = (
    req: FastifyRequest,
    page: { cursor?: string; limit?: number; genre?: string }
  ) => Promise<Answer<P>>;
  const genre = { type: 'string', format: 'uuid' };
  const aPageAtATime = <P extends object>(path: string, ask: AskForPage<P>, more = {}) =>
    app.get(
      path,
      {
        preValidation: whoIfAnyone,
        schema: {
          querystring: {
            type: 'object',
            additionalProperties: false,
            properties: {
              cursor: { type: 'string', maxLength: 200 },
              limit: { type: 'integer', minimum: 1, maximum: 100 },
              ...more,
            },
          },
        },
      },
      async (req, reply) => {
        const answer = await ask(req, { ...(req.query as Parameters<typeof ask>[1]) });
        return answer.ok ? answer.body : passThrough(reply, answer);
      }
    );
  const tracksAPageAtATime = (path: string, ask: AskForPage<TrackPage>, mark = markLiked, more = {}) =>
    aPageAtATime(
      path,
      async (req, page) => {
        const answer = await ask(req, page);
        if (!answer.ok) return answer;
        const items = await mark(req, answer.body.items);
        return { ...answer, body: { ...answer.body, items } };
      },
      more
    );

  tracksAPageAtATime('/api/v1/tracks', (_, page) => deps.catalog.listTracks(page), markLiked, { genre });
  app.get('/api/v1/genres', async (_, reply) => {
    const answer = await deps.catalog.genres();
    return answer.ok ? answer.body : passThrough(reply, answer);
  });
  tracksAPageAtATime(
    '/api/v1/artists/:artistId/tracks',
    (req, page) => deps.catalog.artistTracks((req.params as { artistId: string }).artistId, page),
    markBoth
  );

  aPageAtATime('/api/v1/artists/:artistId/albums', (req, page) =>
    deps.catalog.artistAlbums((req.params as { artistId: string }).artistId, page)
  );

  app.get('/api/v1/albums/:albumId', { preValidation: whoIfAnyone }, async (req, reply) => {
    const album = await deps.catalog.album((req.params as { albumId: string }).albumId);
    if (!album.ok) return passThrough(reply, album);
    return { ...album.body, tracks: await markBoth(req, album.body.tracks) };
  });

  app.get('/api/v1/artists/:artistId', { preValidation: whoIfAnyone }, async (req, reply) => {
    const { artistId } = req.params as { artistId: string };
    const userId = req.earshotUser;
    const [artist, followed] = await Promise.all([
      deps.catalog.artist(artistId),
      // As with likes: no answer, and nothing is said about it.
      userId === undefined ? null : deps.library.followedAmong(userId, [artistId]).catch(() => null),
    ]);
    if (!artist.ok) return passThrough(reply, artist);
    return {
      ...artist.body,
      ...(followed?.ok ? { followed: followed.body.artistIds.includes(artist.body.id) } : {}),
    };
  });

  app.get(
    '/api/v1/search',
    {
      preValidation: [whoIfAnyone, only(limits.searches)],
      schema: {
        querystring: {
          type: 'object',
          required: ['q'],
          additionalProperties: false,
          properties: {
            q: { type: 'string', minLength: 1, maxLength: 200 },
            kind: { type: 'string', enum: ['track', 'artist', 'album', 'playlist'] },
            genre,
            limit: { type: 'integer', minimum: 1, maximum: 100 },
          },
        },
      },
    },
    async (req, reply) => {
      const query = req.query as SearchQuery;
      const nothing: Answer<CatalogFound> = {
        ok: true,
        status: 200,
        body: { tracks: [], artists: [], albums: [] },
      };
      // A playlist is of no genre, so none of them is what was asked for.
      const wantsPlaylists =
        query.genre === undefined && (query.kind === undefined || query.kind === 'playlist');
      const [found, playlists] = await Promise.all([
        query.kind === 'playlist' ? nothing : deps.catalog.search(query),
        // Left out, and not empty, when there is no telling: an empty list
        // says that it was looked for and is not there.
        req.earshotUser === undefined || !wantsPlaylists
          ? null
          : deps.library.searchPlaylists(req.earshotUser, query.q, query.limit).catch(() => null),
      ]);
      if (!found.ok) return passThrough(reply, found);
      return {
        ...found.body,
        tracks: await markLiked(req, found.body.tracks),
        ...(playlists?.ok ? { playlists: playlists.body.items } : {}),
      };
    }
  );

  app.get('/api/v1/tracks/:trackId', { preValidation: whoIfAnyone }, async (req, reply) => {
    const { trackId } = req.params as { trackId: string };
    const answer = await deps.catalog.track(trackId);
    if (!answer.ok) return passThrough(reply, answer);
    return (await markLiked(req, [answer.body]))[0];
  });

  const mayPlay = { preValidation: [requireSession, only(limits.tickets)] };
  app.get('/api/v1/tracks/:trackId/playback', mayPlay, async (req, reply) => {
    const { trackId } = req.params as { trackId: string };
    const answer = await deps.catalog.playback(trackId);
    if (!answer.ok) return passThrough(reply, answer);
    // Handed straight through. The ticket is already the contract's shape,
    // and a BFF that rewrites a URL is a BFF that can break one.
    return answer.body;
  });

  const join = makeJoin(deps.catalog, markLiked);
  registerLibrary(app, {
    library: deps.library,
    catalog: deps.catalog,
    join,
    requireSession,
    forward,
  });
  registerUploads(app, { catalog: deps.catalog, requireSession, forward, only });
  registerPlayback(app, { playback: deps.playback, join, requireSession, forward });

  /* ── rooms ─────────────────────────────────────────────────────────── */

  /**
   * Every route here needs a session, and none of them decides anything.
   * The BFF says "this is user 7"; social-svc decides whether user 7 may
   * open, close or enter a room — including whether to hand back a socket
   * ticket, which is the one credential the browser gets for the
   * connection the BFF is not on (ADR-0022).
   */
  app.post(
    '/api/v1/rooms',
    {
      preValidation: [requireSession, only(limits.newRooms)],
      schema: {
        body: {
          type: 'object',
          required: ['name'],
          additionalProperties: false,
          properties: {
            name: { type: 'string', minLength: 1, maxLength: 80 },
            queuePermission: { type: 'string', enum: ['host_only', 'open'] },
          },
        },
      },
    },
    async (req, reply) => {
      const { name, queuePermission } = req.body as {
        name: string;
        queuePermission?: 'host_only' | 'open';
      };
      return forward(req, reply, (userId) =>
        deps.social.createRoom({
          userId,
          name,
          ...(queuePermission === undefined ? {} : { queuePermission }),
        })
      );
    }
  );

  app.get('/api/v1/rooms/:roomId', { preValidation: requireSession }, async (req, reply) => {
    const { roomId } = req.params as { roomId: string };
    return forward(req, reply, (userId) => deps.social.room({ userId, roomId }));
  });

  app.delete('/api/v1/rooms/:roomId', { preValidation: requireSession }, async (req, reply) => {
    const { roomId } = req.params as { roomId: string };
    return forward(req, reply, (userId) => deps.social.closeRoom({ userId, roomId }));
  });

  app.post(
    '/api/v1/rooms/:roomId/invite-code',
    { preValidation: requireSession },
    async (req, reply) => {
    const { roomId } = req.params as { roomId: string };
      return forward(req, reply, (userId) => deps.social.rotateInviteCode({ userId, roomId }));
    }
  );

  app.get('/api/v1/rooms/:roomId/removed', { preValidation: requireSession }, async (req, reply) => {
    const { roomId } = req.params as { roomId: string };
    return forward(req, reply, (userId) => deps.social.removedPeople({ userId, roomId }));
  });

  app.put(
    '/api/v1/rooms/:roomId/removed/:personId',
    { preValidation: requireSession },
    async (req, reply) => {
      const target = req.params as { roomId: string; personId: string };
      return forward(req, reply, (userId) => deps.social.removePerson({ userId, ...target }));
    }
  );

  app.delete(
    '/api/v1/rooms/:roomId/removed/:personId',
    { preValidation: requireSession },
    async (req, reply) => {
      const target = req.params as { roomId: string; personId: string };
      return forward(req, reply, (userId) => deps.social.readmitPerson({ userId, ...target }));
    }
  );

  app.post(
    '/api/v1/rooms/join',
    {
      preValidation: requireSession,
      schema: {
        body: {
          type: 'object',
          minProperties: 1,
          additionalProperties: false,
          properties: {
            inviteCode: { type: 'string', minLength: 16, maxLength: 64 },
            roomId: { type: 'string', minLength: 36, maxLength: 36 },
          },
        },
      },
    },
    async (req, reply) => {
      const { inviteCode, roomId } = req.body as { inviteCode?: string; roomId?: string };
      return forward(req, reply, (userId) =>
        deps.social.join({
          userId,
          ...(inviteCode === undefined ? {} : { inviteCode }),
          ...(roomId === undefined ? {} : { roomId }),
        })
      );
    }
  );

  return app;
}

/* ── helpers ──────────────────────────────────────────────────────────── */

function ua(req: FastifyRequest): string | null {
  const value = req.headers['user-agent'];
  return typeof value === 'string' ? value.slice(0, 500) : null;
}

/** Verifies the bearer token locally. No round trip: that is the point of a JWT. */
async function identify(req: FastifyRequest, deps: BffDeps): Promise<{ userId: string } | null> {
  const header = req.headers.authorization;
  if (typeof header !== 'string' || !header.startsWith('Bearer ')) return null;
  try {
    return await deps.verifyAccessToken(header.slice(7));
  } catch {
    // Expired, tampered with, or signed by someone else — all the same answer
    // to the client, and none of them worth distinguishing out loud.
    return null;
  }
}

function send(reply: FastifyReply, status: number, body: unknown): FastifyReply {
  return reply.code(status).type('application/problem+json').send(body);
}

/**
 * Hands an inner service's problem body to the client unchanged.
 *
 * Safe only because identity's problems are already written for a client:
 * they carry a stable `code` and no internals. A service whose errors said
 * more than that would need translating here instead.
 */
function passThrough(reply: FastifyReply, answer: { status: number; problem: unknown }): FastifyReply {
  const body = answer.problem ?? problem(answer.status, 'internal', 'Something went wrong');
  return send(reply, answer.status, body);
}
