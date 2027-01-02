# Earshot — working notes for Claude

A music service built around **synchronized listening**: a room where everyone
hears the same second of the same track. A deliberate learning project, not a
Spotify clone — the thesis is the hard part, so the hard part is never faked.

**The one invariant:** the server owns the clock. A room publishes a small
state — `version`, `trackId`, `status`, `positionMs`, `startedAtMs` — and every
client works out its own target:

```
playing: target = positionMs + (serverNow - startedAtMs)
paused:  target = positionMs
```

Nothing is ever *told* where to be. Budget: **under 250 ms apart**, measured
rather than asserted. The decision and its alternatives are under *Core
decision: the server owns the clock* in
[docs/04](docs/04-listening-rooms-design.md) — note that it lives in that design
document rather than in an ADR, which is an inconsistency, not a signal that it
is less binding than one.

## Read this before changing anything structural

The thinking lives in the repository, not in anyone's head:

- **[docs/adr/README.md](docs/adr/README.md)** — the decision index. 37 ADRs,
  each with the options considered and *what would change this decision*. If a
  change contradicts one, the ADR is the thing to argue with first.
- **[docs/00-project-plan.md](docs/00-project-plan.md)** — the eight-week plan.
- **[docs/02-architecture-c4.md](docs/02-architecture-c4.md)** — context,
  containers, components.
- **[docs/04-listening-rooms-design.md](docs/04-listening-rooms-design.md)** —
  the sync design, plus *Implementation notes*: what shipped, what was measured,
  and what is still open. Read the implementation notes before touching rooms.
- **[docs/10-local-setup.md](docs/10-local-setup.md)** — how to run it.

## Layout

```
apps/web/           Next.js 15, React 19, Tailwind 4
services/
  identity/   TS    users, argon2id, refresh-token rotation      :4001
  bff/        TS    the only public HTTP door                    :4000
  catalog/    Go    uploads, tracks, playback tickets            :4003
                    the page moderators review on, never public  :4007
  media-worker/ Go  mediad (media origin :4002) + transcode worker
  social/     Go    rooms, the sync socket, metrics        :4004 / :9404
                    playlists, likes, follows (internal/library, no ties
                    to rooms)
  playback/   Go    the queue, where you are in it, recently played :4005
  analytics/  Go    plays, in ClickHouse, and how many there are    :4006
packages/
  tokens/           design/tokens.json -> CSS custom properties
  ui/               component library
  contracts/        OpenAPI -> generated types
  migrate/          the migration runner
pkg/                shared Go: sign, storage, ticket, metrics, meili, order, web,
                    outbox, plays
docs/               architecture, ADRs, designs
```

One Go module, rooted at the repository root. Shared Go code goes in `pkg/`,
service-private code in `services/<name>/internal/`.

## Commands

```bash
pnpm up                  # data layer (Postgres, Redis, Meili, ClickHouse)
pnpm migrate all         # every service's schema
pnpm lint                # turbo: all packages
pnpm typecheck
pnpm test                # node --test + check-css; builds the web app first
go test ./...            # needs DATABASE_URL and a real ffmpeg on PATH;
                         # without REDIS_URL, MEILI_URL and
                         # CLICKHOUSE_URL some tests skip
go test -race ./services/social/... ./pkg/...

cd apps/web
pnpm e2e                 # signing in
pnpm e2e:listen          # playing a track
pnpm e2e:library         # likes, follows, playlists; needs two tracks by one
                         # artist, named differently
pnpm e2e:queue           # a queue, carried on with on another device
pnpm e2e:album           # needs the album that docs/10 tells how to upload
pnpm e2e:access          # every page from the keyboard alone, and axe: docs/18
pnpm e2e:upload          # a file sent, over a line that breaks too, reviewed,
                         # published, renamed, hidden, taken down; brings its
                         # own music, needs UPLOADERS=* and TRUSTED_UPLOADERS not
pnpm e2e:plays           # how often a track was played; nobody else may be
                         # playing it, so not at the same time as e2e:room
pnpm e2e:search          # needs MEILI_URL, and the same two tracks,
                         # the long one of them Folk
pnpm e2e:room            # two browsers in one room

NODE_NO_WARNINGS=1 node --experimental-strip-types ops/load/run.mts rooms
                         # many people at once: docs/17
NODE_NO_WARNINGS=1 node --experimental-strip-types ops/load/queries.mts
                         # which queries are slow, over ops/load/full.sql
```

