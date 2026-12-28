/**
 * Playlists and likes.
 *
 * The one place where the BFF does more than forward. social-svc keeps track
 * ids and catalog-svc knows what they are, neither reads the other's tables
 * (ADR-0005), and so somebody has to put the two together. Doing it here costs
 * one more request inside the network; doing it in either service would tie
 * the two of them to each other's releases.
 */
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';

import type { CatalogClient, Track } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';
import type { LibraryClient, PageQuery } from './social-client.ts';

type Deps = {
  catalog: CatalogClient;
  library: LibraryClient;
  requireSession: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
  forward: (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => Promise<unknown>;
  markLiked: (req: FastifyRequest, tracks: Track[]) => Promise<Track[]>;
};

const title = { type: 'string', minLength: 1, maxLength: 200 } as const;
const description = { type: ['string', 'null'], maxLength: 2000 } as const;
const visibility = { type: 'string', enum: ['private', 'unlisted', 'public'] } as const;
const id = { type: 'string', format: 'uuid' } as const;
const idOrNull = { type: ['string', 'null'], format: 'uuid' } as const;

const page = {
  type: 'object',
  additionalProperties: false,
  properties: {
    cursor: { type: 'string', maxLength: 200 },
    limit: { type: 'integer', minimum: 1, maximum: 100 },
  },
} as const;

/** What catalog takes in one question. */
const BATCH = 100;

export function registerLibrary(app: FastifyInstance, deps: Deps): void {
  const { catalog, library, forward, markLiked } = deps;
  const signedIn = { preValidation: deps.requireSession };
  const withBody = (properties: object, rest: object = {}) => ({
    ...signedIn,
    schema: { body: { type: 'object', additionalProperties: false, properties, ...rest } },
  });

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
   * social-svc takes any id at all, since it cannot tell a track from a random
   * number. Whether there is such a track is asked here, before it is saved.
   */
  const ifThereIsSuchATrack = async (
    trackId: string,
    then: () => Promise<Answer<unknown>>
  ): Promise<Answer<unknown>> => {
    const track = await catalog.track(trackId);
    return track.ok ? then() : track;
  };

  /* ── playlists ─────────────────────────────────────────────────────── */

  type AtPlaylist = { playlistId: string };
  type AtItem = AtPlaylist & { itemId: string };

  app.get('/api/v1/me/playlists', { ...signedIn, schema: { querystring: page } }, (req, reply) =>
    forward(req, reply, (userId) => library.playlists(userId, req.query as PageQuery))
  );

  app.post(
    '/api/v1/playlists',
    withBody({ title, description, visibility }, { required: ['title'] }),
    (req, reply) =>
      forward(req, reply, (userId) => library.createPlaylist(userId, req.body as object))
  );

  app.get('/api/v1/playlists/:playlistId', signedIn, (req, reply) =>
    forward(req, reply, async (userId) => {
      const { playlistId } = req.params as AtPlaylist;
      const answer = await library.playlist(userId, playlistId);
      if (!answer.ok) return answer;
      const items = await withTracks(req, answer.body.items);
      return items.ok ? { ...answer, body: { ...answer.body, items: items.body } } : items;
    })
  );

  app.patch(
    '/api/v1/playlists/:playlistId',
    withBody({ title, description, visibility }, { minProperties: 1 }),
    (req, reply) =>
      forward(req, reply, (userId) =>
        library.updatePlaylist(userId, (req.params as AtPlaylist).playlistId, req.body as object)
      )
  );

  app.delete('/api/v1/playlists/:playlistId', signedIn, (req, reply) =>
    forward(req, reply, (userId) =>
      library.deletePlaylist(userId, (req.params as AtPlaylist).playlistId)
    )
  );

  app.post(
    '/api/v1/playlists/:playlistId/items',
    withBody({ trackId: id, after: idOrNull }, { required: ['trackId'] }),
    (req, reply) =>
      forward(req, reply, (userId) => {
        const { playlistId } = req.params as AtPlaylist;
        const body = req.body as { trackId: string };
        return ifThereIsSuchATrack(body.trackId, async () =>
          oneWithTrack(req, await library.addItem(userId, playlistId, body))
        );
      })
  );

  app.patch(
    '/api/v1/playlists/:playlistId/items/:itemId',
    withBody({ after: idOrNull, before: idOrNull }, { minProperties: 1 }),
    (req, reply) =>
      forward(req, reply, async (userId) => {
        const { playlistId, itemId } = req.params as AtItem;
        const moved = await library.moveItem(userId, playlistId, itemId, req.body as object);
        return oneWithTrack(req, moved);
      })
  );

  app.delete('/api/v1/playlists/:playlistId/items/:itemId', signedIn, (req, reply) =>
    forward(req, reply, (userId) => {
      const { playlistId, itemId } = req.params as AtItem;
      return library.removeItem(userId, playlistId, itemId);
    })
  );

  /* ── likes ─────────────────────────────────────────────────────────── */

  app.get('/api/v1/me/likes', { ...signedIn, schema: { querystring: page } }, (req, reply) =>
    forward(req, reply, async (userId) => {
      const answer = await library.likes(userId, req.query as PageQuery);
      if (!answer.ok) return answer;
      const items = await withTracks(req, answer.body.items.map((trackId) => ({ trackId })));
      return items.ok ? { ...answer, body: { ...answer.body, items: items.body } } : items;
    })
  );

  app.put('/api/v1/tracks/:trackId/like', signedIn, (req, reply) =>
    forward(req, reply, (userId) => {
      const { trackId } = req.params as { trackId: string };
      return ifThereIsSuchATrack(trackId, () => library.like(userId, trackId));
    })
  );

  // Not asked about first: a withdrawn track is one people should be able to
  // take off their list.
  app.delete('/api/v1/tracks/:trackId/like', signedIn, (req, reply) =>
    forward(req, reply, (userId) =>
      library.unlike(userId, (req.params as { trackId: string }).trackId)
    )
  );
}
