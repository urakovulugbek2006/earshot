# Spike: does a 2-second HLS ladder actually buy us room sync?

**Run:** 2026-11-30 · **Verdict: the rationale in
[ADR-0006](../../docs/adr/0006-audio-delivery.md) is false.**

## The claim under test

> Seek granularity is bounded by segment duration; synchronized room playback
> needs sub-250 ms accuracy. A conventional 6–10 second segment length would
> make the thesis feature impossible.
>
> — ADR-0006, written 2026-10-25

That sentence put 2-second segments into the architecture, and three documents
were then built on top of it: the capacity model (segment count drives request
rate), the listening-rooms drift table, and the Player UI. It had never been
measured.

## Method

One 120-second source file, encoded twice — nothing else differs, so the
comparison is of **the decision** rather than of the current choice.

```
source.wav   120 s, 48 kHz mono: quiet 440 Hz bed + a 30 ms 4 kHz click
             at every whole second
   ├── seg2s/  AAC-LC 128k, hls_time 2  → 61 segments
   └── seg6s/  AAC-LC 128k, hls_time 6  → 21 segments
```

Chromium (headless), `hls.js` 1.5.17, two independent browser contexts, served
over loopback HTTP. `run.mjs` / `run2.mjs` / `run3.mjs`; raw numbers in
`results*.json`.

**Pass 1 was wrong and is worth recording.** It seeked to a target, read
`currentTime` back, and reported an error of `0.0 ms` on every target in both
ladders. That is not a measurement — the HTML5 setter moves the *official
playback position* immediately, so reading it back returns your own assignment.
A number too clean to be true usually is.

So the click track became the instrument: route the element through an
`AnalyserNode`, detect the clicks, and compare `currentTime` at that instant
against the nearest whole second. That measures where the audio **actually
is**. Resolution is about ±50 ms, bounded by a 2048-sample FFT window (46 ms)
and 60 Hz frame sampling — good enough to tell 50 ms from 2,000 ms, not good
enough to claim sample accuracy.

## Results

### 1. Seek is not bounded by segment duration

Shift in audible position after a deliberately mid-segment seek, relative to a
cold start on the same ladder:

| Ladder | Seek landed | Into the segment | Shift vs cold start |
|---|---|---|---|
| 2 s | 18.790 s | 0.742 s | **−33.5 ms** |
| 2 s | 19.873 s | 1.825 s | **+4.3 ms** |
| 2 s | 21.317 s | 1.263 s | **−1.2 ms** |
| 6 s | 56.370 s | 2.226 s | **+72.6 ms** |
| 6 s | 59.619 s | 5.475 s | **+4.4 ms** |
| 6 s | 63.950 s | 3.790 s | **−4.1 ms** |

If the claim held, the 6-second row at 2.226 s into its segment would show a
shift of about **−2,226 ms**. It shows +72.6 ms, inside instrument noise.

The claim confused two different things. What segment duration bounds is the
**amount of data that must be fetched** before audio can resume — you need the
segment containing the target. It does not bound *where inside that segment you
may land*. For audio there is no keyframe constraint at all: an AAC-LC frame is
1024 samples, about 21 ms.

### 2. Coordinated start and free-running drift: no difference between ladders

Three runs each, two players told to start at one shared wall-clock instant:

| Ladder | Start spread | Drift p95 over 30 s, no correction |
|---|---|---|
| 2 s | 0.1 / 16.8 / 0.0 ms | 1.1 / 10.3 / 2.5 ms |
| 6 s | 16.8 / 0.0 / 0.2 ms | 4.5 / 1.0 / 1.2 ms |

The same distribution, and `16.8 ms` is one frame at 60 Hz — the spread is
quantized by the detector, not by the media. **A single run of this comparison
showed 0.2 ms against 16.7 ms and looked like a real effect. It was one noisy
sample.** Three runs cost two extra minutes.

### 3. `playbackRate` is a usable correction mechanism

| Asked | Observed | Error | Recovers 250 ms in |
|---|---|---|---|
| 1.02 | 1.01489× | −0.50% | 12.5 s |
| 0.98 | 0.98024× | +0.02% | 12.5 s |
| 1.002 | 1.00151× | −0.05% | 125 s |

The drift table in
[`04-listening-rooms-design.md`](../../docs/04-listening-rooms-design.md)
assumes a ±2% nudge closes a sub-250 ms gap without a seek. Confirmed, with the
honest caveat that 12.5 s is a long time to be 250 ms out — the correction
authority is real but weak, which is an argument for correcting early and
often rather than waiting for the threshold.

### 4. The media clock does not drift from the system clock

90 seconds at `playbackRate` 1.0, sampled at 2 Hz, least-squares fit:

```
player A: slope 1.0000000  (0 ppm, 0.0 ms/min)   worst residual 0.9 ms
player B: slope 1.0000002  (0 ppm, 0.0 ms/min)   worst residual 0.5 ms
A relative to B: −0.01 ms per minute
```

A 4-second window in pass 2 had suggested 1.00123× — which would have been
74 ms of drift per minute and would have eaten the entire budget alone. It was
noise. **A rate error needs a long window to measure; four seconds cannot see
0.1%.**

### 5. Two incidental corrections

| Claim in ADR-0006 | Measured |
|---|---|
| "~2–3% container overhead vs longer segments" | **1.4%** (2224 KiB vs 2172 KiB) |
| "`hls.js` is ~45 KB gzip" | **121.7 KiB** gzip for the full build; **88.1 KiB** for `hls.light` — which drops subtitles, alternate audio and EME, none of which a music app needs |

## What this spike does **not** settle

Stated plainly, because the temptation is to read a clean result as a finished
question:

1. **Inter-machine clock skew — the thing that actually causes drift in a real
   room.** Two browser contexts on one machine share one audio clock, which is
   why section 4 reads 0 ppm. Two laptops have two crystals, typically ±20–50
   ppm apart: 1.2–3 ms of divergence per minute, each way. That is the number
   the correction loop exists for, and **this environment cannot produce it.**
   It must be measured in week 6 against the real server with two real devices.
2. **Safari.** Native HLS, a different `playbackRate` implementation, and no
   `hls.js` in the path. The one browser where audio behaviour differs most is
   the one not tested here.
3. **Real networks.** Loopback has no jitter, no loss and no rendition
   switching. "Audible again" measured 13–32 ms here; over a 1 Mbps mobile link
   the segment fetch alone is ~256 ms at 2 s and ~800 ms at 6 s.
4. **Whether a 2% nudge is audible on music.** The source is a sine tone. 2% is
   ~35 cents of pitch shift; on sustained material a listener may well hear it.
   That needs an ear, not a test.

## Reproducing

```bash
cd spikes/hls-sync
./build-media.sh     # ffmpeg: source + both ladders, and fetch hls.js
node run.mjs         # seek readback (the flawed pass, kept deliberately)
node run2.mjs        # click-track ground truth, playbackRate, repeated runs
node run3.mjs        # 90 s clock-skew fit
```

Media and `hls.min.js` are gitignored — they are generated, and 2 MB of
regenerable AAC does not belong in git.
