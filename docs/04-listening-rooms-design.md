# Listening Rooms — Technical Design

This is the hardest part of the project and the reason it's worth building.
Read this before week 6; most of the design mistakes here are invisible until
you have four clients on different networks.

---

## The problem

Four people on four networks must hear the same audio sample at the same wall-clock
moment. Working against you:

1. **Clock skew** — client clocks differ by seconds, and `Date.now()` is not monotonic
2. **Variable network latency** — 20 ms to 400 ms RTT, asymmetric
3. **Buffering** — each client needs 1–3 s of HLS buffered before it can play
4. **Clock drift** — audio hardware clocks drift measurably over minutes
5. **Browser throttling** — background tabs get timer-throttled
6. **Reconnection** — a client that drops for 20 s must rejoin mid-track, correctly

**What "synchronized" means for us:** < 250 ms drift for 95% of samples. Below
~50 ms is imperceptible; above ~400 ms is obviously wrong if people are in the
same physical room.

---

## Core decision: the server owns the clock

The naive design makes the host client the source of truth. **Don't.** If the host
closes their laptop, the room dies; the host's buffering stalls everyone; and you
have no way to reconcile conflicting commands.

Instead `social-svc` holds authoritative room state:

```go
type RoomState struct {
    RoomID          string
    Version         uint64    // monotonic; every mutation bumps it
    TrackID         string
    State           string    // "playing" | "paused" | "loading"
    PositionMs      int64     // position at the moment of StartedAtMs
    StartedAtMs     int64     // server monotonic clock, ms
    Queue           []QueueItem
    PermissionMode  string    // "host_only" | "open" | "dj_rotation"
    HostUserID      string
}
```

Every client derives its own target position, rather than being told it:

```
if state == "playing":
    target_position_ms = PositionMs + (server_now_ms() - StartedAtMs)
else:
    target_position_ms = PositionMs
```

This single formula is the heart of the whole feature. Note that it needs no
per-client messages at all once state is known — a room can go minutes without
traffic and still stay in sync.

---

## Clock synchronization (NTP-lite over WebSocket)

Each client must estimate `server_now_ms()`. Standard four-timestamp handshake:

```
client sends:    PING  { t0: client_monotonic_now() }
server replies:  PONG  { t0, t1: server_monotonic_now() }
client receives: at t2 = client_monotonic_now()

rtt    = t2 - t0
offset = t1 - (t0 + t2) / 2
```

**Then `server_now_ms() = client_monotonic_now() + offset`.**

### Three details that matter

1. **Use `performance.now()`, never `Date.now()`.** `Date.now()` jumps when NTP
   corrects the system clock or the user changes timezone. `performance.now()` is
   monotonic.

2. **Take the lowest-RTT sample, not the average.** Offset error is bounded by
   `rtt/2` and is caused by *asymmetric* latency. The sample with the smallest RTT
   had the least opportunity for asymmetry. Collect 8 samples ~200 ms apart on
   join, keep a rolling window of the best 3, use the median of those.

