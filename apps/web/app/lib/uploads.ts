import type { Rights } from './licences.ts';

/** What somebody has sent, and what its state is called. */
export type Upload = {
  id: string;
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
  /** While it is `uploading`. */
  sending?: Sending;
};

/** How far a file has come that is sent in parts. */
export type Sending = {
  size: number;
  partSize: number;
  arrived: { number: number; sha256: string }[];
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
  return {
    uploading: 'Unfinished',
    received: 'Waiting',
    transcoding: 'Processing',
    reviewing: 'In review',
    failed: 'Failed',
    rejected: 'Not accepted',
    taken_down: 'Taken down',
  }[u.status];
}

const partOf = (file: Blob, { partSize }: Sending, number: number) =>
  file.slice((number - 1) * partSize, number * partSize);

export function shareThere({ size, partSize, arrived }: Sending): number {
  const there = arrived.map(({ number }) => Math.min(partSize, size - (number - 1) * partSize));
  return there.reduce((sum, bytes) => sum + bytes, 0) / size;
}

async function sha256(part: Blob): Promise<string | null> {
  // Not there on a page that came over plain http, other than from localhost.
  if (globalThis.crypto?.subtle === undefined) return null;
  const sum = await crypto.subtle.digest('SHA-256', await part.arrayBuffer());
  return Array.from(new Uint8Array(sum), (b) => b.toString(16).padStart(2, '0')).join('');
}

/**
 * The parts that are not there, or are of something else. A song exported again
 * has the same name and length, and half of each would be published as one.
 */
async function missingOf(file: Blob, sending: Sending): Promise<number[]> {
  const sums = new Map(sending.arrived.map((p) => [p.number, p.sha256]));
  const missing = [];
  for (let n = 1; (n - 1) * sending.partSize < sending.size; n++) {
    const there = sums.get(n);
    if (there === undefined || there !== (await sha256(partOf(file, sending, n)))) missing.push(n);
  }
  return missing;
}

/** An answer that sending it again will not change. */
export class Refused extends Error {}

/**
 * Sends what is missing, one part after the other, and a part that did not get
 * there until it does. Two at once would only share the line between them, and
 * the line is what is slow.
 */
export async function sendParts(
  file: Blob,
  sending: Sending,
  how: {
    put: (number: number, part: Blob, onSent: (share: number) => void) => Promise<Response>;
    onShare: (share: number) => void;
    /** Before the next try, after so many that failed. */
    pause: (tries: number) => Promise<void>;
    signal: AbortSignal;
  }
): Promise<void> {
  const missing = await missingOf(file, sending);
  let there = sending.size - missing.reduce((sum, n) => sum + partOf(file, sending, n).size, 0);
  for (const number of missing) {
    const part = partOf(file, sending, number);
    for (let tries = 0; ; tries++) {
      how.signal.throwIfAborted();
      how.onShare(there / sending.size);
      const res = await how
        .put(number, part, (sent) => how.onShare((there + sent * part.size) / sending.size))
        .catch(() => null);
      if (res?.ok) break;
      // All of it is there: the last part arrived, and the answer to it did not.
      if (res?.status === 409) return;
      if (res && res.status < 500 && res.status !== 408 && res.status !== 429) {
        const problem = (await res.json().catch(() => ({}))) as { title?: string };
        throw new Refused(problem.title ?? 'That did not work.');
      }
      how.signal.throwIfAborted();
      await how.pause(tries);
    }
    there += part.size;
  }
}
