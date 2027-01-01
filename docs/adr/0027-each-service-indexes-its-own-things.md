# ADR-0027: Each service puts its own things in the search index, from its own outbox

**Status:** Proposed · **Date:** 2026-12-30 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0005](0005-service-decomposition.md) (nobody reads
another service's schema) and [ADR-0007](0007-transactional-outbox.md)
(projections come from the event log and are never dual-written).

## Context

One search box looks for tracks, artists, albums and playlists. The first three
are `catalog-svc`'s and the last is `social-svc`'s. The architecture calls
`catalog-svc` the owner of the search projection and the plan has it fed through
Kafka, which is not running yet. Nothing has read the catalogue's outbox so far:
every `TrackPublished` ever written is still waiting in it.

## Options considered

| | How | Why not |
|---|---|---|
| **A. Each service indexes what it owns** ⭐ | A goroutine in `catalogd` reads the catalogue's outbox into Meilisearch, one in `sociald` reads the library's. The BFF asks both and puts the answers side by side, as in [ADR-0026](0026-the-bff-joins-the-library-to-the-catalogue.md) | — |
| B. `catalog-svc` indexes everything, through Kafka | As the plan says | A broker, a relay and a consumer for events with exactly one reader each, in the same process that writes them |
| C. Write to the index where the row is written | Least code | The dual write ADR-0007 is about: the row commits, the call fails, and nothing ever says so |
| D. Postgres trigrams, no engine | One thing fewer to run | Good for one mistake in one word; ranking, prefixes and two mistakes would be ours to write. Still the fallback if Meilisearch is ever not worth its memory |

## Decision

**Option A.** `pkg/meili` is the client and the relay; each service says which
table is its outbox and what its things look like.

- **An event says which thing changed, not what it became.** That is read from
  the tables when it is indexed, so twice, late and out of order are harmless.
- **Marked as sent only when the engine has done it**, not when it has accepted
  it. Meilisearch reports a refused document in the task and nowhere else.
- **One pod at a time per outbox**, by an advisory lock, where ADR-0007 sketched
  `for update skip locked`. Two pods holding an event each for one track could
  write in the wrong order and leave the older text.
- **A missing index is filled from the tables.** So a wiped volume needs nobody,
  and a change to what is indexed is a change of its name (`tracks_v1`).
- **The index answers with ids and nothing else.** What is shown is read from
  Postgres, which also decides whether it may be: a withdrawn track or a playlist
  just made private is gone from the results at once, however late the index is.
- **Private and unlisted playlists are never sent to it.** Searching playlists
  needs an account, because opening one does.
- **Apostrophes are taken out of both sides.** O'zbek, O‘zbek and Oʻzbek are one
  name typed three ways, and unaided the engine does not find the correct one.
- **Two mistakes are forgiven from seven letters**, not Meilisearch's nine.
  "qurltoi" is a name of eight with two.
- **No answer is said to be no answer.** `503` when the catalogue half fails; the
  `playlists` field left out when the library half does. Never an empty list.

## What was measured

With 20,000 invented tracks, on one machine with everything else on it: median
5 ms and p99 54 ms with ten people asking at once, against a budget of 100 ms.
Filling the index from nothing took about 15 seconds. This is `catalog-svc`
answering, before the BFF and anybody's network.

Two mistakes in a random title (two letters swapped and one dropped) still found
it among the first twenty about nine times in ten, not always. A word under
seven letters is forgiven only one mistake, and the engine counts one in the
first letter as two.

## Consequences

- Something published is found up to about a second later. `GET /tracks` is for
  whoever cannot wait (docs/16).
- Rows stay in the outbox after they are sent. Nothing deletes them yet, here or
  in any other service.
- `earshot_outbox_unpublished_age_seconds` is how to know that the index is
  falling behind. catalogd has a metrics port now, for this.
- Both services hold the engine's master key. In production each should have one
  that opens only its own indexes.
- The contract lost `genre`: nothing in the catalogue has one, and a filter that
  is accepted and ignored is worse than none. *It is back, and does something, in
  [ADR-0031](0031-a-genre-is-in-the-uploaders-words.md).*

**What would change this decision:** a second reader of the same events. When
analytics or recommendations want `TrackPublished`, the relay publishes to Kafka
and this becomes the first consumer; `Project` does not change.
