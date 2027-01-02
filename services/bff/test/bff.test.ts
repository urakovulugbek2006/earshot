/**
 * The BFF against the real identity service, in one process.
 *
 * The `IdentityClient` port is backed here by identity-svc's own Fastify
 * `inject()`, so these tests exercise real registration, real argon2, real
 * refresh-token rotation and a real database — with no socket, no port and
 * nothing to tear down. A stubbed identity would have agreed with whatever
 * this file expected, which is the opposite of useful.
 */
import { PGlite } from '@electric-sql/pglite';
import assert from 'node:assert/strict';
import { after, before, beforeEach, describe, it } from 'node:test';
import type { FastifyInstance } from 'fastify';

import { migrate } from '@earshot/migrate';
import {
  argon2Hasher,
  makeAccessTokenMinter,
  makeApp as makeIdentityApp,
  makeSessionRepository,
  makeUserRepository,
  refreshTokenMinter,
  systemClock,
  type Sql,
} from '@earshot/identity';

import { makeVerifier } from '../src/access-token.ts';
import { makeApp, REFRESH_COOKIE } from '../src/app.ts';
import type { AnalyticsClient } from '../src/analytics-client.ts';
import { localLimiter } from '../src/limits.ts';
import type { CatalogClient, PlaybackTicket, Track, TrackPage } from '../src/catalog-client.ts';
import type { Answer, IdentityClient } from '../src/identity-client.ts';
import type { PlaybackClient } from '../src/playback-client.ts';
import type { LibraryClient, Room, RoomTicket, SocialClient } from '../src/social-client.ts';

const MIGRATIONS = new URL('../../identity/migrations', import.meta.url).pathname;
const SECRET = 'test-secret-at-least-32-chars-long';
const PASSWORD = 'correct horse battery';

let db: PGlite;
let identity: FastifyInstance;
let app: FastifyInstance;
let unique = 0;
const anEmail = () => `bff-${Date.now()}-${++unique}@example.com`;

/** The port, wired to the real service instead of the network. */
function injectingClient(svc: FastifyInstance): IdentityClient {
  const call = async <T>(
    url: string,
    payload?: object,
    method: 'POST' | 'PATCH' = 'POST'
  ): Promise<Answer<T>> => {
    // Branching at the call site rather than building a union: `inject` is
    // overloaded, and a union of option objects makes it pick the chainable
    // overload, which has no statusCode on it.
    const res =
      payload === undefined
        ? await svc.inject({ method: 'GET', url })
        : await svc.inject({ method, url, payload });
    if (res.statusCode === 204) return { ok: true, status: 204, body: null as T };
    const body = res.body ? res.json() : null;
    return res.statusCode < 400
      ? { ok: true, status: res.statusCode, body: body as T }
      : { ok: false, status: res.statusCode, problem: body };
  };
  return {
    register: (i) => call('/sessions/register', i),
    login: (i) => call('/sessions/login', i),
    refresh: (t) => call('/sessions/refresh', { refreshToken: t }),
    logout: (t) => call('/sessions/logout', { refreshToken: t }),
    user: (id) => call(`/users/${id}`),
    rename: (id, displayName) => call(`/users/${id}`, { displayName }, 'PATCH'),
    people: (ids) => call(`/users?ids=${encodeURIComponent(ids)}`),
  };
}

/**
 * catalog-svc is Go, so it cannot be injected into this process the way
 * identity is. This fake stands in for it, and it is deliberately dumb: it
 * records what the BFF asked for so these tests can check the forwarding and
 * the gate, and nothing else.
 *
 * What it does NOT prove is that catalog answers this shape. That is proven
 * where it can be — in catalog's own Go tests against real Postgres, and in
 * the browser end-to-end run that plays an actual track.
 */
const aTrack: Track = {
  id: '11111111-1111-4111-8111-111111111111',
  title: 'Qurultoy',
  position: 1,
  durationMs: 9000,
  album: {
    id: '22222222-2222-4222-8222-222222222222',
    title: 'Qurultoy',
    kind: 'single',
    artist: { id: '33333333-3333-4333-8333-333333333333', name: 'Nazira' },
  },
  artists: [{ id: '33333333-3333-4333-8333-333333333333', name: 'Nazira', role: 'primary' }],
};

const anArtist = aTrack.album.artist;

const asked: {
  listTracks: unknown[];
  artistTracks: unknown[];
  artistAlbums: unknown[];
  playback: string[];
  tracksById: number[];
  search: unknown[];
} = {
  listTracks: [],
  artistTracks: [],
  artistAlbums: [],
  playback: [],
  tracksById: [],
  search: [],
};

const withdrawn = '99999999-9999-4999-8999-999999999999';
let catalogIsDown = false;

const folk = { id: '77777777-7777-4777-8777-777777777777', name: 'Folk' };

const fakeCatalog: CatalogClient = {
  // test/uploads.test.ts, which has sockets to send a file over.
  uploads: () => assert.fail('not here'),
  beginUpload: () => assert.fail('not here'),
  sendPart: () => assert.fail('not here'),
  discardUpload: () => assert.fail('not here'),
  editUpload: () => assert.fail('not here'),
  genres: async () =>
    catalogIsDown
      ? { ok: false, status: 503, problem: null }
      : { ok: true, status: 200, body: { items: [folk] } },
  listTracks: async (query) => {
    asked.listTracks.push(query);
    return { ok: true, status: 200, body: { items: [aTrack], nextCursor: null } as TrackPage };
  },
  artist: async (artistId) =>
    artistId === anArtist.id
      ? { ok: true, status: 200, body: anArtist }
      : {
          ok: false,
          status: 404,
          problem: { type: 'x', title: 'No such artist', status: 404, code: 'not_found' },
        },
  artistTracks: async (artistId, query) => {
    asked.artistTracks.push([artistId, query]);
    return { ok: true, status: 200, body: { items: [aTrack], nextCursor: null } };
  },
  artistAlbums: async (artistId, query) => {
    asked.artistAlbums.push([artistId, query]);
    return { ok: true, status: 200, body: { items: [aTrack.album], nextCursor: 'next' } };
  },
  album: async (albumId) =>
    albumId === aTrack.album.id
      ? { ok: true, status: 200, body: { ...aTrack.album, tracks: [aTrack] } }
      : {
          ok: false,
          status: 404,
          problem: { type: 'x', title: 'No such album', status: 404, code: 'not_found' },
        },
  artistsById: async (ids) => {
    if (catalogIsDown) return { ok: false, status: 503, problem: null };
    return { ok: true, status: 200, body: { items: ids.includes(anArtist.id) ? [anArtist] : [] } };
  },
  search: async (query) => {
    asked.search.push(query);
    if (catalogIsDown) return { ok: false, status: 503, problem: null };
    return { ok: true, status: 200, body: { tracks: [aTrack], artists: [], albums: [] } };
  },
  tracksById: async (ids) => {
    if (catalogIsDown) return { ok: false, status: 503, problem: null };
    asked.tracksById.push(ids.length);
    const items = ids.filter((id) => id !== withdrawn).map((id) => ({ ...aTrack, id }));
    return { ok: true, status: 200, body: { items, nextCursor: null } };
  },
  track: async (trackId) =>
    trackId === aTrack.id
      ? { ok: true, status: 200, body: aTrack }
      : {
          ok: false,
          status: 404,
          problem: { type: 'x', title: 'No such track', status: 404, code: 'not_found' },
        },
  playback: async (trackId) => {
    asked.playback.push(trackId);
    return {
      ok: true,
      status: 200,
      body: {
        trackId,
        playlistUrl: 'http://media.test/media/tracks/11/track/128/index.m3u8?exp=1&sig=x',
        expiresAt: '2030-01-01T00:00:00Z',
        renditions: [{ bitrateKbps: 128, segmentSeconds: 4 }],
      } as PlaybackTicket,
    };
  },
};

