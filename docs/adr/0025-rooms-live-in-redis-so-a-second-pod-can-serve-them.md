# ADR-0025: a room lives in Redis, so that a second pod can serve it

**Status:** Proposed · **Date:** 2026-12-27 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Implements:** *Scaling WebSockets across replicas* in
[docs/04](../04-listening-rooms-design.md), which chose Redis pub/sub and left
the details open. **Qualifies:** [ADR-0023](0023-the-room-outlives-its-last-listener.md)
(what survives a restart) and the `Clock` it relied on.

## Context

The hub held every room in one process's memory. That is a ceiling on the
service (one pod, however many listeners) and a single point of failure for
every room at once. docs/04 had already chosen the shape — state in Redis,
compare-and-set on `version`, pub/sub to the other pods — but not the parts
that turned out to decide whether it works: who orders the announcements, what
"present" means when some of the people are on another pod, whose clock it is.

## Options considered

| | How | Why not |
|---|---|---|
| **A. State and presence in Redis; pub/sub fan-out** ⭐ | Any pod serves any room. The hub keeps only its own connections; everything shared goes through a `Backplane` | — |
| B. Room affinity (consistent hashing) | Every room lives on exactly one pod | Rejected in docs/04: needs a coordination layer, makes rolling deploys painful, and the pod that owns a room is a single point of failure *for that room* |
| C. Sticky sessions at the ingress | Route by room id | Rejected in docs/04: couples routing to application meaning and breaks when scaling down |
| D. Postgres `LISTEN/NOTIFY` as the bus | No new moving part | The room's hot path would write to the same database as everything else; Redis is already in the stack for exactly this |

## Decision

**Option A, with four decisions inside it that the design document did not
make.**

1. **The announcement is published *inside* the compare-and-set.** One Lua
   script checks `version`, writes the new state, refreshes the room's TTL and
   `PUBLISH`es the message. Publishing from Go after the script returns looks
   equivalent and is not: two pods that both win in sequence can publish in
   the other order, and a client applying messages as they arrive ends on the
   older state. Redis runs the script atomically, so the order of the
   announcements *is* the order of the versions. (Checked on purpose: with
   the publish moved out of the script, the ordering test fails on almost
   every run.)
2. **Delivery is publish-only: every pod, the originating one included,
   delivers to its own connections from the subscription.** There is one route
   for a message to reach a client, so there is no case where the sender's pod
   delivers twice or earlier than the others. If Redis is unreachable, the
   `Hub` falls back to delivering locally, and counts it.
3. **Presence is per pod, and the readers take the union.** Each pod writes
   `{pod}|{user}` fields and a short-lived "alive" key of its own, refreshed
   every third of a TTL (15 s). When that key is gone, every connection the pod
   claimed is read as *dropped at the moment the pod was last heard from*, with
   nobody having to clean up after a process that cannot. Dropped, not gone:
   its people are reconnecting to another pod, and get the 30-second presence
   grace everybody else gets. A pod that shuts down properly says so and is
   treated the same way, only without the wait — otherwise every deploy would
   take each room away from an owner who was about to be back. The name a pod
   is configured with is only a label; a random suffix makes it unique, because
   a restarted process must not vouch for its predecessor's connections.
   Seniority (`since`) is read from all pods' entries on arrival, so it follows
   a person from one pod to the next.
4. **One wall clock for every pod.** `Clock` was the process's start time plus
   a monotonic reading, which is right for one process and meaningless
   between two: a room's `startedAtMs` chosen by pod A would be read against
   pod B's zero. It is now `time.Now().UnixMilli()`. **The price: the product's
   central claim now rests on the pods' clocks agreeing**, to well inside the
   250 ms budget. NTP gives that; a pod whose clock has drifted by a second
   would make the room start a second early or late for the clients it
   serves. Clients are unaffected by their own clocks (they estimate the
   server's, as before) — only the pods' agreement with each other matters.

Also: the controller is stored with the state, so it migrates for the whole
fleet at once; the room's TTL is 1.5 × the empty-room grace and is refreshed by
the pods that have people in it, so an abandoned room expires by itself;
commands to one room take a lock on the pod *and* the compare-and-set across
pods (the lock is not an optimisation — forty commands from one pod otherwise
spend their retries on each other).

`REDIS_URL` unset keeps today's behaviour exactly: the same interface, an
in-memory implementation, one pod.

## Consequences

- **A restart no longer empties the room.** The state outlives the process
  (ADR-0023's "it starts paused at zero" is now only true without Redis, or
  after the TTL).
- **Killing a pod mid-playback is survivable**, and tested: the room is found
  on the other pod as it was left and the clients reconnect. Whoever does not
  come back leaves the list when their grace runs out, although the pod that
  would have announced it is the one that died: every surviving pod watches the
  others' keys on its own heartbeat, works out the new list for itself, and
  tells its own connections only. No leader, and no duplicate broadcasts.
- **Messages published while a pod's subscription is down are not replayed.**
  A client that missed one is corrected by the next state (every state message
  is the whole state, not a delta) or by reconnecting, which sends it a
  snapshot. That is why the protocol never sent deltas, and a reason not to
  change that.
- **Redis is now in the hot path.** A command is one round trip to it plus one
  broadcast. Failures are counted (`earshot_room_backplane_errors_total{op}`)
  and a command that cannot be recorded is refused with `unavailable` rather
  than accepted somewhere nobody will hear it.
- **The two-pod browser suite exists to catch the thing the unit tests cannot:**
  CI runs `e2e:room` against two sociald pods behind a round-robin TCP
  balancer, and fails if either pod served no one (the run would then say
  nothing about two pods).

## What would change this decision

- Real traffic showing the Redis round trip on the command path is a
  measurable part of the 250 ms budget — then room affinity (option B) buys it
  back, at the cost it was rejected for.
- Pod clocks that cannot be kept in agreement (an environment with no NTP) —
  then the pods need a shared time source, and Redis `TIME` is the obvious
  one, at a round trip per read.
- A need for *history* (replaying what a client missed): that is a stream, not
  pub/sub.
