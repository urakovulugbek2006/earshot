/**
 * How the BFF reaches social-svc.
 *
 * Rooms and the library, which is one service with two halves that share
 * nothing (ADR-0018). Hence two ports: when the library moves out, one of them
 * gets a different address and nothing else here changes. Note what the BFF does *not* do here: it never
 * touches the sync socket. The browser opens that directly, carrying a
 * ticket social-svc minted — ADR-0022 says why, and what it would take to
 * change the decision.
 */
import type { Answer } from './identity-client.ts';

export type Room = {
  id: string;
  name: string;
  hostId: string;
  queuePermission: 'host_only' | 'open';
  createdAt: string;
  closed: boolean;
  /** Only ever present for the host. It is the whole access control. */
  inviteCode?: string;
};

export type RoomTicket = {
  room: Room;
  socketUrl: string;
  socketToken: string;
  expiresAt: string;
};

export interface SocialClient {
  createRoom(input: {
    userId: string;
    name: string;
    queuePermission?: 'host_only' | 'open';
  }): Promise<Answer<Room>>;
  room(input: { userId: string; roomId: string }): Promise<Answer<Room>>;
  closeRoom(input: { userId: string; roomId: string }): Promise<Answer<null>>;
  rotateInviteCode(input: { userId: string; roomId: string }): Promise<Answer<Room>>;
  removedPeople(input: { userId: string; roomId: string }): Promise<Answer<{ userIds: string[] }>>;
  removePerson(input: { userId: string; roomId: string; personId: string }): Promise<Answer<null>>;
  readmitPerson(input: { userId: string; roomId: string; personId: string }): Promise<Answer<null>>;
  join(input: { userId: string; inviteCode?: string; roomId?: string }): Promise<Answer<RoomTicket>>;
}

export type Playlist = {
  id: string;
  ownerId: string;
  title: string;
  description: string | null;
  visibility: 'private' | 'unlisted' | 'public';
  trackCount: number;
  updatedAt: string;
};

/** An id and a place. What the track is called is catalog's to say. */
export type PlaylistEntry = { id: string; sortKey: string; trackId: string; addedAt: string };

export type Page<T> = { items: T[]; nextCursor: string | null };
export type PageQuery = { cursor?: string | undefined; limit?: number | undefined };

/** The caller comes first in every one: they all ask on somebody's behalf. */
export interface LibraryClient {
  playlists(userId: string, page: PageQuery): Promise<Answer<Page<Playlist>>>;
  createPlaylist(userId: string, input: object): Promise<Answer<Playlist>>;
  /** Public ones, whoever's they are. */
  searchPlaylists(userId: string, q: string, limit?: number): Promise<Answer<Page<Playlist>>>;
  playlist(userId: string, id: string): Promise<Answer<Playlist & { items: PlaylistEntry[] }>>;
  updatePlaylist(userId: string, id: string, changes: object): Promise<Answer<Playlist>>;
  deletePlaylist(userId: string, id: string): Promise<Answer<null>>;
  addItem(userId: string, id: string, input: object): Promise<Answer<PlaylistEntry>>;
  moveItem(userId: string, id: string, itemId: string, to: object): Promise<Answer<PlaylistEntry>>;
  removeItem(userId: string, id: string, itemId: string): Promise<Answer<null>>;
  likes(userId: string, page: PageQuery): Promise<Answer<Page<string>>>;
  likedAmong(userId: string, trackIds: string[]): Promise<Answer<{ trackIds: string[] }>>;
  like(userId: string, trackId: string): Promise<Answer<null>>;
  unlike(userId: string, trackId: string): Promise<Answer<null>>;
  follows(userId: string, page: PageQuery): Promise<Answer<Page<string>>>;
  followedAmong(userId: string, artistIds: string[]): Promise<Answer<{ artistIds: string[] }>>;
  follow(userId: string, artistId: string): Promise<Answer<null>>;
  unfollow(userId: string, artistId: string): Promise<Answer<null>>;
}

export function caller(baseUrl: string, timeoutMs: number) {
  return async <T>(
    path: string,
    /** Left out where it makes no difference who is asking. */
    userId?: string,
    init?: { method?: string; body?: unknown }
  ): Promise<Answer<T>> => {
    const res = await fetch(new URL(path, baseUrl), {
      method: init?.method ?? 'GET',
      headers: {
        'content-type': 'application/json',
        // The identity, forwarded. Not a permission: the service decides
        // what this person may do.
        ...(userId === undefined ? {} : { 'x-earshot-user': userId }),
      },
      ...(init?.body === undefined ? {} : { body: JSON.stringify(init.body) }),
      signal: AbortSignal.timeout(timeoutMs),
    });
    if (res.status === 204) return { ok: true, status: 204, body: null as T };
    const body = await res.json().catch(() => null);
    return res.ok
      ? { ok: true, status: res.status, body: body as T }
      : { ok: false, status: res.status, problem: body };
  };
}