/**
 * social-svc is Go, so like catalog it cannot be injected here. This fake
 * records who the BFF said was calling, which is the one thing these tests
 * are about: the BFF forwards an identity and decides nothing.
 *
 * Whether social-svc then makes the right decision is tested where it can
 * be -- in its own Go tests, over a real socket.
 */
const aRoom: Room = {
  id: '55555555-5555-4555-8555-555555555555',
  name: 'Friday night',
  hostId: '66666666-6666-4666-8666-666666666666',
  queuePermission: 'host_only',
  createdAt: '2026-12-12T00:00:00Z',
  closed: false,
};

const social: { calls: { what: string; userId: string; arg?: string | undefined }[] } = {
  calls: [],
};

const fakeSocial: SocialClient = {
  createRoom: async ({ userId, name }) => {
    social.calls.push({ what: 'createRoom', userId, arg: name });
    return { ok: true, status: 201, body: { ...aRoom, hostId: userId, inviteCode: 'a'.repeat(32) } };
  },
  room: async ({ userId, roomId }) => {
    social.calls.push({ what: 'room', userId, arg: roomId });
    return { ok: true, status: 200, body: aRoom };
  },
  closeRoom: async ({ userId, roomId }) => {
    social.calls.push({ what: 'closeRoom', userId, arg: roomId });
    return { ok: true, status: 204, body: null };
  },
  rotateInviteCode: async ({ userId, roomId }) => {
    social.calls.push({ what: 'rotate', userId, arg: roomId });
    return { ok: true, status: 200, body: { ...aRoom, inviteCode: 'b'.repeat(32) } };
  },
  removedPeople: async ({ userId, roomId }) => {
    social.calls.push({ what: 'removedPeople', userId, arg: roomId });
    return { ok: true, status: 200, body: { userIds: [] } };
  },
  removePerson: async ({ userId, personId }) => {
    social.calls.push({ what: 'removePerson', userId, arg: personId });
    return { ok: true, status: 204, body: null };
  },
  readmitPerson: async ({ userId, personId }) => {
    social.calls.push({ what: 'readmitPerson', userId, arg: personId });
    return { ok: true, status: 204, body: null };
  },
  join: async ({ userId, inviteCode, roomId }) => {
    social.calls.push({ what: 'join', userId, arg: [inviteCode, roomId].filter(Boolean).join(' ') });
    if (inviteCode === 'c'.repeat(32)) {
      return {
        ok: false,
        status: 404,
        problem: { type: 'x', title: 'No room with that code', status: 404, code: 'not_found' },
      };
    }
    return {
      ok: true,
      status: 200,
      body: {
        room: aRoom,
        socketUrl: 'ws://social.test/rooms/55555555-5555-4555-8555-555555555555/socket',
        socketToken: 'room.user.1.sig',
        expiresAt: '2030-01-01T00:00:00Z',
      } as RoomTicket,
    };
  },
};

/**
 * The other half of social-svc, the same way: every call is written down, and
 * what it answers is whatever the test put in `shelf`.
 */
const shelf: {
  calls: unknown[][];
  tracks: string[];
  liked: string[];
  follows: string[];
  down: boolean;
} = {
  follows: [],
  calls: [],
  tracks: [],
  liked: [],
  down: false,
};
const aPlaylist = {
  id: '77777777-7777-4777-8777-777777777777',
  ownerId: aRoom.hostId,
  title: 'Tun',
  description: null,
  visibility: 'private' as const,
  trackCount: 0,
  updatedAt: '2026-12-28T00:00:00Z',
};
const entry = (trackId: string, i = 0) => ({
  id: `88888888-8888-4888-8888-${String(i).padStart(12, '0')}`,
  sortKey: 'V',
  trackId,
  addedAt: '2026-12-28T00:00:00Z',
});
const answered =
  <A extends unknown[], T>(what: string, status: number, body: (...args: A) => T) =>
  async (...args: A): Promise<Answer<T>> => {
    shelf.calls.push([what, ...args]);
    if (shelf.down) throw new Error('timed out');
    return { ok: true, status, body: body(...args) };
  };

const fakeLibrary: LibraryClient = {
  playlists: answered('playlists', 200, () => ({ items: [aPlaylist], nextCursor: 'next' })),
  searchPlaylists: answered('searchPlaylists', 200, () => ({ items: [aPlaylist], nextCursor: null })),
  createPlaylist: answered('createPlaylist', 201, () => aPlaylist),
  playlist: answered('playlist', 200, () => ({ ...aPlaylist, items: shelf.tracks.map(entry) })),
  updatePlaylist: answered('updatePlaylist', 200, () => aPlaylist),
  deletePlaylist: answered('deletePlaylist', 204, () => null),
  addItem: answered('addItem', 201, () => entry(aTrack.id)),
  moveItem: answered('moveItem', 200, () => entry(aTrack.id)),
  removeItem: answered('removeItem', 204, () => null),
  likes: answered('likes', 200, () => ({ items: shelf.tracks, nextCursor: null })),
  likedAmong: answered('likedAmong', 200, () => ({ trackIds: shelf.liked })),
  like: answered('like', 204, () => null),
  unlike: answered('unlike', 204, () => null),
  follows: answered('follows', 200, () => ({ items: shelf.follows, nextCursor: null })),
  followedAmong: answered('followedAmong', 200, () => ({ artistIds: shelf.follows })),
  follow: answered('follow', 204, () => null),
  unfollow: answered('unfollow', 204, () => null),
};

