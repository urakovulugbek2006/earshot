# Running Earshot locally

## Prerequisites

| Tool | Version | Why |
|---|---|---|
| Node | 22+ | the web app, BFF and identity service |
| pnpm | 10+ | workspaces across the monorepo |
| Go | 1.25+ | catalog, playback, social, media-worker, analytics |
| Docker + Compose | recent | the six data stores |

```bash
corepack enable          # gives you the pnpm version this repo pins
pnpm install
cp .env.example .env
```

## Docker Hub rate limits — read this before the first `up`

**Unauthenticated Docker Hub pulls are rate-limited.** You will hit it, and the
error does not look like a quota problem:

```
toomanyrequests: You have reached your unauthenticated pull rate limit.
```

Run `docker login` once with any free Docker Hub account and it goes away.

It matters for more than convenience:

- **CI will hit the same limit**, from a shared runner IP, far sooner than you
  will. When CI starts pulling images (week 2 integration tests with
  testcontainers, week 8 deploys), it needs either a registry login in secrets
  or images mirrored somewhere without a limit.
- Mirrors that do not rate-limit — AWS ECR Public
  (`public.ecr.aws/docker/library/...`), `quay.io`, GitHub Container Registry —
  are the usual answer. Worth deciding before week 8 rather than during it.

Every tag is pinned. There used to be an exception — MinIO, whose tags are
timestamps — and it is gone along with the service: the open-source MinIO
server was archived upstream and the image stopped receiving security
updates ([ADR-0020](adr/0020-object-storage.md)).

## Start the data layer

```bash
pnpm up            # docker compose up -d
docker compose ps  # all six should report healthy or running
pnpm down
```

### Without Docker

Docker is not always available — the cloud container this was partly built in
has the CLI but no daemon. Postgres and Redis install directly:

```bash
sudo apt-get install -y postgresql-16 redis-server
sudo pg_ctlcluster 16 main start
redis-server --daemonize yes

sudo -u postgres psql -c "create role earshot login password 'earshot_dev_only' superuser;"
sudo -u postgres createdb -O earshot earshot
```

That covers everything needed up to week 5, and ClickHouse is for the play
counts alone.

Redpanda and ClickHouse publish apt repositories, so they install without
Docker too. Docker is still the better choice locally: five services with
pinned versions, one `up`, one `down`, and nothing left on the host
afterwards. Ubuntu's own `clickhouse-server` package is from 2018 and not
worth using.

Media no longer needs a server at all. Transcoded audio is written to a
directory through the storage port ([ADR-0020](adr/0020-object-storage.md)),
so there is nothing to install for it.

| Service | Port | What it is for |
|---|---|---|
| PostgreSQL | 5432 | Source of truth. One schema per service, no cross-schema reads (ADR-0005) |
| Redis | 6379 | Sessions, token denylist, playback queue, room state, presence, rate limits |
| Meilisearch | 7700 | Search projection, built from the event log (ADR-0007) |
| Redpanda | 9092 / 9644 | Kafka API · the outbox relay publishes here |
| ClickHouse | 8123 / 9000 | Play events and artist analytics |

ClickHouse has its usual 9000 back. It was remapped to 9009 only because
MinIO held that port, and MinIO is gone.

## Migrations

```bash
export DATABASE_URL=postgres://earshot:earshot_dev_only@127.0.0.1:5432/earshot
pnpm migrate all          # or: pnpm migrate catalog
```

Each service owns its own migrations and its own schema (ADR-0005), and
`packages/migrate` is the one runner they share. It applies `.sql` files in
lexical order, records a checksum of each, wraps each in a transaction, and
**refuses to run if an already-applied file has changed** — editing an applied
migration works on the machine where the change is also in the database and
silently does nothing on the server where it is not.

Order between services does not matter, because no schema holds a foreign key
into another. There is one ledger for the whole database, so migration
filenames must be unique across services; the runner says so plainly rather
than reporting a confusing checksum mismatch if two collide.

## Tests and the two database engines

```bash
pnpm test                                # everything, PGlite — ~10s, no server
DATABASE_URL=postgres://earshot:earshot_dev_only@127.0.0.1:5432/earshot \
  pnpm --filter @earshot/migrate test    # the schema, against a real server
DATABASE_URL=postgres://earshot:earshot_dev_only@127.0.0.1:5432/earshot \
  pnpm --filter @earshot/identity test   # identity, against a real server
```

