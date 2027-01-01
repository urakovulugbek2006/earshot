# ADR-0028: One device plays at a time, and `playback-svc` says which

**Status:** Proposed · **Date:** 2026-12-31 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0021](0021-who-mints-the-playback-ticket.md)
(`playback-svc` owns playback *state*, not the tickets) and
[ADR-0026](0026-the-bff-joins-the-library-to-the-catalogue.md) (ids inside,
tracks added by the BFF).

## Context

"Pause on your laptop, open your phone, press play, and land on the same second"
is what week 4 is finished by. The place has to be kept by the server, and then
two devices can both claim to know it. If every report is believed, a laptop
left playing in another room and a phone overwrite each other every few seconds,
and neither finds out.

## Options considered

| | How | Why not |
|---|---|---|
| **A. Pressing play takes the playing; reports from anyone else are refused** ⭐ | A report names its device. Only one that says `take` moves the playing to a new one; the rest get `409 playing_elsewhere` and stop | — |
| B. The last report wins | Least code | The case above. The place kept is whichever of the two spoke last |
| C. A socket that tells the other device at once | What rooms do | A second kind of connection, kept open by everybody who listens, to make a hand-over take one second instead of up to ten |
| D. No single device; every device has its own place | Nothing to argue about | It is the feature, removed |

## Decision

**Option A.** `playback-svc` is one small service over the tables it has had
since week 0, behind the BFF like the rest.

- **The place is reported on every change and every 10 seconds**, and worked out
  from the last report when somebody asks, on the server's clock. So a phone
  picks up a laptop that is still playing on the second, not up to ten behind.
- **After 30 seconds of silence it is taken to have stopped** where it last said
  it was. A closed lid sends nothing, and the alternative is a track that
  "played" on to its end in a bag.
- **The next track starting by itself does not take.** Otherwise a device that
  had lost the playing would take it back at the end of every track.
- **Pressing play always asks first**, even with the track still loaded: another
  device may have got further since, and nothing tells this one.
- **A device is an open page**, not a browser. Two tabs are two players.
- **What was played is read off the same reports**: one from five seconds in or
  later, or the end. There is no second endpoint to forget to call.
- **Recently played is one line per track, 200 at most**, trimmed when a new one
  goes in. No job has to do it, and docs/15 said a job would.
- **A single track is put right after the current one and played; a playlist
  replaces the queue.** Pressing play in the catalogue must not lose what
  somebody lined up. A playlist is something to line up.
- **What has been played stays in the queue**, above what is playing, for Previous.
  When the queue is full (500) the oldest of that makes room for a new one.
- **The music does not wait for the queue.** The ticket comes from `catalog-svc`
  and the queue is saved beside it. With `playback-svc` down a track plays, and
  the page says that the queue was not saved.
- **All of it is in Postgres.** The architecture says Redis for "now playing". One
  write in ten seconds from each listener is a hundred a second for a thousand
  of them, and a place kept in memory only is one that a restart forgets.
- **In a room the player gives way.** It pauses at the door, and its strip,
  which is at the top as ADR-0011 has it, is not shown there.

## Consequences

- For up to ten seconds after play is pressed on the phone, the laptop plays too.
- Shuffle and repeat are not built. Repeat is a flag here. Shuffle is an order,
  and has to say whether it is one written into the queue or beside it. *Since
  decided in [ADR-0029](0029-shuffle-is-a-second-order.md): beside it.*
- `playback.queues` can belong to a room and `play_states` cannot. The shared
  queue of a room is still to be decided, and this does not decide it.
- Fractional keys moved from the library to `pkg/order`, since two services keep
  ordered lists now and neither may import the other.
- The service writes nothing to its outbox yet. `TrackPlayed`, for analytics, is
  week 7, and will be counted differently: this list forgets repeats. *Since
  built, in [ADR-0030](0030-a-play-is-thirty-seconds-heard.md).*

**What would change this decision:** wanting the hand-over to be instant, or the
phone to be a remote control for the laptop. Both need the server to speak
first, which is option C, and rooms already have a hub that does it.