Services run from source: the TypeScript ones under
`node --experimental-strip-types`, the Go ones with `go run`. Exact invocations
and env vars: `docs/10-local-setup.md` and `.env.example`.

## House rules

- **Comments explain *why*, never *what*.** A comment that restates the code is
  deleted; a comment that records a decision, a measurement or a trap earns its
  place. This is the single most important convention in the repository.
- **Tests are written from the failure**, not from the implementation. A test
  that cannot fail for a real reason is not a test. Where a behaviour matters,
  break it on purpose and check the suite notices.
- **No mocks where the real thing fits.** Real Postgres (PGlite for speed, a
  real server in CI), real ffmpeg, a real browser, a real WebSocket.
- **TypeScript runs with no build step** (ADR-0019, Fastify not Nest). Node's
  strip-only mode cannot erase **constructor parameter properties** —
  `constructor(private readonly x: T)` fails at runtime. Write the field out.
  Relative imports carry the `.ts` extension. `exactOptionalPropertyTypes` is
  on, so an optional field is `x?: T | undefined`.
- **Secrets are at least 32 characters** and `.env.example` holds development
  values only; it is committed.
- **Design tokens are the source of truth** (`design/tokens.json`). No pure
  white anywhere — the token build fails on it (ADR-0015).
- **Do not create a pull request** unless asked.

## Traps that have already cost time

- **Playwright's Chromium has no AAC decoder.** It loads the playlist, fetches
  every segment and plays silence. Audio suites need Chrome:
  `PLAYWRIGHT_CHANNEL=chrome`.
- **Chromium's network emulation does not throttle an already-open WebSocket.**
  Measured: 0.8 ms round trip through 40 s of 400 ms emulated latency. Use
  `apps/web/e2e/lib/laggy-proxy.mjs`, which also cuts connections.
- **`next start` serves the last build.** After editing anything under
  `apps/web`, rebuild before running a browser suite.
- **`e2e:room` needs a long track** (240 s). It plays continuously while
  waiting for a client to notice a degraded link.
- **Go tests truncate the catalogue at the start of each test, not the end.**
  After a run the dev database holds whatever the last test left, so `/listen`
  can show tracks with no audio behind them. Clear and re-upload.
- **Room state is in memory unless `REDIS_URL` is set.** Without it the state
  dies with the process, and what survives a restart is the Postgres row: the
  room exists, members rejoin, it starts paused at zero (ADR-0023). With it the
  state is in Redis and outlives a pod (ADR-0025) — and the pods' wall clocks
  are now part of the sync budget.
- **`begin` must not go to a `pg.Pool`.** Each query takes whichever connection is
  free, so the parts of one transaction end up in several. One statement, or a
  client of its own (ADR-0037).
- **The limits count your own runs too** (ADR-0036). Thirty new accounts from one
  address and the browser suites are told to wait; `docs/10` says how to forget it.
- **Two pods need two ports.** `PORT` and `METRICS_ADDR` for each; the second
  one to start otherwise dies on a bind error. `e2e/lib/round-robin.mjs` is the
  balancer the browser suite uses.

## Where it stands

Built and tested end to end: accounts and sessions, upload → transcode →
publish, the catalogue and playback, and listening rooms with reconnection,
chat, names, moderation and metrics, spanning replicas through Redis; likes and
playlists; artist pages and following; search; the queue, shuffle, repeat,
cross-device resume and recently played; album pages, with an upload saying
which album it is on; how often a track was played, alone or in a room; and
genres, to narrow the catalogue and a search to; and a page to upload from, and
to rename, retag and hide what one uploaded, which goes on where it was when the
connection breaks; and a licence on every track, with whose it is and where it is
from; and a moderator who listens first, and can take a track down; and limits on how
much one person may ask for, with a policy on what a page may run; and every page
from the keyboard, though nobody has tried it with a screen reader. Not built: the
production deployment. The current edge of
the work is at the end of
`docs/04-listening-rooms-design.md`.