The schema suite runs inside a transaction it rolls back, so pointing it at
your development database leaves no rows behind.

The default needs no database at all, so the tests are cheap enough to run on
every save. But PGlite is a different major version from the one production
pins, so CI runs the identical suite against a real Postgres service too. That
second job is what makes the fast one trustworthy.

It has already paid for itself: `query()` in PGlite goes over the extended
protocol and rejects multi-statement SQL, while `pg` happens to allow it for
parameterless queries. The migration runner now uses `exec` where the driver
has one. A single-engine suite would not have found that until deployment.

## Design tokens

`design/tokens.json` is the source of truth. The CSS is generated:

```bash
pnpm tokens        # design/tokens.json -> packages/tokens/dist/theme.css
```

The generated file is **not committed**: `dist/` is gitignored, so there is no
copy in the repository for anyone to hand-edit. CI rebuilds it, which proves
the build still works.

*An earlier version of this file claimed CI also diffed the output against a
committed copy. It did not, and could not: the only output is gitignored, so
the `git diff` in that job was always clean. The job was removed on 2026-12-12
rather than fixed, because the property it was meant to guarantee — no
hand-edited generated file survives review — is already guaranteed by the
gitignore.*

The build is also the test. It fails on:

- a `{primitive.*}` reference that does not resolve
- a semantic token present in one theme but missing from the other — which
  would otherwise mean a component that works in night and silently breaks in
  light
- any token holding pure white, which [ADR-0015](adr/0015-violet-grounds.md)
  forbids

It is about a hundred dependency-free lines rather than Style Dictionary.
Style Dictionary earns its keep across several output platforms (CSS, Swift,
Kotlin); Earshot emits one. If a native client ever appears, swap the script
and keep `tokens.json` untouched — that is what the DTCG format is for.

## Running the services

The TypeScript ones run straight from source — there is no build step
([ADR-0019](adr/0019-fastify-not-nest.md)). The Go ones are `go run`.

```bash
pnpm up                                   # the data layer
pnpm migrate all                          # the schemas
set -a && source .env && set +a           # DATABASE_URL, secrets, service URLs

pnpm --filter @earshot/identity dev       # :4001 — internal only
pnpm --filter @earshot/bff dev            # :4000 — the public door
go run ./services/catalog/cmd/catalogd    # :4003 — uploads and the catalogue
go run ./services/media-worker/cmd/mediad # :4002 — the media origin
go run ./services/media-worker/cmd/worker -loop   # transcodes whatever arrives
go run ./services/social/cmd/sociald      # :4004 — rooms, and the sync socket
go run ./services/playback/cmd/playbackd  # :4005 — the queue, and where you are in it
go run ./services/analytics/cmd/analyticsd # :4006 — how often things were played
```

The worker needs `ffmpeg` and `ffprobe` on PATH. The BFF needs `CATALOG_URL`,
`SOCIAL_URL`, `PLAYBACK_URL` and `ANALYTICS_URL` as well as `IDENTITY_URL`, and
catalogd needs
`MEDIA_SIGNING_SECRET` — the same value mediad verifies with, because catalog
mints the playback tickets
([ADR-0021](adr/0021-who-mints-the-playback-ticket.md)) — and `UPLOADERS`, which
is who may put music in: `*` for anybody with an account, or their ids with commas
between them ([ADR-0032](adr/0032-a-file-goes-through-the-bff.md)). Unless
`TRUSTED_UPLOADERS` is everybody, it also needs `REVIEW_ADDR` and `MODERATORS`, see
*Reviewing* below. If your `.env` is older than that, add them. sociald needs
`ROOM_TICKET_SECRET`, which nothing else needs: it both mints and checks that
ticket. All of these are in `.env.example`.

analyticsd needs ClickHouse and makes its own table in it. Nothing else does, and
everything else runs without analyticsd: pages say nothing about plays, and what
was played in the meantime is counted when it is back.

`:4004` is the one exception to "only the BFF is public". The browser opens
the sync socket on it directly, because a WebSocket proxied through the BFF
would double the round trip the whole feature is measured on
([ADR-0022](adr/0022-the-sync-socket-skips-the-bff.md)). The REST half of the
same service — opening a room, joining by code — still goes through the BFF.

