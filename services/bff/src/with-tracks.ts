/**
 * The one place where the BFF does more than forward. Playlists, likes and the
 * queue are lists of track ids, and catalog-svc knows what they are. None of
 * them reads another's tables (ADR-0005), and so somebody has to put the two
 * together. Doing it here costs one more request inside the network; doing it
 * in either service would tie the two of them to each other's releases.
 */
import type { FastifyRequest } from 'fastify';

import type { CatalogClient, Track } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';

/** What catalog takes in one question. */
const BATCH = 100;

export type Join = ReturnType<typeof makeJoin>;

export function makeJoin(
  catalog: CatalogClient,
  markLiked: (req: FastifyRequest, tracks: Track[]) => Promise<Track[]>
) {
  /**
   * Puts a track beside every id, and null beside the ones nobody may hear any
   * more. A catalogue that does not answer is a failure and not a null: told
   * that everything they saved is unavailable, people believe it.
   */
  const withTracks = async <T extends { trackId: string }>(
    req: FastifyRequest,
    entries: T[]
  ): Promise<Answer<(T & { track: Track | null })[]>> => {
    const ids = [...new Set(entries.map((e) => e.trackId))];
    const batches = Array.from({ length: Math.ceil(ids.length / BATCH) }, (_, i) =>
      ids.slice(i * BATCH, (i + 1) * BATCH)
    );
    const known = new Map<string, Track>();
    const answers = await Promise.all(
      batches.map(async (batch) => {
        const answer = await catalog.tracksById(batch);
        if (answer.ok) {
          for (const t of await markLiked(req, answer.body.items)) known.set(t.id, t);
        }
        return answer;
      })
    );
    for (const answer of answers) if (!answer.ok) return answer;
    return {
      ok: true,
      status: 200,
      body: entries.map((e) => ({ ...e, track: known.get(e.trackId) ?? null })),
    };
  };

  const oneWithTrack = async <T extends { trackId: string }>(
    req: FastifyRequest,
    answer: Answer<T>
  ): Promise<Answer<unknown>> => {
    if (!answer.ok) return answer;
    const full = await withTracks(req, [answer.body]);
    return full.ok ? { ...answer, body: full.body[0] } : full;
  };

  /**
   * The services behind take any id at all, since they cannot tell a track from a random
   * number. Whether there is such a track is asked here, before it is saved.
   */
  const ifThereIsSuchATrack = async (
    trackId: string,
    then: () => Promise<Answer<unknown>>
  ): Promise<Answer<unknown>> => {
    const track = await catalog.track(trackId);
    return track.ok ? then() : track;
  };

  return { withTracks, oneWithTrack, ifThereIsSuchATrack };
}