/** And playback-svc. */
const lined: { calls: unknown[][]; tracks: string[]; elsewhere: boolean; down: boolean } = {
  calls: [],
  tracks: [],
  elsewhere: false,
  down: false,
};
const queued = (trackId: string, i = 0) => ({ ...entry(trackId, i), addedBy: aRoom.hostId });
const lining =
  <A extends unknown[], T>(what: string, status: number, body: (...args: A) => T) =>
  async (...args: A): Promise<Answer<T>> => {
    lined.calls.push([what, ...args]);
    if (lined.down) throw new Error('timed out');
    return { ok: true, status, body: body(...args) };
  };
const aQueue = () => ({
  id: aPlaylist.id,
  shuffled: true,
  repeat: 'off' as const,
  items: lined.tracks.map(queued),
});
const fakePlayback: PlaybackClient = {
  queue: lining('queue', 200, aQueue),
  replaceQueue: lining('replaceQueue', 200, aQueue),
  setMode: lining('setMode', 200, aQueue),
  clearQueue: lining('clearQueue', 204, () => null),
  addItem: lining('addItem', 201, () => queued(aTrack.id)),
  moveItem: lining('moveItem', 200, () => queued(aTrack.id)),
  removeItem: lining('removeItem', 204, () => null),
  state: lining('state', 200, () => ({
    item: lined.tracks[0] === undefined ? null : queued(lined.tracks[0]),
    positionMs: 61_000,
    isPlaying: true,
    deviceId: null,
    updatedAt: '2026-12-31T00:00:00Z',
  })),
  report: async (...args) => {
    lined.calls.push(['report', ...args]);
    return lined.elsewhere
      ? {
          ok: false,
          status: 409,
          problem: { type: 'x', title: 'Another device', status: 409, code: 'playing_elsewhere' },
        }
      : { ok: true, status: 204, body: null };
  },
  recent: lining('recent', 200, () => ({ trackIds: lined.tracks })),
};

/** Likewise analytics, which is the one that may be down without anybody minding. */
const counted: { plays: Record<string, number>; asked: string[][]; down: boolean } = {
  plays: {},
  asked: [],
  down: false,
};
const fakeAnalytics: AnalyticsClient = {
  plays: async (trackIds) => {
    counted.asked.push(trackIds);
    if (counted.down) throw new Error('ECONNREFUSED');
    return { ok: true, status: 200, body: { plays: counted.plays } };
  },
};

before(async () => {
  db = new PGlite();
  const sql = db as unknown as Sql;
  await migrate(sql, MIGRATIONS, () => {}, 'identity');

  identity = makeIdentityApp({
    users: makeUserRepository(sql),
    sessions: makeSessionRepository(sql),
    hasher: argon2Hasher,
    tokens: refreshTokenMinter,
    access: makeAccessTokenMinter(SECRET),
    clock: systemClock,
  });
  await identity.ready();

  app = makeApp({
    identity: injectingClient(identity),
    catalog: fakeCatalog,
    social: fakeSocial,
    library: fakeLibrary,
    playback: fakePlayback,
    analytics: fakeAnalytics,
    verifyAccessToken: makeVerifier(SECRET),
    secureCookies: true,
    // One that never says no: these are not its tests.
    limiter: { ...localLimiter(), take: async () => 0 },
  });
  await app.ready();
});

after(async () => {
  await app.close();
  await identity.close();
  await db.close();
});

const register = (email = anEmail()) =>
  app.inject({ method: 'POST', url: '/api/v1/auth/register', payload: { email, password: PASSWORD } });

/** Pulls the refresh cookie out of a Set-Cookie header the way a browser would. */
const cookieFrom = (res: { headers: Record<string, unknown> }): string => {
  const raw = res.headers['set-cookie'];
  const line = Array.isArray(raw) ? raw.find((c) => c.startsWith(REFRESH_COOKIE)) : (raw as string);
  assert.ok(line, 'no refresh cookie was set');
  return line.split(';')[0]!.split('=').slice(1).join('=');
};

