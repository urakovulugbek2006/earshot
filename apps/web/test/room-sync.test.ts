/**
 * The arithmetic a room is made of.
 *
 * These functions decide whether two people hear the same thing at the same
 * moment, and how a client that lost its connection comes back. They are pure on purpose: no socket, no audio element,
 * no React — so they can be tested by reading numbers rather than by
 * opening four browsers and listening.
 */
import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import {
  ClockEstimate,
  actionFor,
  backoffMs,
  targetPositionMs,
  type RoomState,
} from '../app/lib/room-sync.ts';

const playing = (over: Partial<RoomState> = {}): RoomState => ({
  version: 1,
  trackId: 'a-track',
  status: 'playing',
  positionMs: 0,
  startedAtMs: 0,
  ...over,
});

describe('where the room is', () => {
  it('runs at one millisecond per millisecond once it has started', () => {
    const state = playing({ positionMs: 30_000, startedAtMs: 1_000 });
    assert.equal(targetPositionMs(state, 1_000), 30_000);
    assert.equal(targetPositionMs(state, 6_000), 35_000);
    assert.equal(targetPositionMs(state, 301_000), 330_000);
  });

  it('sits still inside the lead, rather than reporting a negative position', () => {
    // The server starts the room 1500 ms in the future so everybody can
    // buffer. A client that joins during that window must wait at the
    // start, not try to seek before the beginning of the track.
    const state = playing({ positionMs: 0, startedAtMs: 1_500 });
    assert.equal(targetPositionMs(state, 0), 0);
    assert.equal(targetPositionMs(state, 1_499), 0);
    assert.equal(targetPositionMs(state, 2_500), 1_000);
  });

  it('does not move while paused, however long you wait', () => {
    const state = playing({ status: 'paused', positionMs: 42_000, startedAtMs: 0 });
    assert.equal(targetPositionMs(state, 0), 42_000);
    assert.equal(targetPositionMs(state, 600_000), 42_000);
  });

  it('agrees between two clients whose clocks differ by their own error', () => {
    // Two browsers, same state, server times 4 ms apart because their
    // offset estimates are not identical. The gap in what they aim for is
    // exactly that 4 ms -- the formula adds nothing of its own.
    const state = playing({ positionMs: 10_000, startedAtMs: 0 });
    const a = targetPositionMs(state, 50_000);
    const b = targetPositionMs(state, 50_004);
    assert.equal(b - a, 4);
  });
});

describe('what to do about drift', () => {
  it('does nothing below the threshold of hearing', () => {
    for (const drift of [0, 20, -20, 49, -49]) {
      assert.equal(actionFor(drift, true), 'none', `${drift}ms`);
    }
  });

  it('nudges the rate for the band a seek would be worse than', () => {
    for (const drift of [50, -50, 120, -249]) {
      assert.equal(actionFor(drift, true), 'nudge', `${drift}ms`);
    }
  });

  it('seeks once it is audibly wrong', () => {
    for (const drift of [250, -250, 4_999]) {
      assert.equal(actionFor(drift, true), 'seek', `${drift}ms`);
    }
  });

  it('nudges instead of seeking while the cooldown holds', () => {
    // Without this the corrector oscillates: seek, overshoot, seek back.
    assert.equal(actionFor(1_000, false), 'nudge');
    assert.equal(actionFor(250, false), 'nudge');
  });

  it('gives up and reloads when something has gone badly wrong', () => {
    assert.equal(actionFor(5_000, true), 'reload');
    assert.equal(actionFor(-60_000, false), 'reload');
  });
});

