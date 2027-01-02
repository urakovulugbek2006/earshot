# ADR-0029: Shuffle is a second order beside the first, and `playback-svc` makes it

**Status:** Proposed · **Date:** 2027-01-01 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0028](0028-one-device-plays-at-a-time.md), which left it
open whether shuffle is an order written into the queue or beside it.

## Context

What plays next has to be the same on the phone and on the laptop, so a shuffled
order is something to keep and not something to work out each time. Turning
shuffle off has to give back the order things were lined up in. And the shuffle
has to keep an artist's tracks apart (see [the note](../notes/shuffle.md)), when
the service that has the queue does not know whose they are.

## Options considered

| | How | Why not |
|---|---|---|
| **A. A second key on each item, used while the queue is shuffled** ⭐ | `play_key` beside `sort_key`, both fractional. Off is forgetting one of them | — |
| B. Write the shuffled order into the queue | No new column | Turning it off has nothing to go back to |
| C. Each device shuffles for itself, from a seed kept with the queue | No order to store | Adding or moving one item changes everything after it, and two versions of the page shuffle differently |
| D. Pick the next track at random each time | Least code | Repeats one before another has played at all, and the queue page cannot show what is next |

## Decision

**Option A.**

- **The queue is answered in the order it plays in**, so nothing that reads it
  has to know about the second key. Moving an item moves it in the order on the
  screen and not in the other. Adding one puts it after the same item in both.
- **All of it is shuffled, with what is playing at the top.** Shuffling only
  what is still to come would leave out the top half of a playlist that was
  started in the middle.
- **Shuffle and repeat stay on** when the queue is replaced, as switches do. Play
  on a whole playlist then starts anywhere in it, and a track that was pressed
  starts with that one.
- **The BFF says whose the tracks are**, in groups, because it is the one that
  joins ids to the catalogue (ADR-0026). `playback-svc` keeps none of it.
- **Repeat is kept by the server and acted on by the player**, which is the one
  that hears a track end. Repeat one is about the end of a track: pressing Next
  still goes to the next.

## Consequences

- Going round a shuffled queue plays the same order again. Shuffling anew each
  time round would take a device that says "I have gone round", once.
- A device that is playing finds out that another one pressed shuffle when it is
  next looked at, as with any other change to the queue.
- An artist is the first one named on a track. Two tracks that only share a
  guest may end up next to each other.
- Making a queue looks the tracks up before saving it and no longer after. The
  number of requests is the same, and with the catalogue down the queue is now
  not saved, where before it was saved and the answer was an error.

**What would change this decision:** a queue that a room shares, where "what is
playing goes to the top" is said by whoever holds the controls, or queues much
longer than 500, where giving every item a key at once stops being cheap.
