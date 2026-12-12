# ADR-0019: Fastify for the HTTP layer, not NestJS

**Status:** Accepted · **Date:** 2026-12-12
**Supersedes:** the framework choice inside [ADR-0002](0002-backend-stack.md).
Go for the core services, TypeScript for `bff`, `identity-svc` and `web` is
unchanged. Only "(NestJS)" is.

## Context

ADR-0002 chose NestJS for both TypeScript services, on this reasoning:

> `identity-svc` in NestJS leverages a mature auth ecosystem (Passport,
> argon2, guards) rather than reimplementing session handling in Go.

Seven weeks later that sentence describes a decision whose premise is gone,
for two separate reasons.

**The ecosystem it was buying has already been written.** Password hashing,
session families, refresh-token rotation with reuse detection and a timing-safe
sign-in path are in `src/domain` and `src/app`, framework-free, under 24 tests
on two database engines. Passport would now be a second implementation of
something finished, and `guards` is a word for an `if` statement that already
exists in the use cases.

**And it conflicts with how the service actually runs.** NestJS resolves its
dependency injection from decorator metadata, which needs TypeScript's
`emitDecoratorMetadata`, which needs a compile step. This service runs
straight from source under Node's `--experimental-strip-types`, which
explicitly cannot emit that metadata. Adopting Nest means adding a build step
and `reflect-metadata` to a service deliberately built without either.

## Options considered

| | For | Against |
|---|---|---|
| **Fastify** ⭐ | Mature and boring. No decorators, so no build step. JSON Schema validation is built in, and the OpenAPI description we already have *is* JSON Schema | One more dependency than the standard library |
| NestJS (ADR-0002) | Structure for a large team; the ecosystem | A build step and a DI container bought for a domain layer that already has neither, and neither is wanted |
| Hono | Smaller still, web-standard `Request`/`Response` | Thinner ecosystem; validation is a separate choice |
| `node:http` alone | Zero dependencies | Routing, body parsing and validation all hand-rolled — work with no learning in it |

## Decision

**Fastify**, for `identity-svc` and for `bff`.

Requests and responses are validated against JSON Schema, and those schemas
come from the same description the frontend's types are generated from
(`packages/contracts`). The contract therefore stops being documentation and
becomes something the server enforces at run time.

## Consequences

- No build step anywhere in the TypeScript services. `node --experimental-strip-types`
  runs the source, in development, in tests and in production.
- Fastify's `app.inject()` dispatches a request without opening a socket, so
  HTTP tests run in-process, with no port, no flakiness and no teardown. They
  are as fast as the unit tests and test the real routing, parsing, status
  codes and headers.
- Structure that Nest would have imposed has to be chosen instead: one file
  per route group, `Deps` passed explicitly, no container. That matches
  `docs/07-layers-and-ddd.md`, which already says the application layer takes
  its dependencies as an argument.
- If `bff` later grows past what plain composition handles, this is reversible
  — the domain and application layers never learn which framework is in front
  of them, which is the whole reason they were written that way.

## What this does not change

Go still owns `social-svc` for the WebSocket hub, and that reasoning in
ADR-0002 stands untouched: thousands of mostly-idle connections are a
goroutine problem, not an event-loop one.
