# ADR-0023: a room outlives its last listener by a minute

**Status:** Accepted · **Date:** 2026-12-12 · **Decided by:** Ulugbek
**Qualifies:** *Core decision: the server owns the clock* in
[docs/04](../04-listening-rooms-design.md) — the server owns the clock, so the
server is also what forgets it.

## Context

Room state lives in memory: which track, playing or paused, a position, and
the server time that position was true at. It is deliberately not in
Postgres — it changes several times a minute, nothing outside the room needs
it, and a row per command would be a write-heavy table nobody reads.

The first implementation deleted a room the moment its last connection went,
reasoning that a room with nobody in it holds no position worth keeping.

That is true of an empty room and false of a dropped connection, and from the
server's side the two are identical. A browser that loses its network sends
no close frame; it simply stops. So a listener whose phone went through a
tunnel came back to a room that had been destroyed and recreated: version 1,
nothing loaded, paused at zero. **The audio in their browser was still
playing**, because a dead socket does not stop an audio element — so the page
would then dutifully pause it. One listener, three seconds of bad Wi-Fi, and
the product has stopped working.

## Options considered

| | How | Why not |
|---|---|---|
| **A. Keep the room for a grace period** ⭐ | An empty room is marked, not deleted; a janitor sweeps the ones still empty a minute later | — |
| B. Delete on empty, restore on rejoin | Write the state to Postgres on every command, read it back when someone arrives | A write per play, pause and seek, for a value whose whole point is that it is current. The stale-read problem is worse than the one being solved: the position that was true when the room emptied is wrong by exactly the time since |
| C. Never delete | Simplest code | A leak of one room per room ever opened. Small, and unbounded, which is the part that matters |
| D. Keep rooms in Redis with a TTL | Where this goes with a second pod anyway | Right answer, wrong week. It is an infrastructure dependency bought to solve a problem a timestamp solves, and it does not become wrong later — the grace period is the same idea with the TTL in a different place |

## Decision

**Option A, with a grace period of one minute** (`rooms.EmptyRoomGrace`).

`Leave` marks the room empty and records when. `Sweep` drops the rooms that
have been empty for longer than the grace, and a janitor goroutine runs it
twice per grace period. A connection arriving inside the window finds the
same room object, the same version, and a track still playing.

The returning client sends the version it last saw
(`?last_version=`). If the room is still on that version the server says
`resumed: true`, and the client leaves its audio element alone — no re-seek,
no buffer barrier, nothing audible. If anything did happen while it was away
it gets the snapshot and applies it like any other state change.

A minute because it is longer than a tunnel, a lift or a Wi-Fi handover, and
short enough that an abandoned room is not held for an afternoon.

## Consequences

- **Memory is bounded by rooms-per-minute, not rooms-ever.** One small struct
  each.
- **A room that empties and refills after the grace starts paused at zero**,
  which is still the right behaviour — that is a new sitting, not a
  reconnection.
- **`last_version` is a hint and nothing more.** The server sends the full
  state regardless, so a client that lies about its version is corrected by
  the same message everyone else gets. It buys a smoother reconnect, never a
  permission.
- **Presence flapped on a reconnect.** The member list lost and regained the
  person. Fixed since: a connection that drops without a close frame stays in
  the list for 30 seconds (see *Presence* in docs/04's implementation notes).
- **This is the seam where Redis goes** (option D). `Hub` is the only thing
  that knows where room state lives, and a TTL on a Redis key is this
  decision expressed in infrastructure. Nothing above it changes.

> **Since [ADR-0025](0025-rooms-live-in-redis-so-a-second-pod-can-serve-them.md):**
> with `REDIS_URL` set the room's state is in Redis and outlives the process too;
> the "starts paused at zero after a restart" above describes the in-memory
> default. The grace is the same either way — it becomes the room's TTL.