3. **Re-sync every 30 s** with a single sample, and discard any sample whose RTT
   is more than 2× the current best (that's a congestion spike, not information).

---

## Drift correction — the part that makes it feel good

Every 1000 ms the client compares reality to the target:

```
drift = audio.currentTime * 1000 - target_position_ms
```

| |drift| | Action | Why |
|---|---|---|
| < 50 ms | Nothing | Below perception. Correcting here causes audible artifacts. |
| 50–250 ms | Nudge `playbackRate` to `1 ∓ 0.02` until drift < 25 ms, then reset to 1.0 | A 2% pitch shift is ~35 cents — essentially inaudible on music, and it glides back over a few seconds |
| 250 ms – 5 s | Hard seek to target + 150 ms, then wait for `canplay` | Audible but brief. The +150 ms lead accounts for seek latency |
| > 5 s or track mismatch | Full resync: refetch state, reload source | Something went badly wrong |

**Hysteresis is essential.** Without a dead zone you get a control loop that
oscillates and sounds like a skipping record. Also rate-limit hard seeks to at
most one per 5 seconds.

---

## Coordinated start (the buffer barrier)

When the host presses play on a new track, clients have different buffer states.
Starting immediately means the fast client plays while the slow one is silent.

**Two-phase start:**

```
1. Server → all:  PREPARE { track_id, position_ms, start_at_server_ms: now + 1500 }
2. Each client:   loads source, seeks to position_ms, waits for `canplay`,
                  then replies READY { client_id }
3. Each client:   schedules play for (start_at_server_ms - offset), using a
                  coarse setTimeout to ~50 ms before, then a tight
                  requestAnimationFrame spin to hit the exact moment
4. Server:        if all READY arrive early, it may broadcast a revised
                  (earlier) start_at. If a client is still not READY at
                  start_at, it starts late and the drift corrector catches it up.
```

The 1500 ms lead is a tunable. Measure it: log `ready_at - prepare_at` per client
and set the lead to p95 of that distribution. **This is a real measurement you
should take and put in your portfolio write-up.**

Never let one slow client block the room. Degrade that client, don't degrade
everyone.

---

## Scaling WebSockets across replicas

With more than one `social-svc` pod, members of one room land on different pods.

**Chosen approach: Redis Pub/Sub fanout.** (Built — what the design left
open, and what was decided, is [ADR-0025](adr/0025-rooms-live-in-redis-so-a-second-pod-can-serve-them.md);
see *Across more than one pod* under Implementation notes.)

```
pod A receives command → validates → writes authoritative state to Redis
  (atomic, Lua script, version check) → PUBLISH room:{id} <state delta>
all pods subscribed to room:{id} → push to their local connections
```

- Room state lives in Redis (`HASH room:{id}:state`), so any pod can serve it
- Mutations go through a Lua script doing compare-and-set on `version` — this is
  your optimistic concurrency lesson
- Pods subscribe/unsubscribe to `room:{id}` as their first/last local member
  joins/leaves

**Rejected alternative: room affinity via consistent hashing.** Fewer hops and
no Redis in the hot path, but it needs a coordination layer and makes rolling
deploys painful. Note it in an ADR as a known scaling path.

**Rejected alternative: sticky sessions by room ID at the ingress.** Traefik can
do this, but it couples routing to application semantics and breaks when you
scale down.

---

## Presence

```
ZADD room:{id}:members <unix_ms_now> <user_id>     # on heartbeat (every 10s)
ZRANGEBYSCORE room:{id}:members (now-30000) +inf   # live members
ZREMRANGEBYSCORE room:{id}:members -inf (now-30000) # reaper, every 15s
```

A sorted set keyed by last-seen timestamp gives you presence, TTL eviction, and
a "who's been here longest" ordering for free. Run the reaper from a single
leader pod (Redis lock) so you don't broadcast N duplicate leave events.

**Distinguish "disconnected" from "left".** A 10-second network blip should not
remove someone from the member list — show them as "reconnecting" for 30 s.

---

## Reconnection

Client stores the last `version` it saw and says so when it comes back:

```
client → GET /rooms/{id}/socket?ticket=…&last_version=N
server → SNAPSHOT { full RoomState, resumed: N == current version }
```

**No deltas.** The plan above called for replaying the commands a client
missed, and that turned out to be a design for a log the room does not keep.
Room state is absolute, not accumulated — four numbers that describe the
present — so a snapshot *is* the replay, whatever the gap. `resumed` is the
only thing `last_version` buys, and it is worth having: it tells the client
that nothing happened while it was away, so it can leave its audio element
alone instead of re-seeking it. A dropped socket then costs nothing audible.
The server sends the full state either way, so a client that lies about its
version is corrected by the same message everyone else gets.

Then redo the clock-sync handshake from scratch — the offset is stale and
possibly wrong (the client may have changed networks entirely).

Client-side backoff: 500 ms doubling to a 10-second cap, ±25% jitter. Never a
fixed interval — that's how you build a thundering herd against your own
server. The cap is lower than the 30 s first written here because the audio
keeps playing while the socket is gone: a long wait is a long stretch with
nobody correcting drift.

And the half of reconnection that is not the client's at all: **the room has
to still be there.** Deleting it when the last socket closes destroys the
room of anybody whose network blinked, because a dropped browser and a
departed one look identical from here. An empty room is kept for a minute
instead ([ADR-0023](adr/0023-the-room-outlives-its-last-listener.md)).

---

## Permission modes

| Mode | Who can control playback | Who can queue |
|---|---|---|
| `host_only` | Host | Host |
| `open` | Anyone | Anyone |
| `dj_rotation` | Current DJ (rotates each track) | Anyone, into their own slot |

Authorize **server-side on every command**. The client hiding a button is UI, not
security — this is the most likely place for an authorization bug in the whole
project, so write explicit tests for "a non-host sends a skip command".

Rate limit per user per room: 10 playback commands / 10 s, 20 chat messages / 60 s.

---

## Testing it

This is the most interesting test suite in the project.

**Multi-client E2E (Playwright)**
```
- launch 4 browser contexts
- all join the same room
- host plays a track
- wait 10 s
- read audio.currentTime from all 4 via page.evaluate()
- assert max - min < 250 ms
```

**Network-degraded variant**
```
- apply CDP Network.emulateNetworkConditions to contexts 3 and 4
  (3G: 400 ms latency, 400 kbps)
- same assertion, relaxed to < 400 ms
- assert the fast clients were NOT degraded
```

**Chaos cases**
- Kill a `social-svc` pod mid-playback → clients reconnect, sync holds
- Partition one client for 20 s → it rejoins at the correct position
- Two users send conflicting skips in the same 10 ms → exactly one wins,
  version increments by exactly 1
- Host leaves → host migrates to the longest-present member

**Load (k6 + a WS script)**
- 50 rooms × 10 clients = 500 concurrent WS connections
- Measure: fanout latency p99, memory per connection, CPU at idle

**Metrics to export (and put in a Grafana panel)**
- `room_sync_drift_ms` histogram, labelled by room size
- `clock_offset_rtt_ms` histogram
- `coordinated_start_ready_latency_ms` histogram
- `room_hard_seeks_total` counter — if this is high, your lead time is wrong
- `ws_connections_active` gauge

What shipped is in *Implementation notes* below, under slightly different
names. The room-size label was dropped: it multiplies every series by the
number of size buckets, and nothing in the product yet acts on the
difference.

---

## Things that will bite you

1. **Browser autoplay policy.** Audio won't start without a user gesture. A late
   joiner needs a "Join playback" button that performs the first `play()` inside
   a click handler. Design for this in the UX, don't bolt it on.
2. **Background tab throttling.** `setTimeout` is clamped to ≥1 s in background
   tabs. Your drift corrector stops running. Use an `AudioWorklet` or
   `Web Audio`-driven tick, or accept drift and resync hard on `visibilitychange`.
3. **iOS Safari.** Separate volume control is impossible, audio session handling is
   idiosyncratic, and `playbackRate` nudging behaves differently. Test on a real
   device, not the simulator.
4. **HLS segment boundaries.** Seeking lands on keyframe/segment boundaries, so
   your seek granularity is the segment duration. A short segment makes room sync
   feasible — a 10 s segment length would make this feature impossible. *This is a
   week-3 decision that determines whether week 6 works, which is exactly why
   architecture-first matters.* The ladder shipped with **4 seconds**, not the 2 this
   page first guessed at: see [ADR-0016](adr/0016-segment-length-remeasured.md) for the
   request-rate arithmetic that moved it. 4 s is still an order of magnitude below
   the 250 ms budget, because seek granularity is not what sets the drift — the
   browser seeks to an exact `currentTime` inside the segment it fetched.
5. **`audio.currentTime` precision** varies by browser (some quantize to ~20 ms,
   some to the buffer size). Don't chase drift below your measurement precision.


---

## Implementation notes

Written after the feature was built, so this part is a record rather than a
plan. Where it contradicts the sections above, this part is what the code does.

### What shipped

| Piece | Where |
| --- | --- |
| Ticket minting and checking | `pkg/ticket` |
| Room state machine | `services/social/internal/rooms/state.go` |
| Connection registry and fan-out | `services/social/internal/rooms/hub.go` |
| Rooms table and invite codes | `services/social/internal/store` |
| REST half, behind the BFF | `services/social/internal/api/server.go` |
| The socket itself | `services/social/internal/api/socket.go` |
| Client-side clock and corrector | `apps/web/app/lib/room-sync.ts` |
| The room screen | `apps/web/app/rooms/[id]/page.tsx` |

The socket skips the BFF and the browser connects to social-svc directly;
[ADR-0022](adr/0022-the-sync-socket-skips-the-bff.md) records why, and what
would change it.

### What the browser test measured

`apps/web/e2e/room.mjs` drives two browser contexts through the real stack —
sign-up, open a room, join by code, load, play, pause — and reads
`audio.currentTime` out of both. Positions are read sequentially, so each
reading is taken with its own wall-clock timestamp and corrected to a common
instant before the two are compared; otherwise the test would be measuring its
own round trips.

| Condition | Apart | Budget |
| --- | --- | --- |
| Both on loopback | 1 ms | 250 ms |
| Eight seconds later | 1 ms | 250 ms |
| Guest on a 400 ms asymmetric link | 35 ms | 400 ms |
| After a pause | 0 ms | 250 ms |

The loopback numbers are a floor, not a result: two clients on one machine
share a link with no latency worth measuring. The third row is the one that
says something — and it reproduces: the same suite on a GitHub runner, a
different machine with a different CPU, read 38 ms where this one read 35.
A measurement that only holds on the machine it was taken on is an anecdote.

### Two things the test taught us that no amount of design would have

**Chromium's network emulation does not touch an open WebSocket.** The plan
above says to degrade the guest with CDP `Network.emulateNetworkConditions`.
It was tried, and the guest's measured round trip stayed at 0.8 ms through
forty seconds of 400 ms emulated latency — the emulation applies to the
network stack's request path, and a socket that is already upgraded is not on
it. A suite built on that would have reported a perfect result on a connection
it was not in fact degrading. The replacement is `apps/web/e2e/lib/laggy-proxy.mjs`,
a small HTTP/CONNECT proxy that holds bytes for a settable number of
milliseconds **per direction**, with Chromium started behind it. Symmetric
latency turned out to be the uninteresting case: the four-timestamp handshake
cancels it exactly, and the test read 0 ms apart. The asymmetric case is the
real limit — the offset estimate is wrong by about `(down - up) / 2`, which
is why the slow-link row above is the one with a number in it.

**The clock estimate has to forget.** `ClockEstimate` kept the lowest-RTT
sample it had ever seen, which is the right answer on a stable link and the
wrong one the moment the link changes: the guest's round-trip readout sat at
0.9 ms while it was demonstrably on a 400 ms connection, because a sample from
before the slowdown was still winning. It now drops samples older than 90
seconds, and resets outright after two consecutive samples far outside the
current estimate. Both bugs were visible only because the page shows its own
`offset`, `rtt` and `drift` — a diagnostic readout earns its place.

### Reconnecting, and what it cost to get right

Three separate things had to be true before a dropped socket stopped being a
ruined listening session, and only one of them was on the client.

**The room has to survive.** Covered in
[ADR-0023](adr/0023-the-room-outlives-its-last-listener.md): an empty room is
now marked rather than deleted, and swept a minute later. The test that
proves it is written from the failure — load a track, play it, kill the
socket with no close frame, come back — and with the grace period removed it
reports exactly what the user would have seen: *version 1 after reconnecting,
was 3 before · the room forgot what was on · the room stopped itself when the
last socket went.*

**The client has to come back on its own**, with a backoff that doubles and
jitters, and with a *fresh ticket each attempt* — tickets live 60 seconds, so
anything longer than a short blink needs a new one. The ticket call is the
same `POST /rooms/join` as the first connection, which means authorisation is
re-checked on every attempt: a member removed while they were away does not
reconnect. A flat refusal stops the retry loop; a network failure does not.

**And the reconnect must not be audible.** The audio element never stopped —
a dead socket does not pause anything — so re-applying the state would seek a
player that was already in the right place. With `resumed: true` the client
leaves it alone. The browser test measures precisely this: it reads the
guest's position, cuts its connection at the proxy, waits for the page to
report itself back, and reads again.

```
8. the guest's socket is cut, and it comes back by itself
  ok   cut 1 open connection(s)
  ok   the guest noticed the connection had gone
  ok   the audio never stopped
       0.8s passed, the guest advanced 0.8s
  ok   the reconnect cost no jump (off by 0 ms)
  ok   8 ms apart after reconnecting
```

The cut is done by the test's own proxy rather than by restarting the
service, because restarting drops every client at once — a different failure,
and one that hides whether *this* client recovered.

### Presence, and the flap that reconnection exposed

Once reconnection worked, the member list became the next thing to look wrong:
a blink in the guest's network showed the host "1 here" and then "2 here" two
seconds later, which reads as somebody walking out and back in. The server could
not tell the two apart, because it was treating every dead socket as a goodbye.

The protocol does tell them apart. A browser that leaves on purpose — a closed
tab, the page's own `close()` — sends a close frame. A network that died sends
nothing: the read just fails, or times out after twice the heartbeat. So
`socket.go` now records whether the socket ended with a close frame:

| How it ended | What the room is told |
| --- | --- |
| Close frame | `Hub.Leave`: gone at once, announced at once |
| Anything else | `Hub.Drop`: announced as reconnecting; the person stays in `Members` for `PresenceGrace` (30 s, from the design above) |

A reconnect inside the window removes the "away" mark, and the list the room
sees afterwards is the one it saw before. If they do not come back, a timer
announces the shortened list when the window closes.

The cost is stated in `hub.go`: somebody whose battery dies is listed for 30
seconds after they stopped hearing anything. That is the same trade the design
chose when it preferred "reconnecting" to "gone", and it is bounded.

`TestAConnectionThatDropsAndReturnsIsNeverListedAsGone` drives it over real
sockets. With the old behaviour put back it fails with what the host used to
see: *the host was told the room had [host] between the drop and the return* —
a list with only themselves in it. `TestPresenceArrivesAndLeaves` used to close with `CloseNow`,
which is an abrupt drop and so is now (correctly) held; it says goodbye with a
close frame instead, which is what it had always meant to model.

The thirty seconds are visible now. `members` and `snapshot` carry `away`, the
subset of the list whose connection dropped and who has not been given up on,
and the page writes "reconnecting" beside them. It is announced when the
connection drops, not when somebody next arrives; a client that ignores the
field still shows the right people. When a whole pod dies there is no drop to
see, so its people are marked only once its key expires, up to 20 seconds later.
`pnpm e2e:room` cuts the guest's socket and checks the host's page says so, and
stops saying so.

### When the host leaves

Until now "host" meant the user in the stored row, and a `host_only` room whose
host went away stayed up with the play button disabled for everybody. The word
was doing two jobs, so they are split (ADR-0024): the **owner** is who the room
belongs to and can close it or rotate its code, and does not move; the
**controller** is who may steer playback right now, which starts as the owner
and moves.

`Hub.Reconcile` picks it from who is actually connected, whenever somebody
arrives, leaves or a presence grace runs out. The owner holds it whenever they
are present; otherwise the current controller keeps it while they count as
present, which includes the 30-second grace, so **a blink never hands the room
away**; otherwise the longest-connected member, ties broken by id. It rides in
the `members` message (and the snapshot) as `host`.

Tests, from the way it goes wrong rather than from the code: the longest-present
and not the first in a map; a dropped host keeps the room; a host who never
returns is replaced and the owner takes it back on return; an owner-less room
is taken by whoever is in it. Two of them were broken on purpose and failed —
one with a blink moving control, one picking the newest instead of the oldest.
Over real sockets, a guest is refused while the host is there, told it is in
charge when they leave, and its `load` then takes effect.

`e2e:room` has a tenth phase: the host's tab is closed, the guest's "put
something on" panel appears, and what they press plays. The panel is shown
only to somebody who may steer, and the guest is not the owner, so it appearing
can only be the migration. The tab close sends a close frame, so it is believed
at once (0.0 s in the run); a host who vanished without one would be held for
the 30-second grace first, and that path is covered by the hub test, not the
browser.

A returning owner takes the controls back immediately, even from a guest
partway through choosing. Simple, and a surprise for the guest — ADR-0024 says
what to change if it annoys.

### What is actually exported

`sociald` serves Prometheus metrics on a second port (`METRICS_ADDR`,
default `127.0.0.1:9404`). A second port because the service's main port is
public — the browser opens the socket on it directly — and `/metrics` there
would publish the room count, the listener count and how well the service is
coping to anyone who asked.

| Metric | What it answers |
| --- | --- |
| `earshot_room_connections_active` | How many people are listening right now |
| `earshot_rooms_live` | How many rooms are held in memory, grace period included |
| `earshot_room_commands_total{command,outcome}` | What people press, and how often it is refused |
| `earshot_room_joins_total{kind}` | `fresh`, `current` or `stale` — how many reconnects cost nothing |
| `earshot_room_slow_clients_total` | Connections dropped for not draining their buffer |
| `earshot_room_sync_drift_seconds` | **The product's claim, as a number** |
| `earshot_room_clock_rtt_seconds` | The round trip of the sample each client's clock is using |
| `earshot_room_corrections_total{action}` | `none`, `nudge`, `seek`, `reload` |
| `earshot_room_ready_seconds` | How long a client took to get a new track playable — what `LeadMs` should be chosen from |

The last four are reported by the clients, not measured here, and that is
unavoidable: whether two people hear the same second is a fact about two
browsers. Each client folds its numbers into the heartbeat it already sends,
so this costs no extra messages. They are self-reported, so they are clamped
and their labels come from a fixed set — an unclamped `driftMs` from a
browser is a `+Inf` bucket and a meaningless average, and a label taken
straight from a message is how a metrics endpoint grows a million series.

After one run of the browser suite, from the live endpoint:

```
earshot_room_joins_total{kind="fresh"} 2
earshot_room_joins_total{kind="current"} 1      # the reconnect, resumed
earshot_room_sync_drift_seconds_count 13
earshot_room_sync_drift_seconds_sum 0.568       # ~44 ms mean, including the bad-link phase
earshot_room_corrections_total{action="none"} 13
```

`earshot_room_ready_seconds` after the same run: two samples (host and guest),
0.037 s in total. That is the loopback floor — local disk, no network between
the client and the media origin — and **is not evidence that 1500 ms is too
long**. The lead has to cover the worst client, and the worst client is not on
this machine.

What the number is, precisely: the clock starts when the room's state message
arrives (so it includes asking for the playback ticket) and stops at the audio
element's first `canplay` for the new source. The design called for READY
messages and a PREPARE/READY barrier; what shipped has no such exchange — play
simply starts at `now + LeadMs` — so this is the nearest honest measurement of
the same quantity, and it is reported inside the heartbeat like the drift
numbers are. It is an upper bound on what a `play` needs when the track was
loaded earlier, and the right figure for someone who joins a room mid-track.
A `reload` correction loads the source again and is counted too.

Thirteen drift samples and not one correction needed: every reading was
inside the 50 ms dead zone, the degraded phase included.

### Reading the metrics

Prometheus joined the compose file behind a profile, with a scrape config and
three recording rules (`ops/prometheus`). The rules are tested with
`promtool test rules`, and the test found a real mistake on its first run: the
within-budget ratio divided by the number of readings, which with no readings
is 0/0 — `NaN`, not "no data". Every comparison an alert makes is false for
`NaN`, so a silent service would have read as neither healthy nor sick. The
divisor is now filtered to be non-zero, which makes the series absent instead.
That was then checked against a real `sociald` and a real Prometheus: the
target scraped, and the ratio came back empty rather than `NaN`.

Two things were not done from here. The compose service itself was not started,
because this environment has no Docker daemon, so the pinned image and the
`host.docker.internal` route are untested. And the ratio has not been
evaluated over real drift data, only over synthetic series in the unit test;
the first browser run with Prometheus attached will be its first real reading.

The scrape needs `METRICS_ADDR=0.0.0.0:9404`, because a container cannot reach
the loopback address the port binds to by default. That default stays, since
the port publishes room and listener counts.

### Chat

One frame type each way on the socket that was already there. `chat` in, with an
id the client made up; `chat` out, to everybody including the sender, once it is
stored. The decisions in it:

- **Stored, then said.** The other way round, a line everybody read could be
  missing for the next person to arrive.
- **The client names the message.** A client whose connection died cannot know
  whether its last line arrived. It sends everything unconfirmed again under the
  same id; the server finds the first copy and answers the sender with it, and
  the room hears nothing twice. Until the room says it back, the page shows the
  line as "sending…".
- **Arriving and coming back are the same thing**: the last 50 messages, merged
  by id. Somebody away for more than 50 has a gap, and is not told so.
- **Whoever has the invite code can read what was said before they came.** That
  follows from history being the room's and there being no membership to check.
- **The limit is a count over the messages**, 20 in any 60 seconds per person per
  room, inside the insert. One limit across tabs and pods with no counter in
  Redis; two tabs racing can overshoot it by one.
- **Chat may not delay the clock.** The read loop answers pings, and a ping
  waiting behind an insert reports a round trip that is not the network's. Each
  connection's chat runs beside it, in order.
  `TestASlowChatDoesNotDelayTheClock` locks the table and times a ping.
- **If Redis is down when a line is said**, it is stored but only heard on the
  sender's pod; the others get it with the history when they next connect.

`e2e:room` cuts the guest's connection and types a line in the same breath, and
checks that both pages show the same three lines once each. With the resend
taken out of the client it fails there.

### Across more than one pod

What shipped is [ADR-0025](adr/0025-rooms-live-in-redis-so-a-second-pod-can-serve-them.md):
the hub keeps only this pod's sockets, and everything two pods must agree on
goes through a `Backplane` with an in-memory implementation (the default, one
pod) and a Redis one (`REDIS_URL`). The design above held up; four things in it
did not survive contact:

- **Publishing after the compare-and-set is not the same as publishing in it.**
  The sketch above says "writes state → PUBLISH" as if that were one step. Two
  pods winning one after the other can publish in the opposite order, and
  `TestConcurrentSwapsOnTwoPodsAreAnnouncedInVersionOrder` fails on almost every
  run when the publish is moved out of the Lua script.
- **`ZADD room:{id}:members` cannot be the presence.** A single sorted set
  scored by last-seen has no way to forget a pod that died: its members look
  alive until each one's own score ages out, and a reader on another pod cannot
  tell "silent" from "gone". Presence is per pod, behind a per-pod alive key.
  Also dropped: the leader-pod reaper, which was only there to stop N pods
  broadcasting N leave events; here each pod announces only what it saw.
- **The clock was the process's.** See ADR-0025 decision 4.
- **A pod's death is a presence event with nobody left to announce it.** The
  first version let a dead pod's people vanish from the union, which had three
  faults, each now a test: a clean shutdown handed the owner's room to a guest,
  a pod restarted under the same `POD_NAME` kept its predecessor's listeners in
  the list for ever, and a quiet room was never told that somebody had gone.
  All three went away with one reading: a pod dying is its people *dropping*,
  at the time it was last heard from.
- **A lock per room per pod.** Without it, forty concurrent commands on one pod
  exhausted their compare-and-set retries against each other (the test that
  found it: 40 commands from two pods, `lost the race 8 times`).

Measured, once, on loopback with two sociald processes sharing a local Redis and
a round-robin TCP balancer in front: `e2e:room` passes all ten phases unchanged,
with the host and the guest on different pods (both pods' counters moved);
drift 0–1 ms, 38 ms on the 400 ms link, the guest took the controls 0.0 s after
the host closed the tab. That is a correctness result, not a latency one:
loopback hides the Redis round trip that a real deployment will pay.

A real `kill -9` of one of two sociald processes, with the default timings and
three socket clients, two of them on the pod that died: the one that reconnected
was back on the other pod a second later, `resumed`, with the room still playing
version 3; the one that did not was shown as reconnecting at 15.2 s and gone at
25.3 s (30 s after the dead pod's last heartbeat), with nobody touching the room.
`TestARoomSurvivesTheDeathOfThePodItWasOn` is the same in CI, on short timings.

Not run: a real deployment with Redis on another machine, a Redis failover, or a
pod killed under the browser suite.

### Names

The socket carries user ids and nothing else about a person. Names belong to
identity, so the page asks the BFF for them (`GET /users?ids=`), a hundred at a
time, and asks again about anybody who walks back in.

- **Not in the join ticket or the members message.** That would be a second
  copy with nobody to keep it fresh, and it would still not name the author of
  a chat line who left before this page arrived.
- **An email is never a fallback.** Somebody without a name is the first eight
  characters of their id, and the answer about other people has no email in it.
- **Names are not unique, so labels are.** Two people whose names look the same,
  or somebody called "you", get a piece of their id beside the name. Otherwise
  chat would let anybody speak as somebody else.
- A name may be in any script. Control characters and text-direction overrides
  are refused, because they change how the rest of the line reads.

Looking names up exposed an older fault. Renewing an expired access token gave
the page a new `authedFetch`, and the room's connection is an effect that
depends on it, so the room hung up and dialled again. It needed a request made
after the token's fifteen minutes, such as the ticket for the next track.
`e2e:room` now expires a token on arrival and counts the sockets opened: two
before the fix, one after.

### Moderation

The owner can take back a message or put out a person, and anybody can take
back a message of their own.

- **The owner, not whoever holds the controls.** A stand-in (ADR-0024) is chosen
  for having been there longest. That is a reason to let them pick the music and
  not to let them put people out, so both checks read the stored row.
- **A removed message keeps its row and loses its words**, and a constraint holds
  the table to that. The id has to survive: with the row gone, a client that
  never heard its message had arrived would send it again and bring it back.
- **Removing a person is a row in Postgres and then a hang-up.** The row is what
  keeps them out: `join` refuses the code they still hold, and the socket asks
  again after joining, because a ticket is good for a minute after it was
  minted. The hang-up is a published message to the pods, so the request can
  land on any of them. If it is lost they stay connected and hear the music
  until their next reconnect, but the insert refuses what they say.
- **Their place is not held.** The 30 s presence grace is for people who may be
  coming back.
- **The music stops for them.** Audio outlives a lost connection on purpose; a
  refusal is not one, and the client now pauses on any refused join.
- **It can be undone.** The owner sees who was removed and can let them back in.
- **It is weak against somebody determined**, who still has the code and can
  open another account. Changing the code answers that; see below.

This also turned up a fault in what "a slow client is dropped" meant. The hub
closed the connection's outgoing half and the socket stayed open: heartbeats
kept it alive, it stayed on the member list, and it never heard another word.
The writer stopping now ends the connection, and the client reconnects.

### Changing the code

"Nobody inside is thrown out" was true of the change and false a moment later.
A page comes back by the code in its link, so the first reload or dropped
connection after a change was refused, and the owner's remedy for one unwanted
guest slowly emptied the room.

- **The change writes down who is inside** (`room_admissions`), and they may
  come back by the room's id. Read from the shared presence, so the 30 s grace
  counts: somebody in a tunnel at that moment is inside.
- **Each change replaces the list.** Kept from one to the next it would collect
  people whom no change could ever shut out.
- **If the shared presence cannot be read, the code is not changed.** The member
  list falls back to what one pod knows; here that would shut out everybody on
  the others.
- **The client sends the code and the id together**, because it cannot know
  whether its code still works.
- Somebody who has a ticket and has not connected yet is not inside. They get
  in, and need the new code the next time.

### The limit on steering

Ten commands in ten seconds, per person and room, over all their tabs and every
pod. It slides: a counter that starts afresh every ten seconds would let twenty
through in one. A refused command is not counted, and costs the room nothing;
an accepted one makes every client re-seek, which is what this protects.
Commands that change nothing are counted too, since they are still announced.

### What many people turned up

[docs/17](17-load-test.md) has the numbers.

- **Moved while playing, a page has to stop until the start.** It played through the
  1500 ms that everybody gets to load, and was ahead by all of it.
- **A member list is not sent for each arrival.** A room is told at once, and then
  again once a moment is over that grows with the room: 100 ms, or 4 ms for each
  person in it. So with 500 inside a departure can take two seconds to show, and so
  can the controls passing to somebody else.

### Still open

- **A message published while a pod's Redis subscription is down is lost, not
  replayed.** Every state message is the whole state, so the next one corrects
  it, but a room that goes quiet stays wrong until somebody does something.
- **Prometheus scrapes one address.** The recording rules sum across pods, but
  `ops/prometheus/prometheus.yml` lists a single target; a real deployment needs
  service discovery there.
- **Presence does not survive Redis losing its data.** State is recreated from
  the stored row, but nobody re-asserts who is connected until they reconnect.
- **The two pods' clocks are now part of the sync budget** (ADR-0025). Nothing
  measures the skew between them; a startup check against Redis `TIME` would.
- `dj_rotation` is designed above and not built.
- **A name changed in another tab is not seen until its owner comes back into
  the room.** Nothing announces a rename; see *Names* above.
- **A message removed while somebody is away, and older than the last 50, stays
  on their page** until they reload: history is how they would hear of it.
- Removing a person removes the account, not the human, and leaves what they
  said; see *Moderation* above.
- Alerting. Prometheus now scrapes the metrics and records the three numbers
  that matter (`ops/prometheus`), but nothing watches them: no Alertmanager, and
  no dashboard beyond Prometheus's own graph page.
- `LeadMs` is still the 1500 ms guess. The measurement now exists
  (`earshot_room_ready_seconds`) but only holds loopback samples, which cannot
  justify changing it; it needs clients on real networks.
