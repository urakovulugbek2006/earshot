/**
 * How the BFF reaches catalog-svc.
 *
 * Same shape as the identity client, and for the same reason: a port, so a
 * test can put the real service behind it without a socket.
 *
 * Note what this client does NOT do: it does not read the `catalog` schema.
 * Nothing outside catalog-svc does (ADR-0005), and a BFF with a database
 * connection would be the first and worst exception.
 */
import { request } from 'node:http';
import { json } from 'node:stream/consumers';
import type { Readable } from 'node:stream';
import { finished } from 'node:stream/promises';

import type { Answer } from './identity-client.ts';

export type Artist = {
  id: string;
  name: string;
  /** Not catalog's, like `liked` below. */
  followed?: boolean;
};
export type TrackArtist = Artist & { role: 'primary' | 'featured' };

export type Album = {
  id: string;
  title: string;
  kind: 'album' | 'ep' | 'single';
  artist: Artist;
};

export type Genre = { id: string; name: string };

export type Track = {
  id: string;
  title: string;
  position: number;
  durationMs: number;
  album: Album;
  artists: TrackArtist[];
  /** Not catalog's. Put there by the BFF, for whoever is asking. */
  liked?: boolean;
  /** Not catalog's either, and the same for everybody. */
  plays?: number;
};

/** Its tracks in the order they are on it. Those that were withdrawn are not there. */
export type AlbumDetail = Album & { tracks: Track[] };
export type AlbumPage = { items: Album[]; nextCursor: string | null };
export type TrackPage = { items: Track[]; nextCursor: string | null };

export type SearchKind = 'track' | 'artist' | 'album' | 'playlist';
export type SearchQuery = { q: string; kind?: SearchKind | undefined; genre?: string | undefined; limit?: number | undefined };
export type CatalogFound = { tracks: Track[]; artists: Artist[]; albums: Album[] };

export type PlaybackTicket = {
  trackId: string;
  playlistUrl: string;
  expiresAt: string;
  renditions: { bitrateKbps: number; segmentSeconds: number }[];
};

export type Upload = {
  id: string;
  /** What the track is called now, if it has become one. */
  title: string;
  artist: string;
  album?: string;
  position?: number;
  genres: string[];
  status: 'received' | 'transcoding' | 'published' | 'failed';
  failureReason?: string;
  trackId?: string;
  withdrawn: boolean;
  createdAt: string;
};
export type UploadPage = { items: Upload[]; nextCursor: string | null; mayUpload: boolean };

export type Sent = {
  userId: string;
  about: { title: string; artist: string; album?: string; position?: number; genre?: string[] };
  file: Readable;
  /** As the sender gives it. Catalog counts for itself. */
  length: string | undefined;
};

export interface CatalogClient {
  /** The ones with something to hear, those with the most of it first. */
  genres(): Promise<Answer<{ items: Genre[] }>>;
  listTracks(query: { cursor?: string; limit?: number; genre?: string }): Promise<Answer<TrackPage>>;
  /** The published ones among these, up to a hundred at a time, in any order. */
  tracksById(trackIds: string[]): Promise<Answer<TrackPage>>;
  artist(artistId: string): Promise<Answer<Artist>>;
  /** Newest first, and those they are only featured on too. */
  artistTracks(artistId: string, query: { cursor?: string; limit?: number }): Promise<Answer<TrackPage>>;
  /** Newest first, and without their singles. */
  artistAlbums(artistId: string, query: { cursor?: string; limit?: number }): Promise<Answer<AlbumPage>>;
  album(albumId: string): Promise<Answer<AlbumDetail>>;
  /** The ones among these with something to hear, up to a hundred, in any order. */
  artistsById(artistIds: string[]): Promise<Answer<{ items: Artist[] }>>;
  search(query: SearchQuery): Promise<Answer<CatalogFound>>;
  /** Newest first, and whether they may send any more. */
  uploads(userId: string, query: { cursor?: string; limit?: number }): Promise<Answer<UploadPage>>;
  upload(sent: Sent): Promise<Answer<Upload>>;
  editUpload(userId: string, uploadId: string, changes: object): Promise<Answer<Upload>>;
  track(trackId: string): Promise<Answer<Track>>;
  playback(trackId: string): Promise<Answer<PlaybackTicket>>;
}

/**
 * Passes a file on as it comes in.
 *
 * Not `fetch`, for the sake of one header. With `Expect: 100-continue` catalog
 * is asked first and the file goes only once it says go on, so one it refuses
 * (too large, nobody invited them) is never sent to it.
 */