describe('the BFF', () => {
  it('registers and answers with a session', async () => {
    const res = await register();
    assert.equal(res.statusCode, 201);
    const body = res.json();
    assert.ok(body.user.id);
    assert.ok(body.accessToken);
    assert.ok(body.expiresAt);
  });

  it('never returns the refresh token in a body', async () => {
    // The whole reason the cookie is httpOnly. If it is also in the body,
    // the cookie is decoration.
    for (const res of [await register(), await register()]) {
      assert.doesNotMatch(res.body, /refreshToken/i);
      assert.doesNotMatch(res.body, /refresh_token/i);
    }
  });

  it('sets the cookie httpOnly, secure, same-site and path-scoped', async () => {
    const raw = (await register()).headers['set-cookie'];
    const line = (Array.isArray(raw) ? raw[0] : raw) as string;
    assert.match(line, /HttpOnly/i, 'page JavaScript could read the session');
    assert.match(line, /Secure/i);
    assert.match(line, /SameSite=Strict/i);
    assert.match(line, /Path=\/api\/v1\/auth/i, 'the cookie would ride on every request');
  });

  it('accepts a token identity minted — the two implementations agree', async () => {
    // This is the guard that lets the BFF verify locally instead of sharing a
    // module with identity. Change either side's issuer, audience or
    // algorithm and this goes red.
    const body = (await register()).json();
    const { userId } = await makeVerifier(SECRET)(body.accessToken);
    assert.equal(userId, body.user.id);
  });

  it('refreshes from the cookie, not from the body', async () => {
    const first = await register();
    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/auth/refresh',
      cookies: { [REFRESH_COOKIE]: cookieFrom(first) },
    });
    assert.equal(res.statusCode, 200);
    assert.notEqual(cookieFrom(res), cookieFrom(first), 'the cookie was not rotated');
    assert.ok(res.json().accessToken);
  });

  it('answers 401 when there is no cookie at all', async () => {
    const res = await app.inject({ method: 'POST', url: '/api/v1/auth/refresh' });
    assert.equal(res.statusCode, 401);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
    assert.equal(res.json().code, 'session_expired');
  });

  it('clears the cookie when a replayed token revokes the family', async () => {
    const first = await register();
    const token = cookieFrom(first);
    const trade = (token: string) =>
      app.inject({ method: 'POST', url: '/api/v1/auth/refresh', cookies: { [REFRESH_COOKIE]: token } });
    await trade(cookieFrom(await trade(token)));

    const replay = await app.inject({
      method: 'POST', url: '/api/v1/auth/refresh', cookies: { [REFRESH_COOKIE]: token },
    });
    assert.equal(replay.statusCode, 401);
    assert.equal(replay.json().code, 'refresh_reused');
    // A dead cookie the browser keeps presenting is how a client ends up in a
    // 401 loop it cannot explain.
    const cleared = replay.headers['set-cookie'];
    assert.ok(cleared, 'the revoked cookie was left in the browser');
  });

  it('passes an inner problem through with its code intact', async () => {
    const email = anEmail();
    await register(email);
    const again = await register(email);
    assert.equal(again.statusCode, 409);
    assert.equal(again.json().code, 'email_taken');
  });

  it('serves /me to a bearer token and refuses without one', async () => {
    const body = (await register()).json();

    const mine = await app.inject({
      method: 'GET', url: '/api/v1/me', headers: { authorization: `Bearer ${body.accessToken}` },
    });
    assert.equal(mine.statusCode, 200);
    assert.equal(mine.json().id, body.user.id);

    for (const headers of [{}, { authorization: 'Bearer nonsense' }, { authorization: body.accessToken }]) {
      const res = await app.inject({ method: 'GET', url: '/api/v1/me', headers });
      assert.equal(res.statusCode, 401, `expected 401 for ${JSON.stringify(headers)}`);
    }
  });

  it('refuses a token signed by somebody else', async () => {
    const other = makeAccessTokenMinter('a-completely-different-secret-32+');
    const forged = await other.mint(crypto.randomUUID(), new Date());
    const res = await app.inject({
      method: 'GET', url: '/api/v1/me', headers: { authorization: `Bearer ${forged.token}` },
    });
    assert.equal(res.statusCode, 401);
  });

  it('logs out, and logging out without a session is still 204', async () => {
    const first = await register();
    const out = await app.inject({
      method: 'POST', url: '/api/v1/auth/logout', cookies: { [REFRESH_COOKIE]: cookieFrom(first) },
    });
    assert.equal(out.statusCode, 204);

    const again = await app.inject({ method: 'POST', url: '/api/v1/auth/logout' });
    assert.equal(again.statusCode, 204);
  });

  it('answers problem+json for an unknown route', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/v1/nope' });
    assert.equal(res.statusCode, 404);
    assert.match(res.headers['content-type'] as string, /application\/problem\+json/);
  });
});

describe('names', () => {
  const as = (token: string) => ({ authorization: `Bearer ${token}` });
  const people = (token: string, ids: string) =>
    app.inject({ method: 'GET', url: `/api/v1/users?ids=${ids}`, headers: as(token) });

  it('shows one listener another\u2019s name and nothing else about them', async () => {
    const reader = (await register()).json();
    const email = anEmail();
    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/auth/register',
      payload: { email, password: PASSWORD, displayName: 'Nazira' },
    });
    assert.equal(res.statusCode, 201, res.body);
    const other = res.json().user;

    const answer = await people(reader.accessToken, `${other.id},${reader.user.id}`);
    assert.equal(answer.statusCode, 200);
    const byId = new Map(answer.json().items.map((p: { id: string }) => [p.id, p]));
    assert.deepEqual(byId.get(other.id), { id: other.id, displayName: 'Nazira' });
    assert.deepEqual(byId.get(reader.user.id), { id: reader.user.id, displayName: null });
  });

  it('renames whoever is signed in, and only them', async () => {
    const [a, b] = [(await register()).json(), (await register()).json()];
    const res = await app.inject({
      method: 'PATCH',
      url: '/api/v1/me',
      headers: as(a.accessToken),
      payload: { displayName: 'Nazira' },
    });
    assert.equal(res.statusCode, 200);
    assert.equal(res.json().displayName, 'Nazira');
    const items = (await people(b.accessToken, b.user.id)).json().items;
    assert.equal(items[0].displayName, null);
  });

  it('tells a stranger nothing, and says so before judging what they sent', async () => {
    for (const req of [
      { method: 'GET', url: '/api/v1/users' },
      { method: 'PATCH', url: '/api/v1/me', payload: {} },
    ] as const) {
      assert.equal((await app.inject(req)).statusCode, 401, req.url);
    }
  });

  it('answers 422 for something that is not a list of ids', async () => {
    const { accessToken } = (await register()).json();
    const res = await people(accessToken, 'x'.repeat(36));
    assert.equal(res.statusCode, 422);
  });
});