export function httpLibraryClient(baseUrl: string, timeoutMs = 2000): LibraryClient {
  const call = caller(baseUrl, timeoutMs);
  const at = (id: string, itemId?: string) =>
    `/playlists/${encodeURIComponent(id)}` +
    (itemId === undefined ? '' : `/items/${encodeURIComponent(itemId)}`);
  const paged = (path: string, { cursor, limit }: PageQuery) => {
    const q = new URLSearchParams();
    if (cursor !== undefined) q.set('cursor', cursor);
    if (limit !== undefined) q.set('limit', String(limit));
    return `${path}?${q}`;
  };
  const likeOf = (trackId: string) => `/likes/${encodeURIComponent(trackId)}`;
  const followOf = (artistId: string) => `/follows/${encodeURIComponent(artistId)}`;

  return {
    playlists: (userId, page) => call(paged('/playlists', page), userId),
    createPlaylist: (userId, body) => call('/playlists', userId, { method: 'POST', body }),
    searchPlaylists: (userId, q, limit) => {
      const query = new URLSearchParams({ q });
      if (limit !== undefined) query.set('limit', String(limit));
      return call(`/playlists/search?${query}`, userId);
    },
    playlist: (userId, id) => call(at(id), userId),
    updatePlaylist: (userId, id, body) => call(at(id), userId, { method: 'PATCH', body }),
    deletePlaylist: (userId, id) => call(at(id), userId, { method: 'DELETE' }),
    addItem: (userId, id, body) => call(`${at(id)}/items`, userId, { method: 'POST', body }),
    moveItem: (userId, id, itemId, body) => call(at(id, itemId), userId, { method: 'PATCH', body }),
    removeItem: (userId, id, itemId) => call(at(id, itemId), userId, { method: 'DELETE' }),
    likes: (userId, page) => call(paged('/likes', page), userId),
    likedAmong: (userId, ids) =>
      call(`/likes/among?ids=${encodeURIComponent(ids.join(','))}`, userId),
    like: (userId, trackId) => call(likeOf(trackId), userId, { method: 'PUT' }),
    unlike: (userId, trackId) => call(likeOf(trackId), userId, { method: 'DELETE' }),
    follows: (userId, page) => call(paged('/follows', page), userId),
    followedAmong: (userId, ids) =>
      call(`/follows/among?ids=${encodeURIComponent(ids.join(','))}`, userId),
    follow: (userId, artistId) => call(followOf(artistId), userId, { method: 'PUT' }),
    unfollow: (userId, artistId) => call(followOf(artistId), userId, { method: 'DELETE' }),
  };
}

export function httpSocialClient(baseUrl: string, timeoutMs = 2000): SocialClient {
  const call = caller(baseUrl, timeoutMs);

  const removed = (roomId: string, personId?: string) =>
    `/rooms/${encodeURIComponent(roomId)}/removed` +
    (personId === undefined ? '' : `/${encodeURIComponent(personId)}`);

  return {
    createRoom: ({ userId, name, queuePermission }) =>
      call<Room>('/rooms', userId, {
        method: 'POST',
        body: { name, ...(queuePermission === undefined ? {} : { queuePermission }) },
      }),
    room: ({ userId, roomId }) => call<Room>(`/rooms/${encodeURIComponent(roomId)}`, userId),
    closeRoom: ({ userId, roomId }) =>
      call<null>(`/rooms/${encodeURIComponent(roomId)}`, userId, { method: 'DELETE' }),
    rotateInviteCode: ({ userId, roomId }) =>
      call<Room>(`/rooms/${encodeURIComponent(roomId)}/invite-code`, userId, { method: 'POST' }),
    removedPeople: ({ userId, roomId }) => call(removed(roomId), userId),
    removePerson: ({ userId, roomId, personId }) =>
      call(removed(roomId, personId), userId, { method: 'PUT' }),
    readmitPerson: ({ userId, roomId, personId }) =>
      call(removed(roomId, personId), userId, { method: 'DELETE' }),
    join: ({ userId, inviteCode, roomId }) =>
      call<RoomTicket>('/rooms/join', userId, {
        method: 'POST',
        body: {
          ...(inviteCode === undefined ? {} : { inviteCode }),
          ...(roomId === undefined ? {} : { roomId }),
        },
      }),
  };
}