describe('estimating the server clock', () => {
  it('prefers the lowest-RTT sample over the average', () => {
    const clock = new ClockEstimate();
    // One clean sample and two congested ones that disagree wildly. An
    // average would land between them; the truth is the clean one, because
    // offset error is bounded by rtt/2.
    clock.add({ offset: 1_000, rtt: 10 });
    clock.add({ offset: 1_300, rtt: 600 });
    clock.add({ offset: 700, rtt: 580 });
    assert.ok(
      Math.abs(clock.offsetMs - 1_000) < 310,
      `offset ${clock.offsetMs} should be pulled towards the clean sample`
    );
    assert.equal(clock.rttMs, 10);
  });

  it('takes the median of its best three, so one outlier cannot win', () => {
    const clock = new ClockEstimate();
    clock.add({ offset: 100, rtt: 10 });
    clock.add({ offset: 104, rtt: 12 });
    clock.add({ offset: 102, rtt: 14 });
    assert.equal(clock.offsetMs, 102);
  });

  it('discards a congestion spike once it has something to compare against', () => {
    const clock = new ClockEstimate();
    clock.add({ offset: 100, rtt: 10 });
    clock.add({ offset: 101, rtt: 11 });
    clock.add({ offset: 102, rtt: 12 });
    clock.add({ offset: 9_999, rtt: 400 }); // a bus went past the router
    assert.equal(clock.offsetMs, 101);
  });

  it('says so when it has nothing to go on', () => {
    const clock = new ClockEstimate();
    assert.equal(clock.ready, false);
    assert.equal(clock.offsetMs, 0);
  });

  // Found by the two-browser test, not by reading the code: with the
  // window never ageing, a guest whose link got permanently slower kept
  // its old best sample forever and threw away every honest measurement
  // after it. The readout sat at 0.9 ms while the wire was at 400.
  it('forgets samples once they are too old to mean anything', () => {
    let now = 0;
    const clock = new ClockEstimate(() => now);
    clock.add({ offset: 100, rtt: 10 });
    assert.equal(clock.ready, true);

    now = 95_000;
    assert.equal(clock.ready, false, 'a 95-second-old sample is not evidence');
    assert.equal(clock.offsetMs, 0);

    clock.add({ offset: 500, rtt: 400 });
    assert.equal(clock.offsetMs, 500, 'the new network is the one we are on');
    assert.equal(clock.rttMs, 400);
  });

  it('rides out one spike but believes a run of them', () => {
    let now = 0;
    const clock = new ClockEstimate(() => now);
    for (const rtt of [10, 11, 12]) {
      clock.add({ offset: 100, rtt });
      now += 1_000;
    }

    // One bad sample: a bus went past the router. Ignored.
    clock.add({ offset: 900, rtt: 400 });
    now += 1_000;
    assert.equal(clock.offsetMs, 100, 'one spike must not move the estimate');

    // A second in a row: this is the network now, not a moment.
    clock.add({ offset: 905, rtt: 410 });
    now += 1_000;
    clock.add({ offset: 903, rtt: 405 });
    assert.ok(
      clock.offsetMs > 890,
      `after a run of slow samples the estimate should follow (got ${clock.offsetMs})`
    );
    assert.ok(clock.rttMs > 390, `and so should the reported rtt (got ${clock.rttMs})`);
  });
});

describe('backing off', () => {
  // The point of the backoff is not this client. It is the other five
  // hundred: a service restart drops every socket at once, and a fixed
  // delay brings them all back in the same millisecond.
  it('doubles, and stops doubling at the cap', () => {
    const flat = (n: number) => backoffMs(n, () => 0.5); // 0.5 -> no jitter
    assert.equal(flat(0), 500);
    assert.equal(flat(1), 1_000);
    assert.equal(flat(2), 2_000);
    assert.equal(flat(4), 8_000);
    assert.equal(flat(5), 10_000, 'capped');
    assert.equal(flat(50), 10_000, 'still capped, however long it has been failing');
  });

  it('spreads the herd', () => {
    // The extremes of the jitter, which is what a herd actually experiences.
    assert.equal(backoffMs(3, () => 0), 3_000, '-25%');
    assert.equal(backoffMs(3, () => 1), 5_000, '+25%');

    const waits = new Set(Array.from({ length: 50 }, () => backoffMs(3)));
    assert.ok(waits.size > 25, `50 clients produced only ${waits.size} distinct delays`);
  });

  it('never waits a negative or absurd amount', () => {
    for (const attempt of [-5, 0, 1, 100, 1e6]) {
      const wait = backoffMs(attempt);
      assert.ok(wait >= 300 && wait <= 12_500, `attempt ${attempt} waited ${wait} ms`);
    }
  });
});