describe('the catalogue', () => {
  it('lets anyone browse, because a shop window needs no account', async () => {
    const res = await app.inject({ method: 'GET', url: '/api/v1/tracks' });
    assert.equal(res.statusCode, 200);
    const page = res.json();
    assert.equal(page.items[0].title, 'Qurultoy');
    assert.equal(page.items[0].album.artist.name, 'Nazira');
    assert.equal(page.nextCursor, null);
  });

  it('forwards cursor and limit, and refuses a limit nobody meant', async () => {
    asked.listTracks.length = 0;
    const ok = await app.inject({ method: 'GET', url: '/api/v1/tracks?cursor=abc&limit=5' });
    assert.equal(ok.statusCode, 200);
    assert.deepEqual(asked.listTracks, [{ cursor: 'abc', limit: 5 }]);

    for (const url of ['/api/v1/tracks?limit=0', '/api/v1/tracks?limit=101', '/api/v1/tracks?limit=lots']) {
      const bad = await app.inject({ method: 'GET', url });
      assert.equal(bad.statusCode, 422, url);
    }
  });

  it('says which genres there are, and keeps to one', async () => {
    const genres = await app.inject({ url: '/api/v1/genres' });
    assert.deepEqual(genres.json(), { items: [folk] });
    asked.listTracks.length = 0;
    const ok = await app.inject({ url: `/api/v1/tracks?genre=${folk.id}&limit=5` });
    assert.equal(ok.statusCode, 200);
    assert.deepEqual(asked.listTracks, [{ genre: folk.id, limit: 5 }]);
    for (const url of ['/api/v1/tracks?genre=Folk', '/api/v1/search?q=x&genre=Folk']) {
      assert.equal((await app.inject({ url })).statusCode, 422, url);
    }
    catalogIsDown = true;
    const down = await app.inject({ url: '/api/v1/genres' });
    catalogIsDown = false;
    assert.equal(down.statusCode, 503);
  });

  it('passes a 404 through with its code intact', async () => {
    const res = await app.inject({
      method: 'GET',
      url: '/api/v1/tracks/44444444-4444-4444-8444-444444444444',
    });
    assert.equal(res.statusCode, 404);
    assert.equal(res.json().code, 'not_found');
  });

  it('will not mint a playback ticket for a stranger', async () => {
    asked.playback.length = 0;
    const res = await app.inject({ method: 'GET', url: `/api/v1/tracks/${aTrack.id}/playback` });
    assert.equal(res.statusCode, 401);
    assert.equal(res.json().code, 'session_expired');
    // Not merely refused at the end: catalog was never asked at all.
    assert.deepEqual(asked.playback, []);
  });

  it('mints one for a signed-in listener', async () => {
    const { accessToken } = (await register()).json();
    const res = await app.inject({
      method: 'GET',
      url: `/api/v1/tracks/${aTrack.id}/playback`,
      headers: { authorization: `Bearer ${accessToken}` },
    });
    assert.equal(res.statusCode, 200);
    const ticket = res.json();
    assert.equal(ticket.trackId, aTrack.id);
    assert.match(ticket.playlistUrl, /sig=/);
  });

  it('refuses a tampered token rather than trusting the header', async () => {
    const { accessToken } = (await register()).json();
    const res = await app.inject({
      method: 'GET',
      url: `/api/v1/tracks/${aTrack.id}/playback`,
      headers: { authorization: `Bearer ${accessToken.slice(0, -2)}xx` },
    });
    assert.equal(res.statusCode, 401);
  });
});

describe('rooms', () => {
  const signedIn = async () => {
    const { user, accessToken } = (await register()).json();
    return { userId: user.id, headers: { authorization: `Bearer ${accessToken}` } };
  };

  it('needs a session for every room route', async () => {
    for (const [method, url] of [
      ['POST', '/api/v1/rooms'],
      ['GET', `/api/v1/rooms/${aRoom.id}`],
      ['DELETE', `/api/v1/rooms/${aRoom.id}`],
      ['POST', `/api/v1/rooms/${aRoom.id}/invite-code`],
      ['GET', `/api/v1/rooms/${aRoom.id}/removed`],
      ['PUT', `/api/v1/rooms/${aRoom.id}/removed/${aRoom.hostId}`],
      ['DELETE', `/api/v1/rooms/${aRoom.id}/removed/${aRoom.hostId}`],
      ['POST', '/api/v1/rooms/join'],
    ] as const) {
      const res = await app.inject({ method, url, payload: { name: 'x', inviteCode: 'a'.repeat(32) } });
      assert.equal(res.statusCode, 401, `${method} ${url}`);
    }
  });

  it('forwards the signed-in user and nothing else', async () => {
    const { userId, headers } = await signedIn();
    social.calls.length = 0;

    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/rooms',
      headers,
      payload: { name: 'Friday night' },
    });
    assert.equal(res.statusCode, 201);
    assert.deepEqual(social.calls, [{ what: 'createRoom', userId, arg: 'Friday night' }]);
    // The host gets the code back, because social decided to send it.
    assert.equal(res.json().inviteCode.length, 32);
  });

  it('passes on both the code and the id, because the code may have been changed', async () => {
    const { userId, headers } = await signedIn();
    social.calls.length = 0;
    const payload = { inviteCode: 'a'.repeat(32), roomId: aRoom.id };
    await app.inject({ method: 'POST', url: '/api/v1/rooms/join', headers, payload });
    assert.deepEqual(social.calls, [
      { what: 'join', userId, arg: `${payload.inviteCode} ${aRoom.id}` },
    ]);
  });

  it('says who is removing and who is removed, the right way round', async () => {
    const { userId, headers } = await signedIn();
    social.calls.length = 0;
    const url = `/api/v1/rooms/${aRoom.id}/removed/${aRoom.hostId}`;
    assert.equal((await app.inject({ method: 'PUT', url, headers })).statusCode, 204);
    assert.equal((await app.inject({ method: 'DELETE', url, headers })).statusCode, 204);
    assert.deepEqual(social.calls, [
      { what: 'removePerson', userId, arg: aRoom.hostId },
      { what: 'readmitPerson', userId, arg: aRoom.hostId },
    ]);
  });

  it('refuses a room with no name or an invented permission', async () => {
    const { headers } = await signedIn();
    for (const payload of [
      {},
      { name: '' },
      { name: 'x'.repeat(81) },
      { name: 'x', queuePermission: 'anarchy' },
      { name: 'x', hostId: 'me' },
    ]) {
      const res = await app.inject({ method: 'POST', url: '/api/v1/rooms', headers, payload });
      assert.equal(res.statusCode, 422, JSON.stringify(payload));
    }
  });

  it('hands back the socket ticket as social minted it', async () => {
    const { headers } = await signedIn();
    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/rooms/join',
      headers,
      payload: { inviteCode: 'a'.repeat(32) },
    });
    assert.equal(res.statusCode, 200);
    const ticket = res.json();
    assert.match(ticket.socketUrl, /\/socket$/);
    assert.equal(ticket.socketToken, 'room.user.1.sig');
  });

  it('passes social\'s refusal through rather than inventing one', async () => {
    const { headers } = await signedIn();
    const res = await app.inject({
      method: 'POST',
      url: '/api/v1/rooms/join',
      headers,
      payload: { inviteCode: 'c'.repeat(32) },
    });
    assert.equal(res.statusCode, 404);
    assert.equal(res.json().code, 'not_found');
  });

  it('answers 204 to a close, with no body', async () => {
    const { headers } = await signedIn();
    const res = await app.inject({ method: 'DELETE', url: `/api/v1/rooms/${aRoom.id}`, headers });
    assert.equal(res.statusCode, 204);
    assert.equal(res.body, '');
  });
});

