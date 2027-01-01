/** The listener's own queue, their place in it, and what they played lately. */
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';

import type { Track } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';
import type { PlaybackClient, Queue } from './playback-client.ts';
import type { Join } from './with-tracks.ts';

type Deps = {
  playback: PlaybackClient;
  join: Join;
  requireSession: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
  forward: (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => Promise<unknown>;
};

const id = { type: 'string', format: 'uuid' } as const;
const idOrNull = { type: ['string', 'null'], format: 'uuid' } as const;

/**
 * The tracks in groups, each of them one artist's. A shuffle keeps an artist's
 * tracks apart, and playback-svc, which does it, does not know whose they are.
 */
function byArtist(items: { trackId: string; track: Track | null }[]): string[][] {
  const groups = new Map<string, Set<string>>();
  for (const { trackId, track } of items) {
    const artist = track?.artists[0]?.id;
    if (artist === undefined) continue;
    groups.set(artist, (groups.get(artist) ?? new Set()).add(trackId));
  }
  return [...groups.values()].map((tracks) => [...tracks]);
}

export function registerPlayback(app: FastifyInstance, deps: Deps): void {
  const { playback, forward } = deps;
  const { withTracks, oneWithTrack, ifThereIsSuchATrack } = deps.join;
  const signedIn = { preValidation: deps.requireSession };
  const withBody = (properties: object, rest: object = {}) => ({
    ...signedIn,
    schema: { body: { type: 'object', additionalProperties: false, properties, ...rest } },
  });

  const queueWithTracks = async (req: FastifyRequest, answer: Answer<Queue>) => {
    if (!answer.ok) return answer;
    const items = await withTracks(req, answer.body.items);
    return items.ok ? { ...answer, body: { ...answer.body, items: items.body } } : items;
  };

  app.get('/api/v1/queue', signedIn, (req, reply) =>
    forward(req, reply, async (userId) => queueWithTracks(req, await playback.queue(userId)))
  );

  app.put(
    '/api/v1/queue',
    withBody(
      {
        trackIds: { type: 'array', minItems: 1, maxItems: 500, items: id },
        first: { type: 'integer', minimum: 0, maximum: 499 },
      },
      { required: ['trackIds'] }
    ),
    (req, reply) =>
      forward(req, reply, async (userId) => {
        const body = req.body as { trackIds: string[] };
        // Looked up before and not after, since it may be shuffled as it is saved.
        const known = await withTracks(req, body.trackIds.map((trackId) => ({ trackId })));
        if (!known.ok) return known;
        const answer = await playback.replaceQueue(userId, {
          ...body,
          byArtist: byArtist(known.body),
        });
        if (!answer.ok) return answer;
        const tracks = new Map(known.body.map((k) => [k.trackId, k.track]));
        const items = answer.body.items.map((i) => ({ ...i, track: tracks.get(i.trackId) ?? null }));
        return { ...answer, body: { ...answer.body, items } };
      })
  );

  app.patch(
    '/api/v1/queue',
    withBody(
      {
        shuffled: { type: 'boolean' },
        repeat: { type: 'string', enum: ['off', 'all', 'one'] },
        first: id,
      },
      { anyOf: [{ required: ['shuffled'] }, { required: ['repeat'] }] }
    ),
    (req, reply) =>
      forward(req, reply, async (userId) => {
        const body = req.body as { shuffled?: boolean };
        if (!body.shuffled) return queueWithTracks(req, await playback.setMode(userId, body));
        const now = await queueWithTracks(req, await playback.queue(userId));
        if (!now.ok) return now;
        return queueWithTracks(
          req,
          await playback.setMode(userId, { ...body, byArtist: byArtist(now.body.items) })
        );
      })
  );

  app.delete('/api/v1/queue', signedIn, (req, reply) =>
    forward(req, reply, (userId) => playback.clearQueue(userId))
  );

  app.post(
    '/api/v1/queue/items',
    withBody({ trackId: id, after: idOrNull }, { required: ['trackId'] }),
    (req, reply) =>
      forward(req, reply, (userId) => {
        const body = req.body as { trackId: string };
        return ifThereIsSuchATrack(body.trackId, async () =>
          oneWithTrack(req, await playback.addItem(userId, body))
        );
      })
  );

  type AtItem = { itemId: string };

  app.patch(
    '/api/v1/queue/items/:itemId',
    withBody({ after: idOrNull, before: idOrNull }, { minProperties: 1 }),
    (req, reply) =>
      forward(req, reply, async (userId) =>
        oneWithTrack(
          req,
          await playback.moveItem(userId, (req.params as AtItem).itemId, req.body as object)
        )
      )
  );

  app.delete('/api/v1/queue/items/:itemId', signedIn, (req, reply) =>
    forward(req, reply, (userId) => playback.removeItem(userId, (req.params as AtItem).itemId))
  );

  app.get('/api/v1/playback/state', signedIn, (req, reply) =>
    forward(req, reply, async (userId) => {
      const answer = await playback.state(userId);
      if (!answer.ok || answer.body.item === null) return answer;
      const item = await oneWithTrack(req, { ...answer, body: answer.body.item });
      return item.ok ? { ...answer, body: { ...answer.body, item: item.body } } : item;
    })
  );

  app.put(
    '/api/v1/playback/state',
    withBody(
      {
        deviceId: id,
        itemId: id,
        positionMs: { type: 'integer', minimum: 0 },
        isPlaying: { type: 'boolean' },
        finished: { type: 'boolean' },
        take: { type: 'boolean' },
      },
      { required: ['deviceId', 'itemId', 'positionMs', 'isPlaying'] }
    ),
    (req, reply) =>
      forward(req, reply, (userId) => playback.report(userId, req.body as object))
  );

  app.get(
    '/api/v1/me/recently-played',
    {
      ...signedIn,
      schema: {
        querystring: {
          type: 'object',
          additionalProperties: false,
          properties: { limit: { type: 'integer', minimum: 1, maximum: 100 } },
        },
      },
    },
    (req, reply) =>
      forward(req, reply, async (userId) => {
        const answer = await playback.recent(userId, (req.query as { limit?: number }).limit);
        if (!answer.ok) return answer;
        const items = await withTracks(req, answer.body.trackIds.map((trackId) => ({ trackId })));
        if (!items.ok) return items;
        // Left out if withdrawn. Nobody arranged this list, so nobody misses a
        // line in it, and there is nothing to be done with one.
        const heard = items.body.flatMap(({ track }) => (track === null ? [] : [track]));
        return { ...answer, body: { items: heard, nextCursor: null } };
      })
  );
}
