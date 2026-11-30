# ADR-0017: Signed playlists with pre-signed segments

**Status:** Accepted · **Date:** 2026-11-30 · **Decided by:** Ulugbek
**Supersedes:** the access-control mechanism in the last consequence of
[ADR-0006](0006-audio-delivery.md), which proposed a 60-second signed master
playlist plus a path-scoped cookie valid for four hours. That is option B
below, and it was never written up as a decision.
**Resolves:** decision S1 in [`09-threat-model.md`](../09-threat-model.md).

## Context

Audio files are the asset most worth protecting (asset #1 and #3 in the threat
model). An unprotected segment URL is a permanent URL: paste it anywhere and it
keeps serving our bandwidth to anyone who follows it. That is not a theoretical
loss — it is a line on the hosting bill.

The catalogue is Creative Commons, so this is not about preventing copying. It
is about not becoming someone else's free CDN, and about user uploads, where
"licensed to share" does not apply.

## Options considered

| | How it works | Why not |
|---|---|---|
| **A. Signed playlist, pre-signed segments** ⭐ | The playlist request is authenticated; the `.m3u8` we generate contains segment URLs each signed with the same expiry | — |
| B. Signed cookie | A cookie scoped to the media path; the edge validates it per request | Needs media on the same site as the app. Breaks the moment media moves to a CDN domain, which is exactly what the capacity plan expects to happen |
| C. Obscure URLs only | Hope nobody finds them | A shared link is permanent. Not a control |

## Decision

**Option A, with a six-hour expiry.**

A playlist is about thirty lines of text we generate on every request anyway.
Signing each segment URL while writing it costs one HMAC per line and no extra
round trip. The signature covers the path and the expiry, so a URL cannot be
edited into a different track or a longer life.

Six hours: long enough to finish an album without the playlist going stale
mid-listen, short enough that a pasted link is dead by evening.

## Consequences

- **The signature must outlive the track, or the playlist must be
  refreshable.** Six hours against a ten-minute track leaves plenty of margin,
  but a room that stays open all evening will outlive it. The room client
  therefore has to re-fetch the playlist on a 403, not treat it as fatal — this
  belongs in the player state machine (step 5 of the plan) as an explicit
  `expired → refetch → resume` path, not as an error state.
- **Works with any CDN**, because the signature is in the URL rather than in a
  cookie the CDN would have to understand. This is the property option B did
  not have, and it is why the choice matters before week 3 rather than after.
- The signing key lives only on the service that generates playlists. It is a
  secret, so it does not go in an environment variable in the repo — see
  `09-threat-model.md`.
- A legitimately shared link stops working after six hours. That is the point,
  but it means "share this track" has to be a link to *our page*, never a link
  to the audio.

## What this does not do

It does not stop a determined person from downloading the audio — they can
simply play it and record. Nothing short of DRM does, and ADR-0006 rejected DRM
for good reasons. This control stops casual leeching and permanent hotlinks,
which is the honest level of protection for this catalogue, and the gap stays
documented rather than hidden.
