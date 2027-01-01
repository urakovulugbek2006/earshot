# ADR-0026: the BFF joins the library to the catalogue

**Status:** Proposed · **Date:** 2026-12-28 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0005](0005-service-decomposition.md) (nobody reads
another service's schema) and [ADR-0018](0018-social-owns-the-library.md)
(`social-svc` owns the library).

## Context

A playlist is a list of track ids in `social`. What each one is called, who made
it and whether it may still be played is in `catalog`. The screen needs both,
and neither service may look in the other's tables.

## Options considered

| | How | Why not |
|---|---|---|
| **A. The BFF asks both** ⭐ | `social-svc` answers with ids, the BFF asks `catalog-svc` about them a hundred at a time and puts the answers side by side | — |
| B. `social-svc` asks `catalog-svc` | The library answers with whole tracks | The service with the room hub in it would wait on another one, and the two could no longer be released apart |
| C. `social-svc` keeps a copy of the titles, fed by events | No second request | A copy to keep fresh, and needs Kafka, which is not running yet. Worth it when the second request is measured to hurt, not before |
| D. The browser asks both | No work on the server | Two round trips over somebody's phone connection instead of one inside the network |

## Decision

**Option A.** `services/bff/src/library.ts`.

- **A withdrawn track is `null` and keeps its place.** The catalogue leaves out
  what it no longer serves, and the page says "No longer available".
- **A catalogue that does not answer is an error**, never a playlist of nulls.
  Told that everything they saved is gone, people believe it.
- **The other way round is not an error.** `GET /tracks` says which tracks the
  listener likes; when `social-svc` does not answer, the tracks go out without
  saying. The catalogue does not go down with the library.
- **Whether a track exists is asked before it is saved.** `social-svc` cannot
  tell a track id from a random one, so liking or adding checks with the
  catalogue first.
- **Artists somebody follows go the same way**: ids from `social-svc`, names
  from the catalogue, null for one with nothing left to hear.
- **On `/tracks`, a token that has expired is refused**, although no token is
  needed there. Ignored, it would show somebody that they like nothing.

## Consequences

- A full playlist of 500 is five requests to the catalogue at once, and five to
  the library about likes. That bounds a playlist's size: `MaxItems`.
- The BFF now does a third thing besides holding the session and forwarding an
  identity. It still decides nothing: who may read or change a playlist is
  answered by `social-svc`.
- A track withdrawn between the check and the write is saved anyway. It shows
  as unavailable, which is what it would have become a moment later.

**What would change this decision:** a second screen that joins more than two
services, or the playlist page being slow and the join being why. The first
argues for a composition layer with rules of its own, the second for option C.
