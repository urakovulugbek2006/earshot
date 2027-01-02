/** Tracks, playlists, and the arithmetic of moving one thing among others. */
import type { Rights } from './licences.ts';

export type Artist = { id: string; name: string; followed?: boolean };
export type Genre = { id: string; name: string };
export type Album = {
  id: string;
  title: string;
  kind: 'album' | 'ep' | 'single';
  artist: Artist;
};
export type Track = {
  id: string;
  title: string;
  position: number;
  durationMs: number;
  album: Album;
  artists: (Artist & { role: string })[];
  /** Absent for what was here before it was asked. */
  rights?: Rights;
  /** Absent when signed out, or when the library did not answer. */
  liked?: boolean;
  /** On an artist's page and an album's, when it is known. */
  plays?: number;
};
export type Page<T> = { items: T[]; nextCursor: string | null };

export type Playlist = {
  id: string;
  ownerId: string;
  title: string;
  description: string | null;
  visibility: 'private' | 'unlisted' | 'public';
  trackCount: number;
};
/** In a playlist or in the queue. `track` is null for one withdrawn: it keeps its place. */
export type Item = { id: string; trackId: string; track: Track | null };
export const isPlayable = <T extends { track: Track | null }>(i: T): i is T & { track: Track } =>
  i.track !== null;

export const mmss = (ms: number) => {
  const total = Math.round(ms / 1000);
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
};

/** The list with one item taken out and put back at `to`. */
export function moved<T>(items: readonly T[], from: number, to: number): T[] {
  const out = [...items];
  out.splice(to, 0, ...out.splice(from, 1));
  return out;
}

/**
 * Who an item is between, which is how the server is told where it went. Not
 * its index: somebody else's tab may have a different list by now, and "after
 * that one" still means something there when "at 4" does not.
 */
export function neighbours(items: readonly { id: string }[], id: string) {
  const at = items.findIndex((i) => i.id === id);
  return { after: items[at - 1]?.id ?? null, before: items[at + 1]?.id ?? null };
}

/**
 * How the queue is played. playback-svc keeps both. It does the shuffling as
 * well, so that the order is the same on every device, and the repeating is
 * done here, by the one that hears a track end.
 */
export type Mode = { shuffled: boolean; repeat: 'off' | 'all' | 'one' };

/**
 * The next one down that can be played, passing over the withdrawn. Round and
 * round if asked, and then a track with nothing else beside it follows itself.
 */
export function nextPlayable<T extends { track: Track | null }>(
  items: readonly T[],
  isCurrent: (item: T) => boolean,
  round = false
): (T & { track: Track }) | undefined {
  const at = items.findIndex(isCurrent);
  if (at === -1) return undefined;
  return [...items.slice(at + 1), ...(round ? items.slice(0, at + 1) : [])].find(isPlayable);
}

/** What playback-svc takes. */
export const MOST_IN_QUEUE = 500;

/**
 * Up to as many tracks as a queue holds, with the one at `at` among them. What
 * follows it matters more than what came before.
 */
export function queueFrom<T>(tracks: readonly T[], at: number, most = MOST_IN_QUEUE): { tracks: T[]; at: number } {
  const from = Math.max(0, Math.min(at, tracks.length - most));
  return { tracks: tracks.slice(from, from + most), at: at - from };
}