describe('the library', () => {
  const API = '/api/v1';
  const at = `${API}/playlists/${aPlaylist.id}`;
  const item = `${at}/items/${entry(aTrack.id).id}`;
  let userId: string;
  let headers: Record<string, string>;

  before(async () => {
    const { user, accessToken } = (await register()).json();
    userId = user.id;
    headers = { authorization: `Bearer ${accessToken}` };
  });

  beforeEach(() => {
    Object.assign(shelf, { calls: [], tracks: [], liked: [], follows: [], down: false });
    asked.tracksById.length = 0;
    asked.search.length = 0;
    catalogIsDown = false;
  });

  it('needs a session for every route', async () => {
    for (const [method, url] of [
      ['GET', `${API}/me/playlists`],
      ['GET', `${API}/me/likes`],
      ['POST', `${API}/playlists`],
      ['GET', at],
      ['PATCH', at],
      ['DELETE', at],
      ['POST', `${at}/items`],
      ['PATCH', item],
      ['DELETE', item],
      ['PUT', `${API}/tracks/${aTrack.id}/like`],
      ['DELETE', `${API}/tracks/${aTrack.id}/like`],
      ['GET', `${API}/me/following`],
      ['PUT', `${API}/artists/${anArtist.id}/follow`],
      ['DELETE', `${API}/artists/${anArtist.id}/follow`],
    ] as const) {
      const res = await app.inject({ method, url, payload: {} });
      assert.equal(res.statusCode, 401, `${method} ${url}`);
    }
    assert.deepEqual(shelf.calls, []);
  });

  it('forwards who is asking, and what for, in that order', async () => {
    const to = { after: aTrack.id, before: null };
    await app.inject({ method: 'PATCH', url: at, headers, payload: { description: null } });
    await app.inject({ method: 'PATCH', url: item, headers, payload: to });
    await app.inject({ method: 'DELETE', url: item, headers });
    await app.inject({ url: `${API}/me/playlists?limit=5&cursor=abc`, headers });
    assert.deepEqual(
      // Cloned, because Fastify's query object has no prototype.
      structuredClone(shelf.calls.filter(([what]) => what !== 'likedAmong')),
      [
        ['updatePlaylist', userId, aPlaylist.id, { description: null }],
        ['moveItem', userId, aPlaylist.id, entry(aTrack.id).id, to],
        ['removeItem', userId, aPlaylist.id, entry(aTrack.id).id],
        ['playlists', userId, { limit: 5, cursor: 'abc' }],
      ]
    );
  });

  it('puts the tracks into a playlist, and a gap where one was withdrawn', async () => {
    shelf.tracks = [aTrack.id, withdrawn, aTrack.id];
    shelf.liked = [aTrack.id];
    const res = await app.inject({ url: at, headers });
    assert.equal(res.statusCode, 200);
    const { items } = res.json();
    assert.deepEqual(items.map((i: { track: Track | null }) => i.track?.title ?? null), [
      'Qurultoy',
      null,
      'Qurultoy',
    ]);
    assert.equal(items[0].track.liked, true);
    assert.equal(items[1].trackId, withdrawn);
  });

  it('asks catalog for a long playlist in batches it will take', async () => {
    shelf.tracks = Array.from({ length: 250 }, () => crypto.randomUUID());
    const { items } = (await app.inject({ url: at, headers })).json();
    assert.deepEqual(asked.tracksById, [100, 100, 50]);
    assert.deepEqual(
      items.map((i: { track: Track }) => i.track.id),
      shelf.tracks
    );
  });

  it('does not call everything unavailable when it is catalog that is', async () => {
    shelf.tracks = [aTrack.id];
    catalogIsDown = true;
    assert.equal((await app.inject({ url: at, headers })).statusCode, 503);
    assert.equal((await app.inject({ url: `${API}/me/likes`, headers })).statusCode, 503);
  });

  it('saves nothing about a track that does not exist', async () => {
    const trackId = crypto.randomUUID();
    const like = await app.inject({ method: 'PUT', url: `${API}/tracks/${trackId}/like`, headers });
    const add = await app.inject({ method: 'POST', url: `${at}/items`, headers, payload: { trackId } });
    assert.deepEqual([like.statusCode, add.statusCode], [404, 404]);
    assert.deepEqual(shelf.calls, []);
    // Taking one off the list is another matter: it may have been withdrawn.
    const unlike = await app.inject({ method: 'DELETE', url: `${API}/tracks/${trackId}/like`, headers });
    assert.equal(unlike.statusCode, 204);
  });

  it('answers an addition with the track, ready to be shown', async () => {
    const payload = { trackId: aTrack.id };
    const res = await app.inject({ method: 'POST', url: `${at}/items`, headers, payload });
    assert.equal(res.statusCode, 201);
    assert.equal(res.json().track.title, 'Qurultoy');
  });

  it('says what is liked to whoever says who they are', async () => {
    shelf.liked = [aTrack.id];
    for (const url of [`${API}/tracks`, `${API}/tracks/${aTrack.id}`, `${API}/search?q=x`]) {
      const one = (res: { json(): any }) => {
        const body = res.json();
        return body.items?.[0] ?? body.tracks?.[0] ?? body;
      };
      assert.equal(one(await app.inject({ url, headers })).liked, true);
      assert.ok(!('liked' in one(await app.inject({ url }))), 'a stranger is told nothing');
      const stale = await app.inject({ url, headers: { authorization: 'Bearer stale' } });
      assert.equal(stale.statusCode, 401);
    }
  });

  it('says who is followed to whoever asks by name, and a stranger nothing', async () => {
    const url = `${API}/artists/${anArtist.id}`;
    const ask = async (h = {}) => (await app.inject({ url, headers: h })).json();
    assert.deepEqual(await ask(), anArtist);
    assert.deepEqual(await ask(headers), { ...anArtist, followed: false });
    shelf.follows = [anArtist.id];
    assert.deepEqual(await ask(headers), { ...anArtist, followed: true });
    const stale = await app.inject({ url, headers: { authorization: 'Bearer stale' } });
    assert.equal(stale.statusCode, 401);
    // And an artist does not go down with the library.
    shelf.down = true;
    assert.deepEqual(await ask(headers), anArtist);
  });

  it('lists who somebody follows, with a gap for one with nothing left to hear', async () => {
    shelf.follows = [withdrawn, anArtist.id];
    const res = await app.inject({ url: `${API}/me/following`, headers });
    assert.deepEqual(res.json(), {
      items: [
        { artistId: withdrawn, artist: null },
        { artistId: anArtist.id, artist: { ...anArtist, followed: true } },
      ],
      nextCursor: null,
    });
    catalogIsDown = true;
    assert.equal((await app.inject({ url: `${API}/me/following`, headers })).statusCode, 503);
    // Following nobody is not a question for the catalogue.
    shelf.follows = [];
    const nobody = await app.inject({ url: `${API}/me/following`, headers });
    assert.deepEqual(nobody.json(), { items: [], nextCursor: null });
  });

  it('follows only an artist there is, and lets go of any', async () => {
    const put = (id: string) =>
      app.inject({ method: 'PUT', url: `${API}/artists/${id}/follow`, headers });
    assert.equal((await put(withdrawn)).statusCode, 404);
    assert.deepEqual(shelf.calls, []);
    assert.equal((await put(anArtist.id)).statusCode, 204);
    const url = `${API}/artists/${withdrawn}/follow`;
    assert.equal((await app.inject({ method: 'DELETE', url, headers })).statusCode, 204);
    assert.deepEqual(shelf.calls, [
      ['follow', userId, anArtist.id],
      ['unfollow', userId, withdrawn],
    ]);
  });

  it("pages through an artist's tracks, which say what is liked", async () => {
    shelf.liked = [aTrack.id];
    const url = `${API}/artists/${anArtist.id}/tracks`;
    const res = await app.inject({ url: `${url}?limit=5&cursor=abc`, headers });
    assert.deepEqual(asked.artistTracks, [[anArtist.id, { limit: 5, cursor: 'abc' }]]);
    assert.equal(res.json().items[0].liked, true);
    assert.equal((await app.inject({ url: `${url}?limit=1000` })).statusCode, 422);
  });

  it("says how often an artist's and an album's tracks were played, if it can be known", async () => {
    Object.assign(counted, { plays: { [aTrack.id]: 12 }, asked: [], down: false });
    const artist = `${API}/artists/${anArtist.id}/tracks`;
    const album = `${API}/albums/${aTrack.album.id}`;
    const ask = async (h = {}) => [
      (await app.inject({ url: artist, headers: h })).json().items[0],
      (await app.inject({ url: album, headers: h })).json().tracks[0],
    ];
    // The same for a stranger, and beside what somebody likes.
    assert.deepEqual(await ask(), [{ ...aTrack, plays: 12 }, { ...aTrack, plays: 12 }]);
    for (const t of await ask(headers)) assert.deepEqual([t.plays, t.liked], [12, false]);
    assert.deepEqual(counted.asked, Array(4).fill([aTrack.id]));
    counted.plays = {};
    assert.deepEqual((await ask()).map((t) => t.plays), [0, 0]);
    // Not known is not none.
    counted.down = true;
    assert.deepEqual(await ask(), [aTrack, aTrack]);
  });

  it("pages through an artist's albums, for anybody", async () => {
    const url = `${API}/artists/${anArtist.id}/albums`;
    const res = await app.inject({ url: `${url}?limit=5&cursor=abc` });
    assert.deepEqual(asked.artistAlbums, [[anArtist.id, { limit: 5, cursor: 'abc' }]]);
    assert.deepEqual(res.json(), { items: [aTrack.album], nextCursor: 'next' });
    assert.equal((await app.inject({ url: `${url}?limit=1000` })).statusCode, 422);
  });

  it('shows an album to anybody, and what they like on it to whoever signed in', async () => {
    counted.down = true;
    shelf.liked = [aTrack.id];
    const url = `${API}/albums/${aTrack.album.id}`;
    const ask = async (h = {}) => (await app.inject({ url, headers: h })).json();
    assert.deepEqual(await ask(), { ...aTrack.album, tracks: [aTrack] });
    assert.deepEqual(await ask(headers), { ...aTrack.album, tracks: [{ ...aTrack, liked: true }] });
    const stale = await app.inject({ url, headers: { authorization: 'Bearer stale' } });
    assert.equal(stale.statusCode, 401);
    const none = await app.inject({ url: `${API}/albums/${withdrawn}` });
    assert.deepEqual([none.statusCode, none.json().code], [404, 'not_found']);
  });

  it('searches the catalogue and the library at once', async () => {
    const res = await app.inject({ url: `${API}/search?q=tun&limit=5`, headers });
    assert.deepEqual(structuredClone(asked.search), [{ q: 'tun', limit: 5 }]);
    assert.deepEqual(shelf.calls[0], ['searchPlaylists', userId, 'tun', 5]);
    assert.equal(res.json().tracks[0].title, 'Qurultoy');
    assert.equal(res.json().playlists[0].title, 'Tun');
  });

  it('asks only the one that has the kind of thing wanted', async () => {
    const playlists = await app.inject({ url: `${API}/search?q=tun&kind=playlist`, headers });
    assert.deepEqual(asked.search, []);
    assert.deepEqual(playlists.json().tracks, []);
    shelf.calls = [];
    const artists = await app.inject({ url: `${API}/search?q=tun&kind=artist`, headers });
    assert.ok(!('playlists' in artists.json()));
    assert.ok(!shelf.calls.some(([what]) => what === 'searchPlaylists'));
  });

  it('looks for no playlists of a genre, which they do not have', async () => {
    const res = await app.inject({ url: `${API}/search?q=tun&genre=${folk.id}`, headers });
    assert.deepEqual(structuredClone(asked.search), [{ q: 'tun', genre: folk.id }]);
    assert.ok(!('playlists' in res.json()));
    assert.ok(!shelf.calls.some(([what]) => what === 'searchPlaylists'));
  });

  it('does not say there are no playlists when it could not look', async () => {
    const stranger = await app.inject({ url: `${API}/search?q=tun` });
    assert.equal(stranger.statusCode, 200);
    assert.ok(!('playlists' in stranger.json()));
    shelf.down = true;
    const res = await app.inject({ url: `${API}/search?q=tun`, headers });
    assert.equal(res.statusCode, 200);
    assert.equal(res.json().tracks.length, 1);
    assert.ok(!('playlists' in res.json()));
    // The other way round there is nothing worth showing.
    catalogIsDown = true;
    assert.equal((await app.inject({ url: `${API}/search?q=tun`, headers })).statusCode, 503);
  });

  it('still shows the catalogue when the library does not answer', async () => {
    shelf.down = true;
    const res = await app.inject({ url: `${API}/tracks`, headers });
    assert.equal(res.statusCode, 200);
    assert.ok(!('liked' in res.json().items[0]));
  });
});

