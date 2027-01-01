/**
 * Putting music in, and changing what was put in: catalog-svc's. It decides who
 * may and whose is whose.
 */
import type { FastifyInstance, FastifyReply, FastifyRequest } from 'fastify';

import type { CatalogClient, Sent } from './catalog-client.ts';
import type { Answer } from './identity-client.ts';

type Deps = {
  catalog: CatalogClient;
  requireSession: (req: FastifyRequest, reply: FastifyReply) => Promise<unknown>;
  forward: (
    req: FastifyRequest,
    reply: FastifyReply,
    then: (userId: string) => Promise<Answer<unknown>>
  ) => Promise<unknown>;
};

const title = { type: 'string', minLength: 1, maxLength: 300 } as const;
const genres = {
  type: 'array',
  maxItems: 5,
  items: { type: 'string', minLength: 1, maxLength: 60 },
} as const;

export function registerUploads(app: FastifyInstance, { catalog, requireSession, forward }: Deps): void {
  const signedIn = { preValidation: requireSession };

  // A scope of its own, for its own idea of a body: whatever type it says it
  // is, it is a file, and it is left in the socket for catalog's client to pass
  // on. Read here it would be half a gigabyte of this process for each sender.
  app.register(async (files) => {
    files.removeAllContentTypeParsers();
    files.addContentTypeParser('*', (_req, _file, done) => done(null));
    files.post(
      '/api/v1/uploads',
      {
        ...signedIn,
        schema: {
          querystring: {
            type: 'object',
            required: ['title', 'artist'],
            additionalProperties: false,
            properties: {
              title,
              artist: { type: 'string', minLength: 1, maxLength: 200 },
              album: title,
              position: { type: 'integer', minimum: 1, maximum: 100 },
              genre: genres,
            },
          },
        },
      },
      (req, reply) =>
        forward(req, reply, (userId) =>
          catalog.upload({
            userId,
            about: { ...(req.query as Sent['about']) },
            file: req.raw,
            length: req.headers['content-length'],
          })
        )
    );
  });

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
          properties: { title, genres, withdrawn: { type: 'boolean' } },
        },
      },
    },
    (req, reply) =>
      forward(req, reply, (userId) =>
        catalog.editUpload(userId, (req.params as { uploadId: string }).uploadId, req.body as object)
      )
  );
}
