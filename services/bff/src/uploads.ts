/**
 * Putting music in, and changing what was put in: catalog-svc's. It decides who
 * may and whose is whose.
 */
import { finished } from 'node:stream/promises';

import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';

import type { CatalogClient, NewUpload } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';
import { newUploads, type Bucket } from './limits.ts';

type Deps = {
  catalog: CatalogClient;
  requireSession: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
  forward: (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => Promise<unknown>;
  only: (of: (who: string) => Bucket) => (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
};

/** Next, in front of this, gives a request no longer than that. */
const LONGEST = 5 * 60_000;

const title = { type: 'string', minLength: 1, maxLength: 300 } as const;
const genres = {
  type: 'array',
  maxItems: 5,
  items: { type: 'string', minLength: 1, maxLength: 60 },
} as const;

/** Whether they can be together is catalog's to say, as is what licences there are. */
const rights = {
  type: 'object',
  required: ['licence'],
  additionalProperties: false,
  properties: {
    licence: { type: 'string', minLength: 1, maxLength: 40 },
    source: { type: 'string', minLength: 1, maxLength: 2000 },
    credit: { type: 'string', minLength: 1, maxLength: 300 },
  },
} as const;

export function registerUploads(app: FastifyInstance, { catalog, requireSession, forward, only }: Deps): void {
  const signedIn = { preValidation: requireSession };

  app.post(
    '/api/v1/uploads',
    {
      preValidation: [requireSession, only(newUploads)],
      schema: {
        body: {
          type: 'object',
          required: ['title', 'artist', 'rights', 'size'],
          additionalProperties: false,
          properties: {
            title,
            artist: { type: 'string', minLength: 1, maxLength: 200 },
            album: title,
            position: { type: 'integer', minimum: 1, maximum: 100 },
            genres,
            rights,
            size: { type: 'integer', minimum: 1 },
          },
        },
      },
    },
    (req, reply) => forward(req, reply, (userId) => catalog.beginUpload(userId, req.body as NewUpload))
  );

  // A scope of its own, for its own idea of a body: whatever type it says it
  // is, it is a piece of a file, and it is left in the socket for catalog's
  // client to pass on.
  app.register(async (files) => {
    files.removeAllContentTypeParsers();
    files.addContentTypeParser('*', (_req, _file, done) => done(null));

    // Whatever the answer is and whoever gives it, it waits until all has been
    // sent. In the middle it closes the connection on somebody who is not
    // listening yet, and all that they see is that it broke: then a token that
    // ran out looks like a bad line, and the part is sent with it again.
    files.addHook('onSend', async (req) => {
      req.raw.resume();
      await finished(req.raw, { signal: AbortSignal.timeout(LONGEST) }).catch(() => {});
    });

    files.put('/api/v1/uploads/:uploadId/parts/:number', signedIn, (req, reply) => {
      const { uploadId, number } = req.params as { uploadId: string; number: string };
      return forward(req, reply, (userId) =>
        catalog.sendPart({ userId, uploadId, number, file: req.raw, length: req.headers['content-length'] })
      );
    });
  });

  app.delete('/api/v1/uploads/:uploadId', signedIn, (req, reply) =>
    forward(req, reply, (userId) =>
      catalog.discardUpload(userId, (req.params as { uploadId: string }).uploadId)
    )
  );

  app.get(
    '/api/v1/me/uploads',
    {
      ...signedIn,
      schema: {
        querystring: {
          type: 'object',
          additionalProperties: false,
          properties: {
            cursor: { type: 'string', maxLength: 200 },
            limit: { type: 'integer', minimum: 1, maximum: 100 },
          },
        },
      },
    },
    (req, reply) =>
      forward(req, reply, (userId) =>
        catalog.uploads(userId, { ...(req.query as { cursor?: string; limit?: number }) })
      )
  );

  app.patch(
    '/api/v1/uploads/:uploadId',
    {
      ...signedIn,
      schema: {
        body: {
          type: 'object',
          additionalProperties: false,
          minProperties: 1,
          properties: { title, genres, rights, withdrawn: { type: 'boolean' } },
        },
      },
    },
    (req, reply) =>
      forward(req, reply, (userId) =>
        catalog.editUpload(userId, (req.params as { uploadId: string }).uploadId, req.body as object)
      )
  );
}