By default sociald keeps its rooms in its own memory. Set `REDIS_URL` (the
data layer's Redis is `redis://127.0.0.1:6379/0`) and they are kept in Redis
instead, so a second sociald can serve the same rooms
([ADR-0025](adr/0025-rooms-live-in-redis-so-a-second-pod-can-serve-them.md)).
To see two pods share one room, give each its own ports and put a balancer in
front of the public one — the browser suite then cannot tell it from a single
pod, which is the test:

```bash
export REDIS_URL=redis://127.0.0.1:6379/0
PORT=4014 METRICS_ADDR=127.0.0.1:9414 POD_NAME=pod-a go run ./services/social/cmd/sociald &
PORT=4015 METRICS_ADDR=127.0.0.1:9415 POD_NAME=pod-b go run ./services/social/cmd/sociald &
node apps/web/e2e/lib/round-robin.mjs 4004 4014 4015 &   # :4004 -> alternately 4014, 4015
```

Point the BFF's `SOCIAL_URL` at one pod directly (`:4014`) and leave the browser
on `:4004`; that way the host and the guest land one on each. `POD_NAME` is
optional and only a label for the logs and keys: a random suffix is added.
The BFF uses the same variable for how much each person has asked for
([ADR-0036](adr/0036-how-much-one-person-may-ask-for.md)), and counts by itself without
it. It counts you as well: after thirty new accounts in half an hour `POST
/auth/register` answers `429`. To start from nothing:

```bash
redis-cli --scan --pattern 'earshot:limit:*' | xargs -r redis-cli del
```

`TRUST_PROXY=loopback` has it believe the web app about where somebody is. Without it
everybody who comes through `:3000` is one address, and its log says so.

The Go tests that need Redis skip without `REDIS_URL` — and fail, not skip, when
`CI` is set.

Searching needs Meilisearch, which `pnpm up` starts, and `MEILI_URL` with
`MEILI_MASTER_KEY` for both catalogd and sociald
([ADR-0027](adr/0027-each-service-indexes-its-own-things.md)). Without them, or
with the engine down, everything else works and `/search` answers `503`; what
was published meanwhile is indexed when it comes back. To start the index over,
delete it, and it is filled again within a second or so:

```bash
curl -X DELETE 127.0.0.1:7700/indexes/tracks_v1 -H "Authorization: Bearer $MEILI_MASTER_KEY"
curl -s 127.0.0.1:9403/metrics | grep outbox    # how far behind it is, in seconds
```

The Go tests that need it skip without `MEILI_URL`, and fail when `CI` is set.
Each makes indexes with a name of its own and deletes them, so they can run
against the engine you develop with.

sociald also serves Prometheus metrics, on `127.0.0.1:9404` by default
(`METRICS_ADDR`). On a second port precisely *because* `:4004` is public:

```bash
curl -s 127.0.0.1:9404/metrics | grep earshot_room
```

The interesting ones are `earshot_room_sync_drift_seconds`, which is the
product's central claim as a number, and `earshot_room_joins_total{kind=…}`,
where `current` counts reconnects that missed nothing. Both are fed by the
clients: the server cannot measure whether two browsers agree.

To have something read them instead of `curl`, there is a Prometheus in the
compose file, behind a profile so `pnpm up` does not depend on it:

```bash
METRICS_ADDR=0.0.0.0:9404 go run ./services/social/cmd/sociald
docker compose --profile metrics up -d prometheus      # http://localhost:9090
```

The `0.0.0.0` is the catch. The container reaches the host as
`host.docker.internal`, which is not loopback, and the default binds loopback
precisely so the room and listener counts are not published. Setting it for a
session on a development machine is fine; setting it anywhere else is the
mistake the default exists to prevent.

The rules in `ops/prometheus/rules.yml` turn the histograms into the three
numbers worth watching, and have their own tests:

```bash
promtool test rules ops/prometheus/rules_test.yml
```

- `earshot:room_sync_within_budget:ratio_rate5m` — the share of drift readings
  inside 250 ms. This is the product's claim as a single number; it is absent,
  not zero, when nobody is reporting.
- `earshot:room_sync_drift_seconds:p95_rate5m` — the tail, for when the ratio
  drops and the question is by how much.
- `earshot:room_ready_seconds:p95_rate1h` — what `LeadMs` should be set from.

Check it is alive:

```bash
curl -s localhost:4000/api/v1/health
curl -sX POST localhost:4000/api/v1/auth/register \
  -H 'content-type: application/json' \
  -d '{"email":"you@example.com","password":"correct horse battery"}' -i
```

The response carries an `accessToken` in the body and the refresh token in a
`Set-Cookie` header — **never in the body**. That split is the point: page
JavaScript can read the access token and has fifteen minutes of use for it,
and cannot read the refresh token at all.

Only `:4000` is meant to be public. `:4001` listens on `0.0.0.0` so it works
inside a container network, and in production it is reachable only from
inside the cluster (`docs/11-networking.md` Part 2).

## Seeing it work

With the four processes up — Postgres, identity, the BFF and the web app —
open <http://localhost:3000>, create an account, and you are signed in.

### Hearing it work

With catalogd, mediad and the worker up as well, put a real file in at
<http://localhost:3000/upload>, which is also where its title, genres and licence
are changed afterwards and where it is hidden. Or from a terminal, as somebody who
does not exist, which is enough for listening to it:

```bash
ffmpeg -f lavfi -i "sine=frequency=330:duration=14" -ac 2 -ar 44100 song.wav
curl -X POST "http://127.0.0.1:4003/uploads?title=Qurultoy&artist=Nazira&licence=CC-BY-4.0" \
     -H "X-Earshot-User: 11111111-1111-4111-8111-111111111111" \
     --data-binary @song.wav
```

A second or two later it is at <http://localhost:3000/listen>, and pressing
Play streams it. A file is a single unless it says which album it is on and
where, with `&album=Yozgi+tun&position=2` after the artist. `&genre=Folk` says
what genre it is, up to five times over, and the page can then be narrowed to it.
Without a licence nothing is taken. What there is to choose from is `Licence` in
`packages/contracts/openapi/bff.yaml`, and `&source=https://…` is for what somebody
else made.
Browsing that page needs no account; playing does, because a ticket is bandwidth
and bandwidth is a bill.

### Listening together

With sociald up, <http://localhost:3000/rooms> opens a room and gives you a
32-character invite code. Open the same room in a second browser profile — a
private window is enough, it needs its own session — paste the code, and the
two players stay inside a quarter of a second of each other. The host has the
controls; a guest's are disabled, because the server decides who may steer
and the page only reflects that.

The room screen shows its own `offset`, `rtt` and `drift` under the controls.
That is not debug clutter left behind: both of the real bugs in the sync code
were found by watching those three numbers disagree with the network the
browser was actually on.

### Reviewing

What you send from `/upload` waits until a moderator has listened to it. That is a
page of catalogd's: <http://127.0.0.1:4007>, as `dev`, with the password in
`.env.example`. It has what waits, and finds any track by its title or artist, to take
it down or put it back. Open it in Chrome or Safari, since Firefox does not play it.

What the `curl` above sends is heard at once, because `TRUSTED_UPLOADERS` has the id
it uploads as. Put your own account's there, or `*`, to skip the page
([ADR-0035](adr/0035-a-moderator-listens-first.md)).

`REVIEW_ADDR` is never to be a public address. On a server it is one inside WireGuard.

### Keeping things

Signed in, a track on `/listen` can be liked or added to a playlist, and
<http://localhost:3000/library> has both. A playlist is private until its owner
says otherwise; "everyone" and "anyone with the link" are the same thing until
there is somewhere to browse other people's, and both still need an account.

An artist's name leads to their page, which anybody can open and whoever is
signed in can follow them from.

Ten browser suites, and they test different things:

```bash
pnpm --filter @earshot/web build
(cd apps/web && pnpm exec next start --port 3000 &)
pnpm --filter @earshot/web e2e          # signing in
pnpm --filter @earshot/web e2e:listen   # playing a track
pnpm --filter @earshot/web e2e:library  # likes, follows, and a playlist's whole life
pnpm --filter @earshot/web e2e:search   # finding things with a typo in them
pnpm --filter @earshot/web e2e:queue    # a queue, carried on with on another device
pnpm --filter @earshot/web e2e:album    # an album, in its own order
pnpm --filter @earshot/web e2e:access   # every page from the keyboard alone, and what axe says (docs/18)
pnpm --filter @earshot/web e2e:upload   # a file sent over a line that breaks, reviewed, renamed, hidden and taken down
pnpm --filter @earshot/web e2e:plays    # half a minute of a track, and its count
pnpm --filter @earshot/web e2e:room     # two people playing the same track
```

`e2e:upload` brings its own music and needs `UPLOADERS=*`, and a
`TRUSTED_UPLOADERS` that is not. It is a moderator too: `MODERATOR` is the
`name:password` of one, if it is not the one in `.env.example`. The others, but for the
first, need a published track to exist. `e2e:library`, `e2e:search`
and `e2e:queue` need two with different names by the same artist, since one
thing has no order. `e2e:search` needs "Uzoq kecha" to be Folk and "Qurultoy"
not to be. `e2e:album` and `e2e:access` need the album the first names at its top: Yulduzlar
uploaded as its second track, and then Shabada as its first, both by Bobur.
`e2e:queue`, `e2e:plays` and `e2e:room` need a long track, and the last two need
nobody else to be playing it, since both look at how often it was played. So run
them one after the other. `e2e:queue` goes a minute into it, and
`e2e:room` wants four: it plays continuously while it waits for the guest to
notice a degraded link, which can take a couple of minutes, so seed it with
something like `duration=240` rather than the 14-second file above. It launches
two browser contexts and puts the guest behind a deliberately slow proxy
(`apps/web/e2e/lib/laggy-proxy.mjs`), which can also **cut** the connection
outright. Nine phases, and the three that matter: the room holds together on
a bad link, the host is never dragged down to the guest's connection, and a
guest whose socket is killed comes back by itself without the music jumping. It checks that a
stranger can see the catalogue, that pressing Play without an account is
refused in words rather than silence, and then — with an account — that the
audio element's `currentTime` actually advances. Nothing short of that
proves audio is playing.

Seven checks through real Chromium in the first suite. Two of them are the
point of the whole session design:

- **Reload the page and you stay signed in.** The access token lived in a
  variable and is gone; the cookie is not, so the app trades it for a new
  token before the first paint.
- **`document.cookie` is empty.** The session cookie is there and the page
  cannot see it. That is what `httpOnly` buys, and why an XSS on this app
  would not become a stolen session.

If this environment already has a Chromium that Playwright did not install,
point at it: `PLAYWRIGHT_EXECUTABLE=/path/to/chromium`.

**The Go tests share this database.** They truncate the catalogue tables
when each test starts, not when it ends, so after a test run the dev
catalogue holds whatever the last test left. That is deliberate — a failed
test you can still inspect is worth more than a tidy database — but it means
`/listen` may show tracks with no audio behind them. Clear them with
`truncate catalog.artists, catalog.albums, catalog.tracks, catalog.uploads,
catalog.outbox_events cascade;` and upload again.

## A note on `pnpm test`

Running the whole suite builds the web app first. That is not incidental:
`apps/web/scripts/check-css.mjs` reads the stylesheet Next produces, so
without a build it has nothing to check.

It used to pass anyway — on a machine where `.next/` happened to be lying
around from an earlier build. CI, which starts from an empty checkout, is
where that stopped being true. `apps/web/turbo.json` now declares the
dependency, so the build happens whether or not the output is already there.

## API contracts

```bash
pnpm contracts     # openapi/bff.yaml -> packages/contracts/dist/bff.d.ts
```

`packages/contracts/openapi/bff.yaml` is the source of truth for everything
the browser may call. The TypeScript types are generated from it and are not
committed, for the same reason the token CSS is not.

Three things check it, and they catch different failures:

| Check | Catches |
|---|---|
| `redocly lint` | A description that is not valid OpenAPI 3.1 |
| `scripts/spec.test.mjs` | A description that is valid but breaks *our* rules — an untagged operation, an error that is not `problem+json`, an endpoint quietly made public, a `refreshToken` appearing in a response body |
| `test/usage.ts` | A description that compiles to types the client cannot rely on. It never runs; it only has to typecheck |

## Everything at once

```bash
pnpm up            # data layer
pnpm dev           # every app and service in watch mode (turbo)
```

## Repository layout

```
apps/web/          Next.js 15 — the client
services/          Go services
packages/
  tokens/          design/tokens.json -> CSS custom properties
  ui/              component library + Storybook
  contracts/       OpenAPI + protobuf, generated types
docs/              architecture, scope, ADRs
design/            tokens.json (source of truth) + the design system's README
```
