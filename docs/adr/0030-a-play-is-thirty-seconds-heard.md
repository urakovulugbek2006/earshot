# ADR-0030: A play is thirty seconds heard, and it is counted from events

**Status:** Proposed · **Date:** 2027-01-01 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0005](0005-service-decomposition.md) (`analytics-svc`,
and projections from the event log), [ADR-0007](0007-transactional-outbox.md)
(the outbox) and [ADR-0027](0027-each-service-indexes-its-own-things.md) (no
broker for events with one reader).

## Context

An artist's page is to say how often each track was played, and the plan says
how: "derived from the event stream, not an incremented column", kept in
ClickHouse by `analytics-svc`. What it does not say is what a play is. The
numbers are public, so they are worth faking (docs/09, asset 5). And people
listen in two places that know nothing of each other: alone, which
`playback-svc` sees, and in rooms, which `social-svc` sees.

## Options considered

**What a play is**

| | | Why not |
|---|---|---|
| **A. Thirty seconds heard, by the server's clock** ⭐ | The time between two reports that both belong to one listen is added up, and at thirty seconds it is a play | — |
| B. The position got past thirty seconds | No need to add anything up | The position is whatever the player says. Dragging the handle would be a play, and so would a loop of requests |
| C. Half of the track, or its end | Fair to short tracks | Neither service knows how long a track is, and believing the player about it is B again |

**How it gets to be a number**

| | | Why not |
|---|---|---|
| **A. Outbox, then `analytics-svc`, then ClickHouse** ⭐ | Each service that sees listening writes the play down in the transaction it is part of, and a relay hands it over | — |
| B. The same through Kafka | As the plan says | A broker for one reader, as in ADR-0027. The relay is where it would go |
| C. A table in `playback` | One service and one engine fewer | Rooms would have to write there too, and the questions that come next (by day, by hour, unique listeners) are the ones docs/03 chose ClickHouse for |
| D. `plays = plays + 1` | One line | An event delivered twice is counted twice, and a wrong number cannot be worked out again |

## Decision

**A and A.**

- **One play a listen.** Going back to hear a part again is the same listen.
  Playing it again after its end is another one. Carrying on with it on another
  device is not.
- **A pause stops the clock and does not reset it.** Silence of more than thirty
  seconds counts for nothing, since nobody knows what happened in it.
- **A track shorter than thirty seconds has no plays.** The page then says nothing
  instead of "0 plays".
- **In a room each person has a play of their own.** A client measures its drift
  only while it is making a sound, and already sends that with the heartbeat, so
  somebody whose browser was not allowed to play is not counted.
- **The id of a room's play is worked out** from the room, the person, the track
  and when it was put on. Reconnecting to another pod, or opening a second tab,
  makes the same id, and the outbox takes an id once.
- **ClickHouse may be sent the same play twice** and keeps it once
  (`ReplacingMergeTree`, asked with `final`).
- **The page does not wait for it.** The BFF gives `analytics-svc` half a second,
  and without an answer leaves `plays` out. Not known is not 0.
- **Services run without it.** With `ANALYTICS_URL` unset or nobody there, the plays
  wait in the outbox and are counted later.

## What was measured

Five million invented plays of 20,000 tracks, on one machine: the counts of the
hundred most played ones in 45 ms, reading a million rows. About 20 bytes a play
on disk, with ids that compress badly and little else in the row. The capacity
plan expects 1.8 million plays a year.

## Consequences

- A number is up to ten seconds behind the thirtieth second of listening, which
  is how often a player reports. In a room it is up to fifteen.
- One account can still make two plays a minute by leaving a track on, and many
  accounts can make many. Nothing looks for that yet. Every play is kept with who
  and when, so it can be looked for afterwards and the count made again.
- An event says that thirty seconds were heard and not how many. Skip points and
  "how much of it" need another event at the end of a listen.
- Plays are kept for good, with the account they belong to. Deleting an account
  (docs/08) has to reach ClickHouse too.
- ClickHouse is now needed to run `analytics-svc`, and nothing else needs it.
- Sent plays stay in both outboxes, as everything does there. It matters here
  sooner than elsewhere: nothing else is written every time somebody listens.

**What would change this decision:** money. If plays were ever paid for, the
client's word that it is making a sound would not be enough.
