# ADR-0024: the owner of a room and whoever holds its controls are different things

**Status:** Proposed · **Date:** 2026-12-27 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Qualifies:** *Permission modes* in
[docs/04](../04-listening-rooms-design.md), whose chaos case says "host leaves →
host migrates to the longest-present member".

## Context

A `host_only` room had one idea of "the host": the user in the stored row, who
alone could press play. When that person left — closed the laptop, lost the
connection for good, walked away — the room stayed up with a play button
disabled for everybody, and no way to fix it short of making a new room.

"Host" was doing two jobs. It is who the room *belongs to* (closing it,
rotating its invite code, which are rows in Postgres and must not move), and it
is who may *steer playback right now* (live, in memory, and exactly the thing
that has to move when its holder is not there).

## Options considered

| | How | Why not |
|---|---|---|
| **A. Split them: an owner, and a live controller** ⭐ | `HostUserID` stays the owner. The live room has a `controller`, which starts as the owner, moves when the owner is gone, and returns when they are back | — |
| B. Rewrite the stored host on migration | Update the Postgres row to the new host | A network blink would change who owns the room, and give them the power to close it. Ownership is a fact about the room; presence is not |
| C. Open the room when the host leaves | Treat it as `open` until they return | Hands the controls to everybody, including people who joined a second ago. Migration should pick *one* person |
| D. Make the host's client the source of truth | | Ruled out in docs/04 before any of this: the room dies with the laptop |

## Decision

**Option A.** `Hub.Reconcile` decides the controller from who is actually here,
and runs whenever somebody arrives, leaves, or a presence grace runs out:

1. The owner, if present, holds the controls. A migrated controller is a
   stand-in; the person whose room it is gets it back by returning.
2. Otherwise the current controller keeps it while they count as present —
   which includes the 30-second presence grace of the previous change. **A
   network blink does not hand the room to somebody else.**
3. Otherwise the longest-connected member with a live connection, ties broken
   by user id so the answer never depends on map order.
4. With nobody connected, nothing changes. The next person to arrive is picked
   up by rule 3.

The answer travels in the message the room already sends when presence changes
(`members.host`, and `snapshot.host`), not in a message type of its own: a
client that misses one is corrected by the next announcement, and there is no
separate message to get ordered wrongly.

Closing the room and rotating the invite code keep checking the stored owner.

## Consequences

- **A returning owner takes the room back at once**, even from a guest who was
  mid-way through choosing a track. That is the simple rule, and a surprising
  one for the guest. If it proves annoying, the change is rule 1 only: let a
  migrated controller keep it until they leave.
- **Seniority survives a blink** (it is kept while somebody is "away"), so
  reconnecting does not send a long-standing listener to the back of the queue.
- **It does not bump the room's `version`.** Who holds the controls is not part
  of what everybody is playing; bumping it would make every client re-apply a
  state that had not changed.
- **`dj_rotation` is still unbuilt**, and will want this seam: a rotating DJ
  is a controller that moves on a schedule rather than on absence.
- **In memory only**, like the rest of the live room: a restart starts again
  with the owner holding the controls, which is the same reset the playback
  state gets.
