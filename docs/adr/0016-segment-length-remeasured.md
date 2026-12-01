# ADR-0016: Segment length, re-decided after measurement

**Status:** Accepted · **Date:** 2026-12-01 · **Decided by:** Ulugbek
**Supersedes:** the *rationale* of [ADR-0006](0006-audio-delivery.md). HLS,
AAC-LC and three renditions are unchanged; only the segment length and the
reasoning behind it are reopened.
**Evidence:** [`spikes/hls-sync/`](../../spikes/hls-sync/README.md)

## Context

ADR-0006 chose two-second segments on one sentence:

> Seek granularity is bounded by segment duration; synchronized room playback
> needs sub-250 ms accuracy. A conventional 6–10 second segment length would
> make the thesis feature impossible.

**Measured on 2026-11-30, that is false.** One source file, two ladders, and
`hls.js` in a real browser: a seek 2.226 s into a six-second segment landed
within 73 ms of the requested position, not 2,226 ms behind it. Start spread
and inter-player drift were statistically identical between ladders.

The sentence confused two things. Segment duration bounds **how much data must
be fetched before audio can resume** — the client needs the segment containing
the target. It does not bound **where inside that segment the player may land**.
For audio there is no keyframe constraint at all: an AAC-LC frame is 1024
samples, about 21 ms.

So the constraint that forced two seconds does not exist, and the decision
reverts to an ordinary engineering trade-off that was never made on its merits.

## What the measurement did and did not establish

Established: seek is position-accurate on both ladders; a ±2% `playbackRate`
nudge tracks to within 0.5% and closes 250 ms in 12.5 s; the media clock holds
0 ppm against the system clock over 90 s.

Not established, and this matters for how much weight the result can carry:
**inter-machine clock skew was not measurable.** Two browser contexts on one
machine share one audio clock. Two real devices sit ±20–50 ppm apart, which is
1.2–3 ms of divergence per minute — the thing the correction loop exists for.
Safari, real network jitter, and whether a 2% nudge is audible on music are all
still open. See the spike's "What this spike does not settle".

None of those open questions favours short segments. They are arguments about
the correction loop, not about segmentation.

## Options

Per 4-minute track, 128 kbps rendition, 5,000 tracks × 3 renditions:

| | 2 s *(current)* | **4 s** ⭐ | 6 s |
|---|---|---|---|
| Segments per track per rendition | 120 | 60 | 40 |
| Objects in storage | **1.8 M** | 900 k | 600 k |
| Segment requests per listener per track | 120 | 60 | 40 |
| …for a 40-person room | 4,800 | 2,400 | 1,600 |
| Segment size | 32 KB | 64 KB | 96 KB |
| Fetch time at 1 Mbps (≈ join/seek latency floor) | 256 ms | 512 ms | 768 ms |
| Container overhead (measured, vs 6 s) | 1.4% | ~0.7% | — |
| ABR reaction time (worst case) | 2 s | 4 s | 6 s |
| Sub-250 ms room sync | yes | **yes** | yes |

The last row is the whole point: it is `yes` everywhere, which is what the
measurement changed.

## Decision

**Four seconds.**

- It halves object count and request rate against the current choice. 1.8 M
  objects is not a theoretical cost — it is MinIO listing behaviour, backup
  duration, and the prefix-partitioning workaround ADR-0006 already had to
  specify to avoid hot prefixes.
- It keeps the two things short segments genuinely buy. A late joiner to a room
  performs a seek, so the segment fetch is a real part of join latency; ~512 ms
  on a slow link is acceptable, ~768 ms starts to feel broken. ABR reacting in
  4 s rather than 6 s matters on a train.
- Two seconds is now paying 3× the operational cost of 6 s for responsiveness
  nobody will perceive, on the strength of a requirement that turned out not to
  bind.

Two seconds would have been defensible on join latency and ABR responsiveness
alone, carrying the 1.8 M-object consequence explicitly. What it could no
longer say is that room sync requires it — and once that claim was gone, the
3x operational cost had nothing left to buy.

## Consequences of the recommended option

- The request-rate arithmetic halves: 60 segment requests per listener per
  track, 2,400 for a 40-person room. That lives in
  [`11-networking.md`](../11-networking.md) Part 4, not in
  `03-capacity-and-cost.md` as this ADR first said — the capacity document
  models egress, which is unchanged, because the bytes are the same whatever
  they are cut into.
- `docs/04-listening-rooms-design.md` is unaffected. Its drift table is about
  the correction loop, which the measurement supports.
- The late-join path in the room design gains a stated latency floor of ~512 ms
  on a slow link, which should appear in the coordinated-start sequence diagram
  as a real wait rather than an instant transition.
- Two further corrections from the same spike: container overhead is **1.4%**,
  not the 2–3% estimated; and `hls.js` is **121.7 KiB** gzip, not ~45 KiB. Use
  the `hls.light` build at **88.1 KiB** — it drops subtitles, alternate audio
  and EME, none of which a music app has any use for.

## The transferable lesson

The original number was not careless. It was reasoned, written down, linked to
a product requirement, and wrong — and because it was written down, a day of
measurement could find it. The failure mode worth naming is that **it was
load-bearing for five weeks before anyone checked it.**

A decision that constrains other decisions should carry the experiment that
justifies it, or an explicit note that it has not been run.
