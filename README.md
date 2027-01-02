# Earshot

**A music streaming service built around synchronized social listening.** Open a
room, share a link, and everyone hears the same track at the same millisecond —
with a shared queue and live chat.

> **Status: Week 1 → 2.** The design record is complete (15 ADRs, a capacity
> model, a full technical design for the hard feature, 14 screens across two
> themes) and the monorepo scaffold is in: workspaces, the token build, the
> local data layer and CI. Application code starts with the walking skeleton.

---

## Why this exists

This is a deliberate learning project, built over 8 weeks to go deep on system
architecture, distributed systems, design systems, QA, security, networking and
operations — ending with a self-managed production deployment.

It is **not** a Spotify clone. The thesis is synchronized listening, because
that is where the genuinely hard problems live: clock synchronization across
clients on different networks, server-authoritative shared state, real-time
fanout across replicas, and reconnection semantics.

### Legal note

**Earshot streams no commercially licensed music.** Per-territory licensing for
a commercial catalog costs millions of dollars, so the catalog is Creative
Commons — seeded from [Jamendo](https://www.jamendo.com) and the
[Free Music Archive](https://freemusicarchive.org) — plus tracks uploaded by
their own creators. Every track carries its licence, attribution text and
source URL in the data model, and the UI displays them. See
[ADR-0003](docs/adr/0003-catalog-source.md).

---

## Architecture at a glance

```
Web (Next.js)
     ↓ HTTPS / WSS
Traefik — TLS, HTTP/3, rate limiting
     ↓
bff ──┬── identity-svc    (NestJS)  users, sessions, tokens
      ├── catalog-svc     (Go)      tracks, artists, search projection
      ├── playback-svc    (Go)      queue, now-playing, signed media URLs
      └── social-svc      (Go)      WebSocket hub, room clock, presence, chat

media-worker  (Go + ffmpeg)  transcode → HLS, waveform, artwork
analytics-svc (Go)           Kafka → ClickHouse

PostgreSQL · Redis · Meilisearch · Redpanda · ClickHouse
OpenTelemetry → Prometheus · Grafana · Loki · Tempo
```

Five services, not twelve. The boundaries follow real differences in scaling
profile and language choice — `social-svc` is connection-bound, `catalog-svc`
is read-bound, `media-worker` is CPU-bound — and the reasoning is recorded in
[ADR-0005](docs/adr/0005-service-decomposition.md), including the compromise
we knowingly made.

## The design record

Start here. The documents are the project at this stage.

| Document | What it covers |
|---|---|
| [Project plan](docs/00-project-plan.md) | 8 weeks, one primary discipline each, exit criteria, working agreements |
| [Capabilities](docs/08-capabilities.md) | What the app can do, in user terms |
| [Scope](docs/01-scope.md) | MoSCoW, explicit *won't-haves*, scope tripwires |
| [Architecture (C4)](docs/02-architecture-c4.md) | Context and container views, service boundaries, the five rules |
| [Capacity & cost](docs/03-capacity-and-cost.md) | Bandwidth, storage, CPU and RAM budgets → server spec → SLOs |
| [Listening rooms design](docs/04-listening-rooms-design.md) | Clock sync, drift correction, coordinated start, WebSocket scaling |
| [Patterns & algorithms](docs/05-patterns-and-algorithms.md) | Patterns and data structures mapped per week, plus what we deliberately avoid |
| [How to draw system design](docs/06-how-to-draw-system-design.md) | The method, written while learning it |
| [Layers & DDD](docs/07-layers-and-ddd.md) | Controller / application / domain / infrastructure, and where we deliberately don't use DDD |
| [Data modelling](docs/13-data-modelling.md) | Conceptual → logical → physical, where the model lives across five schemas, and the four decisions Earshot's model has to make |
| [Conceptual model](docs/14-conceptual-model.md) | The entities, who owns them, what schema-per-service costs, and six open questions |
| [API contract](packages/contracts/openapi/bff.yaml) | Every endpoint the browser may call, and the three checks that keep it honest |
| [Load test](docs/17-load-test.md) | 500 people in one room, 500 listening, a big database, and the faults that turned up |
| [Accessibility](docs/18-accessibility.md) | Every page without a mouse, and what has not been tried |
| [Media pipeline](docs/16-media-pipeline.md) | Upload to playable audio: why everything is re-encoded, the ladder, and what is actually verified |
| [Logical model](docs/15-logical-model.md) | Fields, types, what may be empty, what the database refuses, and the thirteen columns with no foreign key |
| [Threat model](docs/09-threat-model.md) | STRIDE over the trust boundaries of the C4 drawing, ranked assets, the controls already in place |
| [Networking](docs/11-networking.md) | Public surface, room transport, media delivery arithmetic, timeouts and retries |
| [Testing & QA](docs/12-testing-and-qa.md) | The double taxonomy, which test per layer, how to test synchronization, flakiness policy |
| [Local setup](docs/10-local-setup.md) | Prerequisites, the data layer, the token build, and the Docker Hub trap |
| [ADRs](docs/adr/) | Twenty decisions, each with the rejected options and why, several already superseded |
| [Design system](design/) | Token source of truth, light and dark |

## Three decisions worth skipping to

**[ADR-0006](docs/adr/0006-audio-delivery.md) → [ADR-0016](docs/adr/0016-segment-length-remeasured.md)
— two-second HLS segments, and why that reasoning was wrong.** The original
argument was that seek granularity is bounded by segment duration, so a
conventional 6–10 second ladder would make synchronized rooms impossible. It
was reasoned, written down, linked to a product requirement, load-bearing for
three other documents — and false. Measured in a real browser, a seek 2.226 s
into a six-second segment landed within 73 ms of the target
([`spikes/hls-sync/`](spikes/hls-sync/README.md)). Segment duration bounds how
much data must be fetched before audio resumes, not where inside a segment the
player may land; for audio there is no keyframe constraint at all. The decision
is reopened, and the lesson is in ADR-0016's last section. Settled at **four
seconds**: half the objects and half the requests of the original choice, with
join latency still under ~512 ms on a slow link.

**[ADR-0007](docs/adr/0007-transactional-outbox.md) — the transactional
outbox.** Commit to Postgres, then publish to Kafka as a second step, crash in
between, and the search index silently diverges from the truth with no error
anywhere. The outbox makes the two atomic. The operational consequence is the
interesting part: if the relay dies, the system keeps accepting writes and
*looks completely healthy* while every projection goes stale.

**[ADR-0015](docs/adr/0015-violet-grounds.md) — there is no white.** Both
themes are violet grounds; the light theme is `#E6DEF7`, not a tint of white.
It took five palettes to get here, and the lesson was not about colour: *a tint
you have to measure is a tint nobody sees.* The first attempt had an RGB spread
of 7 — real in the token file, invisible on the screen. The structural lesson
came one ADR earlier, at [ADR-0012](docs/adr/0012-instrument-visual-language.md):
the app looked like Spotify, I changed the palette twice, and the cause was the
information architecture the whole time.

---

## Repository layout

```
docs/                 Architecture, scope, capacity, designs, ADRs
docs/adr/             One file per decision, including the superseded ones
docs/notes/           One-paragraph note per algorithm implemented by hand
design/               Design tokens — the source of truth for every colour and scale
spikes/               Throwaway code that answered one question, kept for its findings

apps/web/             Next.js 15 — the client, and the browser test that proves the chain
services/identity/    TypeScript — accounts, sessions, refresh-token rotation, HTTP
services/bff/         TypeScript — the only public door; holds the session cookie
services/catalog/     Go — artists, albums, tracks, and the upload endpoint
services/playback/    Go — the queue, the place in it across devices, recently played
services/social/      Go — rooms, chat, the library
services/media-worker/ Go — probe, transcode to HLS, store
pkg/                  Go code shared between services: storage, URL signing
packages/migrate/     The migration runner every service shares
packages/tokens/      design/tokens.json -> CSS custom properties
packages/ui/          Component library + Storybook
packages/contracts/   OpenAPI description of the public API + generated types
```

Two services are TypeScript and the rest are Go ([ADR-0002](docs/adr/0002-backend-stack.md)).

Getting it running: [docs/10-local-setup.md](docs/10-local-setup.md).

## Licence

Code is MIT (see [LICENSE](LICENSE)). **This does not extend to catalog
content** — every track keeps its own Creative Commons licence and attribution,
recorded per-track in the data model.
