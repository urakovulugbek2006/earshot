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

/** On what terms a track is here. */
export type RightsSaid = {
  licence: string;
  /** The page it was taken from. Without one it is the uploader's own. */
  source?: string;
  credit?: string;
};
export type Rights = RightsSaid & { name: string; url?: string };

export type Track = {
  id: string;
  title: string;
  position: number;
  durationMs: number;
  album: Album;
  artists: TrackArtist[];
  /** Absent for what was here before it was asked. */
  rights?: Rights;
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
  rights?: Rights;
  status: 'uploading' | 'received' | 'transcoding' | 'reviewing' | 'published' | 'failed' | 'rejected' | 'taken_down';
  failureReason?: string;
  trackId?: string;
  withdrawn: boolean;
  createdAt: string;
  /** While it is `uploading`. */
  sending?: { size: number; partSize: number; arrived: { number: number; sha256: string }[] };
};
export type UploadPage = { items: Upload[]; nextCursor: string | null; mayUpload: boolean; reviewed: boolean };

export type NewUpload = {
  title: string;
  artist: string;
  album?: string;
  position?: number;
  genres?: string[];
  rights: RightsSaid;
  size: number;
};

export type SentPart = {
  userId: string;
  uploadId: string;
  number: string;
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
  beginUpload(userId: string, about: NewUpload): Promise<Answer<Upload>>;
  /** With the last of them, it is on its way to being a track. */
  sendPart(part: SentPart): Promise<Answer<Upload>>;
  /** Only while it is not all there. */
  discardUpload(userId: string, uploadId: string): Promise<Answer<null>>;
  editUpload(userId: string, uploadId: string, changes: object): Promise<Answer<Upload>>;
  track(trackId: string): Promise<Answer<Track>>;
  playback(trackId: string): Promise<Answer<PlaybackTicket>>;
}

/**
 * Passes a part of a file on as it comes in.
 *
 * Not `fetch`, for the sake of one header. With `Expect: 100-continue` catalog
 * is asked first and the part goes only once it says go on, so one it refuses is
 * never sent to it.
 */
function passOn(to: URL, { userId, file, length }: SentPart, idleMs: number): Promise<Answer<Upload>> {
  return new Promise((resolve, reject) => {
    const onward = request(to, {
      method: 'PUT',
      headers: {
        'x-earshot-user': userId,
        expect: '100-continue',
        ...(length === undefined ? {} : { 'content-length': length }),
      },
      // Of silence, and not in all: a part takes as long as the phone it is on.
      timeout: idleMs,
    });
    const goneAway = () => {
      if (!file.readableEnded) onward.destroy(new Error('whoever was sending it went away'));
    };
    file.once('error', goneAway);
    file.once('close', goneAway);
    onward.once('continue', () => file.pipe(onward));
    onward.once('timeout', () => onward.destroy(new Error('catalog-svc went quiet')));
    onward.on('error', (err) => {
      file.unpipe(onward);
      reject(err);
    });
    onward.once('response', async (res) => {
      file.unpipe(onward);
      const body = await json(res).catch(() => null);
      if (!onward.writableFinished) onward.destroy();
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
  const call = async <T>(path: string, asked: { userId?: string; method?: 'POST' | 'DELETE'; change?: object } = {}): Promise<Answer<T>> => {
    // Every call bounded. A BFF that waits forever takes the whole site down
    // with one slow dependency (docs/11-networking.md, Part 5).
    const res = await fetch(new URL(path, baseUrl), {
      ...(asked.method === undefined ? {} : { method: asked.method }),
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
    beginUpload: (userId, { genres, rights, ...about }) => {
      const query = new URLSearchParams();
      for (const [name, said] of Object.entries({ ...about, ...rights })) query.append(name, String(said));
      for (const genre of genres ?? []) query.append('genre', genre);
      return call(`/uploads?${query}`, { userId, method: 'POST' });
    },
    sendPart: (part) =>
      passOn(
        new URL(`/uploads/${encodeURIComponent(part.uploadId)}/parts/${encodeURIComponent(part.number)}`, baseUrl),
        part,
        uploadIdleMs
      ),
    discardUpload: (userId, uploadId) =>
      call(`/uploads/${encodeURIComponent(uploadId)}`, { userId, method: 'DELETE' }),
    editUpload: (userId, uploadId, change) =>
      call(`/uploads/${encodeURIComponent(uploadId)}`, { userId, change }),
    track: (trackId) => call<Track>(`/tracks/${encodeURIComponent(trackId)}`),
    playback: (trackId) => call<PlaybackTicket>(`/tracks/${encodeURIComponent(trackId)}/playback`),
  };
}
