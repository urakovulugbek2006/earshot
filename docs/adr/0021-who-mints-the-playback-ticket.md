# ADR-0021: catalog-svc mints the playback ticket, for now

**Status:** Accepted · **Date:** 2026-12-12 · **Decided by:** Ulugbek
**Builds on:** [ADR-0017](0017-signed-playlists.md) (signed playlists),
[ADR-0005](0005-service-decomposition.md) (no cross-service DB reads).

## Context

`GET /tracks/{id}/playback` returns a **playback ticket**: a signed playlist
URL, when it expires, and which renditions exist. Something has to mint it,
and minting needs two things:

1. **The rendition keys** — `tracks/81/810c05ef…/128/index.m3u8`. These are
   rows in the `catalog` schema, and under ADR-0005 only catalog-svc may read
   them.
2. **The signing secret** — ADR-0017 says the key "lives only on the service
   that generates playlists".

Those two requirements do not obviously land on the same service, which is
why this needs deciding rather than assuming.

## Options considered

| | Who mints | Why not |
|---|---|---|
| **A. catalog-svc** ⭐ | It already holds the keys; it signs and returns the ticket | — |
| B. playback-svc | Would have to ask catalog over HTTP for the keys on every play, then sign. One extra hop on the hottest path in the app, to move thirty lines of code | |
| C. The BFF | The BFF shapes responses; it owns no domain rules. Giving it the media secret and the signing logic makes it a service pretending to be a shaper | |

## Decision

**Option A. catalog-svc mints the ticket.** It owns the rendition rows, so
it is the only service that can answer the question without a round trip,
and the signing secret goes to it alongside mediad's copy.

**playback-svc still exists and still owns playback *state*** — where a
listener is, across devices, and what a room is playing. A ticket is not
state; it is a URL with an expiry on it, derived entirely from rows catalog
already has.

## What would move it

One thing, named now so the decision can be revisited honestly: **an
entitlement check.** The day playing a track depends on who is asking — a
premium tier, a region restriction, a per-artist licence — the ticket stops
being derived from catalog rows alone, and must be minted by whatever
evaluates that rule. Catalog then goes back to answering only "what are the
keys for this track", and the signing secret moves with the minting.

Earshot has no entitlements. The whole catalogue is Creative Commons plus
user uploads, and everyone signed in may play everything. Building the hop
now would be building for a rule that does not exist.

## Consequences

- **Two services hold `MEDIA_SIGNING_SECRET`:** catalog-svc signs, mediad
  verifies. That is one more place a secret lives than ADR-0017 implies, and
  it is the price of not adding a hop. Both are internal services behind the
  BFF; neither is reachable from a browser.
- **The ticket is not an authorisation decision**, and the code should not
  read as if it were. It says "these bytes, until this time", nothing about
  who. The authentication that gates it happens one layer up, at the BFF.
- **The expiry is rounded up to the hour** (`pkg/sign`), so two listeners
  starting the same track within the same hour get byte-identical URLs and a
  CDN can cache them. A per-request expiry would give every listener their
  own cache key and defeat the cache entirely — this was found while building
  the signer, and it is the reason `sign.ExpiryFor` exists.
