/**
 * Playlists, likes and follows: social-svc's, with what they are from
 * catalog-svc.
 */
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';

import type { CatalogClient } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';
import type { LibraryClient, PageQuery } from './social-client.ts';
import type { Join } from './with-tracks.ts';

type Deps = {
  library: LibraryClient;
  catalog: CatalogClient;
  requireSession: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
  forward: (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => Promise<unknown>;
  join: Join;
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

export function registerLibrary(app: FastifyInstance, deps: Deps): void {
  const { library, catalog, forward } = deps;
  const { withTracks, oneWithTrack, ifThereIsSuchATrack } = deps.join;
  const signedIn = { preValidation: deps.requireSession };
  const withBody = (properties: object, rest: object = {}) => ({
    ...signedIn,
    schema: { body: { type: 'object', additionalProperties: false, properties, ...rest } },
  });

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

  /* ── follows ───────────────────────────────────────────────────────── */

  type AtArtist = { artistId: string };

  app.get('/api/v1/me/following', { ...signedIn, schema: { querystring: page } }, (req, reply) =>
    forward(req, reply, async (userId) => {
      const answer = await library.follows(userId, req.query as PageQuery);
      if (!answer.ok || answer.body.items.length === 0) return answer;
      const artists = await catalog.artistsById(answer.body.items);
      if (!artists.ok) return artists;
      const known = new Map(artists.body.items.map((a) => [a.id, { ...a, followed: true }]));
      const items = answer.body.items.map((artistId) => ({
        artistId,
        artist: known.get(artistId) ?? null,
      }));
      return { ...answer, body: { ...answer.body, items } };
    })
  );

  app.put('/api/v1/artists/:artistId/follow', signedIn, (req, reply) =>
    forward(req, reply, async (userId) => {
      const { artistId } = req.params as AtArtist;
      const artist = await catalog.artist(artistId);
      return artist.ok ? library.follow(userId, artistId) : artist;
    })
  );

  // Not asked about first, for the same reason as a like.
  app.delete('/api/v1/artists/:artistId/follow', signedIn, (req, reply) =>
    forward(req, reply, (userId) => library.unfollow(userId, (req.params as AtArtist).artistId))
  );
}
