# ADR-0018: `social-svc` owns the library

**Status:** Accepted · **Date:** 2026-12-01 · **Decided by:** Ulugbek
**Amends:** the service responsibility table in
[`02-architecture-c4.md`](../02-architecture-c4.md). The five-service limit in
[ADR-0005](0005-service-decomposition.md) is unchanged.
**Raised by:** Q3 in [`14-conceptual-model.md`](../14-conceptual-model.md).

## Context

Drawing the conceptual model exposed a gap that the architecture had never
closed. [`01-scope.md`](../01-scope.md) lists four Must-have capabilities
under *Library*:

- like / unlike tracks
- follow artists
- create, edit, delete playlists and reorder their tracks
- recently played

**No service owned any of them.** The responsibility table in
`02-architecture-c4.md` assigns rooms, catalog, playback, transcoding and
analytics, and stops. ADR-0005 caps the system at five services, so a new one
was not available without reopening that decision.

This is worth recording as a finding about process, not only about the model:
the gap survived a scope document, a C4 drawing and six ADRs. It was found by
listing entities and asking who owns each.

## Options considered

| Option | For | Against |
|---|---|---|
| **`social-svc`** ⭐ | Likes, follows and playlists are all *a user's relationship to content* — the same shape as room membership, which it already owns | Mixes a latency-sensitive WebSocket service with ordinary CRUD |
| `catalog-svc` | Physically near tracks and artists | Catalog is read-heavy reference data with a search projection; these are per-user writes with a completely different profile |
| A sixth service | Cleanest separation | Reopens ADR-0005 for four small tables |
| `playback-svc` | Already per-user and write-heavy | Its data is ephemeral; a playlist is the opposite |

## Decision

**`social-svc` owns the library**: `playlists`, `playlist_items`,
`track_likes`, `artist_follows`. Recently-played stays in `playback`, because
it is a property of listening rather than of a collection.

## Consequences

- `social-svc` is now two things: a real-time hub and a CRUD service. That is
  the cost, and it is accepted with the exit stated below rather than hoped
  away.
- **The exit is cheap by construction.** The library tables share no foreign
  keys with the room tables — a playlist does not reference a room, and a room
  does not reference a playlist. So if the WebSocket hot path ever suffers
  from CRUD load, moving the library out is a deployment change and a config
  change, not a data migration. *Keeping it that way is the constraint worth
  defending:* the day something in `playlists` references something in
  `rooms`, this exit closes.
- The bulkhead pattern from
  [`05-patterns-and-algorithms.md`](../05-patterns-and-algorithms.md) now has
  a concrete job inside one service: separate connection pools, so a slow
  playlist query cannot starve the room hub of database connections.
- `social-svc` is one of the two components written by hand rather than
  generated. The library CRUD is the gentler half of it, and a reasonable
  place to start before the WebSocket hub.
