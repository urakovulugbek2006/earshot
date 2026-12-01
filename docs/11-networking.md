# Networking

Week 8 in the plan, written now because two of its decisions (room transport,
media delivery) constrain weeks 3 and 6. Deciding them in week 8 means
discovering in week 8 that week 6 was built wrong.

---

## Part 1 — the vocabulary

**The stack, bottom to top.** Each layer only knows about the one below it.

| Layer | What it does | Where Earshot meets it |
|---|---|---|
| **IP** | Gets a packet to an address. No guarantee it arrives | The server's address |
| **TCP** | Makes a *stream* out of packets: ordered, retransmitted, flow-controlled | Every API call, every WebSocket |
| **UDP** | Fire and forget. No ordering, no retransmit, no handshake | Only via QUIC/HTTP/3, if we get there |
| **TLS** | Encrypts and authenticates the stream. Needs a handshake: 1 round trip (TLS 1.3) on top of TCP's 1 | Everything public |
| **HTTP** | Request/response on top of that stream | The API, the playlists, the segments |

| Term | Plain meaning |
|---|---|
| **RTT** (round-trip time) | How long a packet takes to get there and back. Tashkent → Nuremberg is ~70–90 ms. **This number is physics; you cannot optimise it, only avoid needing it** |
| **Latency vs bandwidth** | Latency is *when the first byte arrives*; bandwidth is *how many arrive per second*. A fat pipe does not make a round trip faster. Audio start-up is a latency problem; audio streaming is a bandwidth problem |
| **Jitter** | Variation in latency. 80 ms ±5 ms is fine; 80 ms ±200 ms makes sync impossible. **Jitter, not latency, is the enemy of listening rooms** |
| **Head-of-line blocking** | One stalled item holds up everything behind it. HTTP/1.1 has it per connection; HTTP/2 fixes it in HTTP but TCP still has it; HTTP/3 fixes it properly with QUIC |
| **Keep-alive** | Reusing one TCP+TLS connection for many requests, so you pay the handshake once |
| **Reverse proxy** | A server that terminates TLS and forwards inward. Caddy, nginx, Traefik |
| **Ingress** | Kubernetes' word for the same thing, declared as a resource instead of a config file |
| **CDN** | Copies of your static files in many cities, so the RTT is to the nearest city, not to Nuremberg |
| **Origin** | The server the CDN copies *from*. Ours |
| **Cache hit ratio** | Fraction of requests the CDN answered without asking the origin. This single number is the CDN's entire value |
| **NAT** | Many private addresses behind one public one. Side effect that matters to us: **NAT tables expire, so an idle connection is silently dropped** |
| **WebSocket** | Upgrade an HTTP connection into a two-way, long-lived message channel |
| **SSE** | Server-sent events: server → client only, over plain HTTP, auto-reconnecting |

---

## Part 2 — the public surface

**One rule: exactly two ports face the internet.**

| Port | Service | Public? |
|---|---|---|
| 443 | Caddy — TLS, HTTP/2 | **yes** |
| 80 | Caddy — redirect to 443, ACME challenge | **yes** |
| 3000 | web (Next.js) | no — behind Caddy |
| 4000 | bff | no — behind Caddy |
| 5432 | postgres | **no, and this is the one that gets leaked** |
| 6379 | redis | no |
| 7700 | meilisearch | no |
| 9000/9001 | minio | no (9000 proxied read-only for media) |
| 9092 | redpanda | no |
| 8123/9009 | clickhouse | no |

`docker-compose.yml` publishes most of these to the host because that is what
makes local development pleasant. **That file must never run on the server.**

**Decision N1 — how production differs from development**

| Option | Mechanism |
|---|---|
| **A. Separate k3s manifests** ⭐ | `deploy/k3s/*.yaml`, written from scratch. Nothing is "published"; `ClusterIP` is the default and it is already private |
| B. `docker-compose.prod.yml` override | Smaller diff, but an override that *removes* a `ports:` entry is easy to get wrong, and the failure is silent |

**Recommendation: A**, which [ADR-0004](adr/0004-infrastructure.md) already
implies. The win is not k3s — it is that a Kubernetes Service is private by
default, so exposure becomes something you must *ask for* rather than something
you must *remember to remove*.

---

## Part 3 — room transport  *(blocks week 6)*

Rooms need three things: server → all clients broadcast, client → server
commands, and **RTT measurement for clock sync**.

| Option | Broadcast | Commands | RTT | Verdict |
|---|---|---|---|---|
| **A. WebSocket** ⭐ | native | native | ping/pong on the same connection | One connection, symmetric |
| B. SSE + POST | native | separate HTTP call | measurable, but over a *different* connection than the audio control path | Simpler to proxy, worse data |
| C. Long polling | emulated | separate | poor | No |

**Recommendation: A, WebSocket.**