describe('the queue', () => {
  const API = '/api/v1';
  const item = `${API}/queue/items/${entry(aTrack.id).id}`;
  let headers: { authorization: string };
  let userId: string;

  before(async () => {
    const session = (await register()).json();
    headers = { authorization: `Bearer ${session.accessToken}` };
    userId = session.user.id;
  });
  beforeEach(() => {
    Object.assign(lined, { calls: [], tracks: [], elsewhere: false, down: false });
    Object.assign(shelf, { calls: [], liked: [], down: false });
    catalogIsDown = false;
  });

  const report = {
    deviceId: aRoom.id,
    itemId: entry(aTrack.id).id,
    positionMs: 61_000,
    isPlaying: true,
  };

  it('needs a session for every route', async () => {
    for (const [method, url] of [
      ['GET', `${API}/queue`],
      ['PUT', `${API}/queue`],
      ['PATCH', `${API}/queue`],
      ['DELETE', `${API}/queue`],
      ['POST', `${API}/queue/items`],
      ['PATCH', item],
      ['DELETE', item],
      ['GET', `${API}/playback/state`],
      ['PUT', `${API}/playback/state`],
      ['GET', `${API}/me/recently-played`],
    ] as const) {
      const res = await app.inject({ method, url, payload: {} });
      assert.equal(res.statusCode, 401, `${method} ${url}`);
    }
    assert.deepEqual(lined.calls, []);
  });

  it('forwards who is asking, and what for', async () => {
    const to = { after: null, before: aTrack.id };
    const trackIds = [aTrack.id, aTrack.id];
    await app.inject({ method: 'PUT', url: `${API}/queue`, headers, payload: { trackIds, first: 1 } });
    await app.inject({ method: 'PATCH', url: `${API}/queue`, headers, payload: { repeat: 'one' } });
    await app.inject({ method: 'PATCH', url: item, headers, payload: to });
    await app.inject({ method: 'DELETE', url: item, headers });
    await app.inject({ method: 'DELETE', url: `${API}/queue`, headers });
    await app.inject({ method: 'PUT', url: `${API}/playback/state`, headers, payload: report });
    await app.inject({ url: `${API}/me/recently-played?limit=5`, headers });
    assert.deepEqual(lined.calls, [
      ['replaceQueue', userId, { trackIds, first: 1, byArtist: [[aTrack.id]] }],
      ['setMode', userId, { repeat: 'one' }],
      ['moveItem', userId, entry(aTrack.id).id, to],
      ['removeItem', userId, entry(aTrack.id).id],
      ['clearQueue', userId],
      ['report', userId, report],
      ['recent', userId, 5],
    ]);
  });

  it('refuses what is not a queue or a place in one', async () => {
    const wrong = [
      ['/queue', { trackIds: [] }],
      ['/queue', { trackIds: ['x'] }],
      ['/queue', { trackIds: Array(501).fill(aTrack.id) }],
      ['/queue', { trackIds: [aTrack.id], first: -1 }],
      ['/playback/state', { ...report, itemId: null }],
      ['/playback/state', { ...report, positionMs: -1 }],
      ['/playback/state', { ...report, deviceId: 'laptop' }],
    ] as const;
    for (const [path, payload] of wrong) {
      const res = await app.inject({ method: 'PUT', url: API + path, headers, payload });
      assert.equal(res.statusCode, 422, `${path} ${JSON.stringify(payload).slice(0, 80)}`);
    }
    assert.deepEqual(lined.calls, []);
  });

  it('says whose the tracks are when they are to be shuffled', async () => {
    lined.tracks = [aTrack.id, withdrawn, aTrack.id];
    const payload = { shuffled: true, first: entry(aTrack.id).id };
    const ask = (body: object) =>
      app.inject({ method: 'PATCH', url: `${API}/queue`, headers, payload: body });
    const res = await ask(payload);
    assert.deepEqual(lined.calls, [
      ['queue', userId],
      // A withdrawn one is nobody's as far as anyone here can tell.
      ['setMode', userId, { ...payload, byArtist: [[aTrack.id]] }],
    ]);
    const { shuffled, repeat, items } = res.json();
    assert.deepEqual([shuffled, repeat, items[0].track.title], [true, 'off', 'Qurultoy']);

    lined.calls = [];
    catalogIsDown = true;
    assert.equal((await ask(payload)).statusCode, 503);
    for (const wrong of [{}, { repeat: 'twice' }, { first: payload.first }]) {
      assert.equal((await ask(wrong)).statusCode, 422, JSON.stringify(wrong));
    }
    assert.deepEqual(lined.calls, [['queue', userId]]);
  });

  it('puts the tracks in, wherever a queue item is answered', async () => {
    lined.tracks = [aTrack.id, withdrawn];
    shelf.liked = [aTrack.id];
    const titles = (items: { track: Track | null }[]) => items.map((i) => i.track?.title ?? null);
    const payload = { trackIds: lined.tracks };
    for (const res of [
      await app.inject({ url: `${API}/queue`, headers }),
      await app.inject({ method: 'PUT', url: `${API}/queue`, headers, payload }),
    ]) {
      assert.deepEqual(titles(res.json().items), ['Qurultoy', null]);
      assert.equal(res.json().items[0].track.liked, true);
    }
    const state = (await app.inject({ url: `${API}/playback/state`, headers })).json();
    assert.deepEqual([state.item.track.title, state.positionMs], ['Qurultoy', 61_000]);
    lined.tracks = [];
    const nothing = await app.inject({ url: `${API}/playback/state`, headers });
    assert.deepEqual([nothing.statusCode, nothing.json().item], [200, null]);
  });

  it('adds a track that exists and no other', async () => {
    const add = (trackId: string) =>
      app.inject({ method: 'POST', url: `${API}/queue/items`, headers, payload: { trackId } });
    assert.equal((await add(crypto.randomUUID())).statusCode, 404);
    assert.deepEqual(lined.calls, []);
    const res = await add(aTrack.id);
    assert.deepEqual([res.statusCode, res.json().track.title], [201, 'Qurultoy']);
  });

  it('tells a device that another one is playing, in words it can act on', async () => {
    const say = () =>
      app.inject({ method: 'PUT', url: `${API}/playback/state`, headers, payload: report });
    assert.equal((await say()).statusCode, 204);
    lined.elsewhere = true;
    const res = await say();
    assert.deepEqual([res.statusCode, res.json().code], [409, 'playing_elsewhere']);
  });

  it('leaves a withdrawn track out of what was played', async () => {
    lined.tracks = [withdrawn, aTrack.id];
    const res = await app.inject({ url: `${API}/me/recently-played`, headers });
    assert.deepEqual(
      res.json().items.map((t: Track) => t.id),
      [aTrack.id]
    );
    // Left out because it is gone, not because nobody could say.
    catalogIsDown = true;
    assert.equal((await app.inject({ url: `${API}/me/recently-played`, headers })).statusCode, 503);
  });
});
