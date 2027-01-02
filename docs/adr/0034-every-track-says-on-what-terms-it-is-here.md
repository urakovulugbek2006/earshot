# ADR-0034: Every track says on what terms it is here, and its uploader says whose it is

**Status:** Proposed · **Date:** 2027-01-02 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows:** [ADR-0003](0003-catalog-source.md), which calls attribution
non-negotiable

Not written by a lawyer, and not read by one. That has to happen before this is
open to people we do not know.

## Context

ADR-0003 wants a licence, its address, a credit and a source on every track, and
on the screen. There was none of it. A track was whatever somebody sent, and a
listener could not tell who let it be here.

## Options considered

| What is asked | | Why not |
|---|---|---|
| **A. Whose it is, then one licence of a list** ⭐ | Every track can be shown the same way, and what makes no sense together cannot be said | Somebody with a licence that is not on it cannot send the track |
| B. A box to write in | Takes anything | Nobody can tell from it whether we may play the track |
| C. A box to tick: "I have the rights" | One click | Says nothing to a listener, and a Creative Commons track needs its maker named |

## Decision

**A.**

- **Two cases.** The music is the uploader's own, and then they choose any licence,
  *all rights reserved* as well. Or it is somebody else's, and then it needs a
  Creative Commons licence and the page it was taken from. The form has neither
  chosen: it is a statement, and has to be made.
- **No source means it is their own.** That is how it is stored and what the
  contract says. Two fields could contradict each other.
- **"A friend allowed it" is not a choice.** We cannot see that, and a listener
  cannot either. The friend can have an account.
- **The list is Creative Commons 4.0 and 3.0, and CC0**, by their SPDX names. 3.0
  since a track has the licence that its maker chose, and a lot of music is older
  than 4.0. The catalogue gives the name and the address with each track, so that
  nobody else has to have the list to show it.
- **All of it is there wherever a track is heard**: in the player and in a room,
  never cut short. A list has the licence alone, as a link to its text.
- **The uploader can change it**, all of it at once. A source that stayed behind
  with another licence would be untrue.
- **A source is http or https with a host**, in the service and in a check. It is
  a link that strangers follow, so it opens in a tab of its own and passes nothing
  on.
- **Refused without it, everywhere.** A terminal says `&licence=` too. What was
  here before has none and shows none. It can still be heard, renamed and hidden,
  and the form asks when it is next edited.

## Consequences

- **Nobody can check all of it.** An uploader can say that anything is theirs. A
  moderator listens first ([ADR-0035](0035-a-moderator-listens-first.md)), and
  uploading stays by invitation until there is a way for a maker to complain.
- **A licence that was given cannot be taken back** from whoever has the track by
  then. The form says so. We keep no record of what it was before.
- Re-encoding is allowed under the ND licences: both versions let a work be put
  into another format. Cutting or mixing one would not be.
- **NC means that this cannot earn money** without leaving those tracks out.
- **Open:** Creative Commons forbids technical measures that keep people from what
  the licence allows, and our playlists are signed
  ([ADR-0017](0017-signed-playlists.md)). Whoever wants the file can get it from
  the source, if there is one. There is no download here.
- A Jamendo importer has the fields it needs.

**What would change this decision:** a lawyer. Or somebody with music under a
licence that is not on the list.