The deciding factor is narrower than "bidirectional". The clock-sync algorithm
in [`04`](04-listening-rooms-design.md) picks the sample with the **minimum
RTT**, because that is the sample least distorted by queueing. For that to mean
anything, the RTT must be measured on the same connection the time
authority's messages travel over. With SSE + POST you measure one path and
trust another.

### What will bite

1. **Idle timeouts.** Proxies and NAT tables drop connections with no traffic —
   often at 60 s. A room with a 4-minute track sends nothing between state
   changes. **Heartbeat every 20 s**, both directions. Non-negotiable.
2. **Reconnection is a resync, not a reconnect.** Mobile network switches cost
   2–5 s. On reconnect the client must re-run clock sync and refetch room state
   before touching the audio element — never resume from its last known
   position.
3. **One `conn` per tab, not per component.** A single connection owned at the
   app root, with components subscribing. Three components opening three
   sockets is a bug that only shows up at scale, as triple traffic.
4. **Buffering proxies.** nginx buffers responses by default and will happily
   sit on an SSE stream. Caddy does not. One more reason for Caddy.

---

## Part 4 — media delivery  *(blocks weeks 3 and 4)*

HLS/AAC, three renditions, **four-second segments**
([ADR-0016](adr/0016-segment-length-remeasured.md), which replaced the
two-second choice after measurement). A 4-minute track at 4 s is **60 segment
requests per listener per track**.

That number is the whole networking story of this project:

- 60 requests × 40 listeners in a room = 2,400 requests per track. Request
  *rate*, not bandwidth, is the pressure — the bytes are identical whatever
  the audio is cut into, so only the request count moves. Keep-alive and
  HTTP/2 multiplexing are what make it survivable.
- HLS clients prefetch 2–3 segments ahead, so the real rate is lower and
  burstier than that arithmetic suggests.
- Each segment is ~64 KB at 128 kbps. Still small. A TLS handshake per segment
  would cost more than the payload — which is exactly why connection reuse
  matters more than file size here.
- That 64 KB is also the floor on join latency: a late joiner to a room seeks,
  and a seek cannot resume until the segment containing the target has
  arrived. ~512 ms on a 1 Mbps link.

**Decision N2 — CDN or not**

| Option | Monthly | Buys |
|---|---|---|
| **A. Origin only, Caddy caching headers** ⭐ | €0 | Hetzner's included traffic. Simple |
| B. Bunny CDN | ~$1/TB | Lower RTT for distant listeners, origin offload |
| C. Cloudflare free | €0 | Caching, but their terms discourage heavy media |

**Recommendation: A, with a named trigger for changing.** From
[`03-capacity-and-cost.md`](03-capacity-and-cost.md) the projected egress is
far inside Hetzner's allowance. Move to B when **either** egress exceeds 15
TB/month **or** p95 time-to-first-audio outside Central Asia exceeds 1 s. Write
the numbers down now; otherwise the CDN decision gets made on vibes.

**Decision N3 — HTTP version**

**Recommendation: HTTP/2 everywhere for week 8.** It gives multiplexing over
one connection, which is the thing 120 requests needs. HTTP/3 additionally
removes TCP head-of-line blocking, which genuinely helps on lossy mobile
links — but it is a measurement to run in week 8, not an assumption to build
on. Caddy enables both with one line, so this is reversible.

---

## Part 5 — internal networking

**Services find each other by DNS name, never by IP.** In Compose the service
name resolves on the bridge network; in k3s `bff` resolves to a ClusterIP. An
IP in a config file is a config file that breaks on the first restart.

**Timeouts and retries, because the default is "wait forever":**

| Call | Timeout | Retry |
|---|---|---|
| BFF → service | 2 s | once, only if idempotent |
| service → Postgres | 5 s | none — retrying a slow query adds load to a loaded database |
| service → Redis | 200 ms | none; treat as a cache miss |
| worker → object storage | 30 s | 3×, exponential backoff + jitter |

**Jitter is not decoration.** Without it, every client that failed at the same
moment retries at the same moment, and the retry storm is worse than the
original failure. This is why the backoff ladder in
[`04`](04-listening-rooms-design.md) has jitter on every rung.

Two patterns from [`05`](05-patterns-and-algorithms.md) earn their place here:
**circuit breaker** (stop calling a service that is failing — a timeout you
know will happen is worth skipping) and **bulkhead** (separate connection pools
per dependency, so a slow search cannot consume every connection the BFF has).

---

## Part 6 — what we deliberately do not do

| Not doing | Why |
|---|---|
| Service mesh | Encryption and retries between five services on one node. Operational cost far above its value — see S2 in [`09`](09-threat-model.md) |
| Multi-region | One server. Latency for distant listeners is a CDN problem, not a replication problem |
| gRPC between services | HTTP/JSON is debuggable with `curl`, and at this scale the serialisation saving is noise |
| Custom UDP protocol for sync | Tempting, and wrong: the correction is 20 ms of `playbackRate`, so 10 ms of transport saving buys nothing |
| IPv6-only | The server gets both. Not a decision, just a checkbox |