function passOn(baseUrl: string, { userId, about, file, length }: Sent, idleMs: number): Promise<Answer<Upload>> {
  const query = new URLSearchParams();
  for (const [name, said] of Object.entries(about)) {
    for (const one of [said].flat()) query.append(name, String(one));
  }
  return new Promise((resolve, reject) => {
    const to = request(new URL(`/uploads?${query}`, baseUrl), {
      method: 'POST',
      headers: {
        'x-earshot-user': userId,
        expect: '100-continue',
        ...(length === undefined ? {} : { 'content-length': length }),
      },
      // Of silence, and not in all: a file takes as long as the phone it is on.
      timeout: idleMs,
    });
    // Whatever is left of it is read and dropped, and answered only then. An
    // answer in the middle closes the connection on somebody who is still
    // sending, and all that they see is that it broke.
    const noMore = () => {
      file.unpipe(to);
      file.resume();
      return finished(file, { signal: AbortSignal.timeout(idleMs) }).catch(() => {});
    };
    const goneAway = () => {
      if (!file.readableEnded) to.destroy(new Error('whoever was sending it went away'));
    };
    file.once('error', goneAway);
    file.once('close', goneAway);
    to.once('continue', () => file.pipe(to));
    to.once('timeout', () => to.destroy(new Error('catalog-svc went quiet')));
    to.on('error', (err) => void noMore().then(() => reject(err)));
    to.once('response', async (res) => {
      const [body] = await Promise.all([json(res).catch(() => null), noMore()]);
      if (!to.writableFinished) to.destroy();
      const status = res.statusCode ?? 502;
      resolve(
        status < 300 ? { ok: true, status, body: body as Upload } : { ok: false, status, problem: body }
      );
    });
  });
}

export function httpCatalogClient(
  baseUrl: string,
  timeoutMs = 2000,
  uploadIdleMs = 60_000
): CatalogClient {
  const call = async <T>(path: string, asked: { userId?: string; change?: object } = {}): Promise<Answer<T>> => {
    // Every call bounded. A BFF that waits forever takes the whole site down
    // with one slow dependency (docs/11-networking.md, Part 5).
    const res = await fetch(new URL(path, baseUrl), {
      ...(asked.change === undefined ? {} : { method: 'PATCH', body: JSON.stringify(asked.change) }),
      headers: {
        accept: 'application/json',
        ...(asked.userId === undefined ? {} : { 'x-earshot-user': asked.userId }),
      },
      signal: AbortSignal.timeout(timeoutMs),
    });
    const body = await res.json().catch(() => null);
    return res.ok
      ? { ok: true, status: res.status, body: body as T }
      : { ok: false, status: res.status, problem: body };
  };

  const paged = <T = TrackPage>(
    path: string,
    { cursor, limit, genre }: { cursor?: string; limit?: number; genre?: string },
    userId?: string
  ) => {
    const q = new URLSearchParams();
    if (cursor) q.set('cursor', cursor);
    if (limit !== undefined) q.set('limit', String(limit));
    if (genre) q.set('genre', genre);
    const query = q.toString();
    return call<T>(`${path}${query ? `?${query}` : ''}`, userId === undefined ? {} : { userId });
  };

  return {
    genres: () => call('/genres'),
    listTracks: (query) => paged('/tracks', query),
    artist: (artistId) => call<Artist>(`/artists/${encodeURIComponent(artistId)}`),
    artistTracks: (artistId, query) =>
      paged(`/artists/${encodeURIComponent(artistId)}/tracks`, query),
    artistAlbums: (artistId, query) =>
      paged<AlbumPage>(`/artists/${encodeURIComponent(artistId)}/albums`, query),
    album: (albumId) => call<AlbumDetail>(`/albums/${encodeURIComponent(albumId)}`),
    artistsById: (artistIds) => call(`/artists?ids=${encodeURIComponent(artistIds.join(','))}`),
    tracksById: (trackIds) => call<TrackPage>(`/tracks?ids=${encodeURIComponent(trackIds.join(','))}`),
    search: ({ q, kind, genre, limit }) => {
      const query = new URLSearchParams({ q });
      if (kind !== undefined) query.set('kind', kind);
      if (genre !== undefined) query.set('genre', genre);
      if (limit !== undefined) query.set('limit', String(limit));
      return call<CatalogFound>(`/search?${query}`);
    },
    uploads: (userId, query) => paged<UploadPage>('/uploads', query, userId),
    upload: (sent) => passOn(baseUrl, sent, uploadIdleMs),
    editUpload: (userId, uploadId, change) =>
      call(`/uploads/${encodeURIComponent(uploadId)}`, { userId, change }),
    track: (trackId) => call<Track>(`/tracks/${encodeURIComponent(trackId)}`),
    playback: (trackId) => call<PlaybackTicket>(`/tracks/${encodeURIComponent(trackId)}/playback`),
  };
}
