/**
 * identity-svc over HTTP.
 *
 * Internal only: nothing here is reachable from the internet, the BFF is the
 * single public door (`docs/11-networking.md` Part 2). That is why refresh
 * tokens appear in these response bodies — it is the BFF that moves them into
 * an httpOnly cookie before anything reaches a browser.
 *
 * The routes are deliberately thin. Every one of them parses, calls one use
 * case, and shapes a response; the decisions all happened before this file.
 * If a route grows an `if` about the domain, it is in the wrong place.
 */
import Fastify, { type FastifyError, type FastifyInstance } from 'fastify';

import type { Deps } from '../app/use-cases.ts';
import { refreshSession, registerUser, renameUser, signIn, signOut } from '../app/use-cases.ts';
import type { User } from '../ports.ts';
import { problem, problemFor } from './problem.ts';

const credentials = {
  type: 'object',
  required: ['email', 'password'],
  additionalProperties: false,
  properties: {
    email: { type: 'string', minLength: 3, maxLength: 254 },
    password: { type: 'string', minLength: 1, maxLength: 256 },
    userAgent: { type: ['string', 'null'], maxLength: 500 },
  },
} as const;

// Looser than the rule, which counts after tidying and lives in the domain.
const displayName = { type: 'string', maxLength: 200 } as const;

const registration = {
  ...credentials,
  properties: { ...credentials.properties, displayName },
} as const;

const refreshBody = {
  type: 'object',
  required: ['refreshToken'],
  additionalProperties: false,
  properties: { refreshToken: { type: 'string', minLength: 1, maxLength: 500 } },
} as const;

/** One to a hundred uuids. Checked here because Postgres answers a bad one
 *  with an error, which would reach the caller as a 500. */
const IDS = '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}(,[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}){0,99}$';

const publicUser = (u: User) => ({
  id: u.id,
  email: u.email,
  displayName: u.displayName,
  emailVerified: false,
  createdAt: u.createdAt.toISOString(),
});

export function makeApp(deps: Deps): FastifyInstance {
  const app = Fastify({
    logger: false,
    // Fastify answers a malformed body with its own shape by default. Every
    // failure from this service is problem+json, including that one.
    ajv: {
      customOptions: {
        // Fastify's default is `removeAdditional: true`, which pairs with
        // `additionalProperties: false` to *silently delete* fields nobody
        // declared. That is safe — the field never reaches a use case — but
        // it is quiet in the wrong direction: a client that misspells
        // `userAgent` gets 201 and no hint that its value went nowhere.
        // Refusing says so at the first request instead of the first bug
        // report.
        removeAdditional: false,
      },
    },
  });

  app.setErrorHandler<FastifyError>((err, _req, reply) => {
    const known = problemFor(err);
    if (known) {
      return reply.code(known.status).type('application/problem+json').send(known);
    }
    if (err.validation) {
      const p = problem(422, 'validation_failed', 'That will not do', err.message);
      return reply.code(422).type('application/problem+json').send(p);
    }
    // Anything reaching here is a bug, not an answer. The client gets nothing
    // it could use to probe; the log keeps the detail.
    _req.log?.error({ err }, 'unhandled');
    const p = problem(500, 'validation_failed', 'Something went wrong');
    return reply.code(500).type('application/problem+json').send({ ...p, code: undefined });
  });

  app.setNotFoundHandler((_req, reply) => {
    const p = problem(404, 'not_found', 'No such route');
    return reply.code(404).type('application/problem+json').send(p);
  });

  app.get('/health', async () => ({ ok: true }));

  app.post('/sessions/register', { schema: { body: registration } }, async (req, reply) => {
    const body = req.body as {
      email: string;
      password: string;
      displayName?: string;
      userAgent?: string | null;
    };
    const issued = await registerUser(deps, body);
    return reply.code(201).send(issuedBody(issued));
  });

  app.post('/sessions/login', { schema: { body: credentials } }, async (req) => {
    const body = req.body as { email: string; password: string; userAgent?: string | null };
    return issuedBody(await signIn(deps, body));
  });

  app.post('/sessions/refresh', { schema: { body: refreshBody } }, async (req) => {
    const { refreshToken } = req.body as { refreshToken: string };
    const rotated = await refreshSession(deps, { refreshToken });

    // The rotation returns an id, not a user. One extra read rather than
    // widening the use case's return type for the sake of one caller.
    const user = await deps.users.findById(rotated.userId);
    if (user === null) throw new Error(`rotated a session for a user that is gone: ${rotated.userId}`);

    return {
      user: publicUser(user),
      accessToken: rotated.accessToken,
      accessExpiresAt: rotated.accessExpiresAt.toISOString(),
      refreshToken: rotated.refreshToken,
      refreshExpiresAt: rotated.refreshExpiresAt.toISOString(),
    };
  });

  app.post('/sessions/logout', { schema: { body: refreshBody } }, async (req, reply) => {
    const { refreshToken } = req.body as { refreshToken: string };
    await signOut(deps, { refreshToken });
    return reply.code(204).send();
  });

  app.get('/users/:userId', async (req, reply) => {
    const { userId } = req.params as { userId: string };
    const user = await deps.users.findById(userId);
    if (user === null) {
      const p = problem(404, 'not_found', 'No such user');
      return reply.code(404).type('application/problem+json').send(p);
    }
    return publicUser(user);
  });

  app.patch(
    '/users/:userId',
    {
      schema: {
        body: {
          type: 'object',
          required: ['displayName'],
          additionalProperties: false,
          properties: { displayName },
        },
      },
    },
    async (req, reply) => {
      const { userId } = req.params as { userId: string };
      const body = req.body as { displayName: string };
      const user = await renameUser(deps, { userId, ...body });
      if (user === null) {
        const p = problem(404, 'not_found', 'No such user');
        return reply.code(404).type('application/problem+json').send(p);
      }
      return publicUser(user);
    }
  );

  // Other people, so the answer is `Person` and never `publicUser`: an email
  // here would be handed to everybody who ever shared a room with its owner.
  app.get(
    '/users',
    {
      schema: {
        querystring: {
          type: 'object',
          required: ['ids'],
          additionalProperties: false,
          properties: { ids: { type: 'string', pattern: IDS } },
        },
      },
    },
    async (req) => {
      const { ids } = req.query as { ids: string };
      return { items: await deps.users.people(ids.split(',')) };
    }
  );

  return app;
}

function issuedBody(issued: {
  user: User;
  accessToken: string;
  accessExpiresAt: Date;
  refreshToken: string;
  refreshExpiresAt: Date;
}) {
  return {
    user: publicUser(issued.user),
    accessToken: issued.accessToken,
    accessExpiresAt: issued.accessExpiresAt.toISOString(),
    refreshToken: issued.refreshToken,
    refreshExpiresAt: issued.refreshExpiresAt.toISOString(),
  };
}
