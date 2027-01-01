# ADR-0031: A genre is in the uploader's words

**Status:** Proposed · **Date:** 2027-01-01 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0027](0027-each-service-indexes-its-own-things.md), which
took the genre filter out of the contract because nothing had a genre

## Context

docs/08 wants results filtered by genre and a genre to browse. The tables for it
have been there since the first migration, as flat tags (docs/14), and nothing
ever wrote to them. Somebody has to say what genre a track is.

## Options considered

| | | Why not |
|---|---|---|
| **A. The uploader names it, in their own words** ⭐ | `&genre=Folk` with the upload, up to five. The first track of a genre makes it | — |
| B. The uploader picks from a fixed list | Nothing is ever spelled two ways | Somebody has to write the list, and it would be a list of what we have heard of. Shashmaqom would be "World" |
| C. Listeners tag what they hear | Says what people think it is, and not what was hoped | Needs votes, and somebody to settle them |
| D. Worked out from the audio | Nobody has to do anything | A model to run and to be wrong. It could fill in for A later |

## Decision

**A.**

- **One spelling for each.** Case and spaces do not make another genre, and the
  first way it was written is the way it is shown. A hyphen does: "hip-hop" and
  "hip hop" are two until somebody merges them.
- **The choice is the hundred with the most tracks.** Anybody can make one up, so
  there is no end to them.
- **A filter and not a page.** The same control narrows the catalogue and a
  search, and it is in the address, so a genre can be linked to.
- **Of artists and albums, those with a track of it.** Playlists have no genre, so
  a search narrowed to one leaves them out.
- **The index filters by the genre's id**, in `tracks_v2` and the other two, so
  that the filter is never made of something somebody typed. A genre's name does
  not find its tracks.

## What was measured

With 100,000 invented tracks, five times what is planned for, on one machine: 48 ms
for the list of genres, and up to 18 ms for a page of one of them once read into
memory. The slowest is a genre with a few hundred tracks, neither common enough
to turn up at once nor rare enough to start from.

## Consequences

- Nothing published so far has a genre, and nothing can give it one: a track
  cannot be edited yet. Until then only what is uploaded from now on has any.
- The indexes have new names, so they are filled again after the upgrade and a
  search answers `503` until then. The old three stay in the engine and can be
  deleted. While an older `catalogd` is still running it may take an event and
  put it only into them, so it has to be stopped first.
- A track does not say its genres where it is shown.

**What would change this decision:** the list turning into spellings of the same
few things. That is when B, or somebody who merges them, is worth it.
