/** What somebody has sent, and what its state is called. */
export type Upload = {
  id: string;
  title: string;
  artist: string;
  album?: string;
  position?: number;
  genres: string[];
  status: 'received' | 'transcoding' | 'published' | 'failed';
  failureReason?: string;
  trackId?: string;
  withdrawn: boolean;
};

export const MOST_GENRES = 5;
/** What catalog-svc takes. Said here as well, before half a gigabyte is sent to find out. */
export const MOST_BYTES = 512 * 2 ** 20;

/** "folk, Pop ,,folk" is two of them. */
export function genresIn(typed: string): string[] {
  const known = new Map<string, string>();
  for (const said of typed.split(',')) {
    const genre = said.trim().replace(/\s+/g, ' ');
    const key = genre.toLowerCase();
    if (genre !== '' && !known.has(key)) known.set(key, genre);
  }
  return [...known.values()];
}

export const isOnItsWay = (u: Upload) => u.status === 'received' || u.status === 'transcoding';

/**
 * The list with its top read again. What is further down stays, since somebody
 * may have asked for it.
 */
export function readAgain(had: readonly Upload[], top: readonly Upload[]): Upload[] {
  const again = new Set(top.map((u) => u.id));
  return [...top, ...had.filter((u) => !again.has(u.id))];
}

export function stateOf(u: Upload): string {
  if (u.status === 'published') return u.withdrawn ? 'Hidden' : 'Published';
  return { received: 'Waiting', transcoding: 'Processing', failed: 'Failed' }[u.status];
}
