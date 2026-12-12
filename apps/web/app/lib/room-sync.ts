/**
 * The client half of a listening room.
 *
 * The server never tells anybody where to be. It publishes four numbers —
 * which track, playing or not, a position, and the server time that
 * position was true at — and every client works out its own target:
 *
 *     playing: target = positionMs + (serverNow - startedAtMs)
 *     paused:  target = positionMs
 *
 * Everything else in this file exists to make those two lines usable in a
 * browser: estimating `serverNow`, and nudging an audio element towards the
 * target without it sounding like a skipping record.
 *
 * Framework-free on purpose. React re-renders; a clock must not.
 */

export type RoomState = {
  version: number;
  trackId?: string;
  status: 'playing' | 'paused';
  positionMs: number;
  startedAtMs: number;
};

export type RoomEvent =
  | { type: 'state'; state: RoomState }
  | { type: 'members'; members: string[] }
  | { type: 'clock'; offsetMs: number; rttMs: number }
  | { type: 'drift'; driftMs: number; action: Action }
  | { type: 'status'; status: 'connecting' | 'open' | 'closed' }
  | { type: 'error'; code: string; detail: string };

export type Action = 'none' | 'nudge' | 'seek' | 'reload';

/* ── the thresholds, in one place so they can be argued with ──────────────
   Below 50 ms nobody can hear it, and correcting costs an artefact you can.
   Above 250 ms it is two people listening to different things, which is the
   thing this feature exists to prevent. In between, a 2% rate change is
   about 35 cents of pitch — inaudible on music, and it glides back over a
   few seconds instead of jumping. */
const DEAD_ZONE_MS = 50;
const NUDGE_CEILING_MS = 250;
const SEEK_CEILING_MS = 5_000;
const NUDGE_RATE = 0.02;
/** A seek lands late, so aim slightly ahead of where the room will be. */
const SEEK_LEAD_MS = 150;
/** One hard seek per this long. Without it the corrector oscillates. */
const SEEK_COOLDOWN_MS = 5_000;

const TICK_MS = 1_000;
const RESYNC_EVERY_MS = 30_000;
const HEARTBEAT_MS = 10_000;

/** performance.now(), never Date.now(): the latter jumps when NTP corrects
 *  the system clock or the user changes timezone, and a clock that jumps
 *  makes every client seek at once. */
const mono = () => performance.now();

type Sample = { offset: number; rtt: number; at: number };

/** How long a sample is worth keeping. Two things make an old one wrong:
 *  the client's clock and the server's drift apart (quartz is good for tens
 *  of parts per million, which is tens of milliseconds an hour), and the
 *  network changes. Ninety seconds is three resyncs. */
const SAMPLE_LIFETIME_MS = 90_000;
/** Consecutive samples far worse than the kept best before we believe the
 *  network changed rather than hiccuped. */
const OUTLIERS_BEFORE_RESET = 2;

/**
 * Keeps the estimate of the server's clock.
 *
 * The offset error is bounded by rtt/2 and comes from *asymmetric*
 * latency, so the lowest-RTT sample is the most trustworthy one — not the
 * average, which mixes good samples with congested ones. Keep the best
 * three and take their median.
 *
 * But "best ever" is a trap, and a test caught it: with the window never
 * ageing, a client whose network got permanently worse kept a sample from
 * the old one forever and discarded every honest measurement after it as a
 * spike. So samples expire, and a run of samples that are all much worse
 * than the kept best is read as a changed network rather than a bad
 * moment — the window is thrown away and rebuilt.
 */
export class ClockEstimate {
  private best: Sample[] = [];
  private outliers = 0;
  private readonly now: () => number;

  constructor(now: () => number = () => performance.now()) {
    this.now = now;
  }

  add(sample: { offset: number; rtt: number }): void {
    const at = this.now();
    this.best = this.best.filter((s) => at - s.at < SAMPLE_LIFETIME_MS);

    const floor = this.best[0]?.rtt;
    if (floor !== undefined && sample.rtt > floor * 2 && this.best.length >= 3) {
      this.outliers++;
      // One bad sample is congestion. Several in a row is the network.
      if (this.outliers < OUTLIERS_BEFORE_RESET) return;
      this.best = [];
    }
    this.outliers = 0;

    this.best.push({ ...sample, at });
    this.best.sort((a, b) => a.rtt - b.rtt);
    this.best = this.best.slice(0, 3);
  }

  get offsetMs(): number {
    const live = this.live();
    if (live.length === 0) return 0;
    const offsets = live.map((s) => s.offset).sort((a, b) => a - b);
    return offsets[Math.floor(offsets.length / 2)] as number;
  }

  get rttMs(): number {
    return this.live()[0]?.rtt ?? 0;
  }

  get ready(): boolean {
    return this.live().length > 0;
  }

  private live(): Sample[] {
    const at = this.now();
    return this.best.filter((s) => at - s.at < SAMPLE_LIFETIME_MS);
  }
}

/** The whole point of the feature, in one function. */
export function targetPositionMs(state: RoomState, serverNowMs: number): number {
  if (state.status !== 'playing') return state.positionMs;
  const elapsed = serverNowMs - state.startedAtMs;
  // Negative means the room has not started yet: the server put the start
  // a moment in the future so everybody could buffer first.
  return elapsed < 0 ? state.positionMs : state.positionMs + elapsed;
}

/** What to do about a given drift. Separated out because it is a decision
 *  table, and a decision table deserves a test rather than a debugger. */
export function actionFor(driftMs: number, canSeek: boolean): Action {
  const size = Math.abs(driftMs);
  if (size < DEAD_ZONE_MS) return 'none';
  if (size < NUDGE_CEILING_MS) return 'nudge';
  if (size < SEEK_CEILING_MS) return canSeek ? 'seek' : 'nudge';
  return 'reload';
}

export type RoomSyncOptions = {
  socketUrl: string;
  socketToken: string;
  audio: HTMLAudioElement;
  /** Turns a track id into a playable URL. The room never carries one:
   *  playlist URLs expire (ADR-0017) and the room may outlive them. */
  resolveTrack(trackId: string): Promise<string>;
  on(event: RoomEvent): void;
};

export class RoomSync {
  private ws: WebSocket | null = null;
  private readonly clock = new ClockEstimate();
  private state: RoomState | null = null;
  private loadedTrack: string | null = null;
  private timers: ReturnType<typeof setInterval>[] = [];
  private startTimer: ReturnType<typeof setTimeout> | null = null;
  private lastSeekAt = -Infinity;
  private stopped = false;

  private readonly o: RoomSyncOptions;

  // Written out rather than a parameter property: the repo runs TypeScript
  // through Node's strip-only mode, which cannot erase `private x` in a
  // constructor signature because doing so would mean emitting code.
  constructor(options: RoomSyncOptions) {
    this.o = options;
  }

  connect(): void {
    this.o.on({ type: 'status', status: 'connecting' });
    const url = `${this.o.socketUrl}?ticket=${encodeURIComponent(this.o.socketToken)}`;
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.o.on({ type: 'status', status: 'open' });
      // Eight samples 200 ms apart, as the room fills. Enough to find a
      // good one; few enough to be done before the first track starts.
      for (let i = 0; i < 8; i++) setTimeout(() => this.ping(), i * 200);
      this.timers.push(setInterval(() => this.ping(), RESYNC_EVERY_MS));
      this.timers.push(setInterval(() => this.send({ type: 'heartbeat' }), HEARTBEAT_MS));
      this.timers.push(setInterval(() => void this.correct(), TICK_MS));
    };

    ws.onclose = () => {
      this.o.on({ type: 'status', status: 'closed' });
      this.clearTimers();
    };

    ws.onmessage = (ev) => void this.receive(ev);
  }

  close(): void {
    this.stopped = true;
    this.clearTimers();
    this.ws?.close();
    this.ws = null;
  }

  /** Commands. The server decides; this only asks. */
  load(trackId: string): void {
    this.send({ type: 'load', trackId });
  }
  play(): void {
    this.send({ type: 'play' });
  }
  pause(): void {
    this.send({ type: 'pause' });
  }
  seek(positionMs: number): void {
    this.send({ type: 'seek', positionMs: Math.max(0, Math.round(positionMs)) });
  }

  get serverNowMs(): number {
    return mono() + this.clock.offsetMs;
  }

  private send(msg: object): void {
    if (this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify(msg));
  }

  private ping(): void {
    this.send({ type: 'ping', t0: mono() });
  }

  private clearTimers(): void {
    for (const t of this.timers) clearInterval(t);
    this.timers = [];
    if (this.startTimer !== null) clearTimeout(this.startTimer);
    this.startTimer = null;
  }

  private async receive(ev: MessageEvent): Promise<void> {
    let msg: Record<string, unknown>;
    try {
      msg = JSON.parse(String(ev.data)) as Record<string, unknown>;
    } catch {
      return;
    }

    switch (msg['type']) {
      case 'pong': {
        const t2 = mono();
        const t0 = Number(msg['t0']);
        const t1 = Number(msg['t1']);
        this.clock.add({ offset: t1 - (t0 + t2) / 2, rtt: t2 - t0 });
        this.o.on({ type: 'clock', offsetMs: this.clock.offsetMs, rttMs: this.clock.rttMs });
        return;
      }
      case 'snapshot':
      case 'state': {
        const state = msg['state'] as RoomState | undefined;
        if (msg['members'] !== undefined) {
          this.o.on({ type: 'members', members: msg['members'] as string[] });
        }
        if (state === undefined) return;
        this.state = state;
        this.o.on({ type: 'state', state });
        await this.apply(state);
        return;
      }
      case 'members':
        this.o.on({ type: 'members', members: msg['members'] as string[] });
        return;
      case 'error':
        this.o.on({
          type: 'error',
          code: String(msg['code'] ?? ''),
          detail: String(msg['detail'] ?? ''),
        });
        return;
    }
  }

  /** Make the audio element match a state that just changed. */
  private async apply(state: RoomState): Promise<void> {
    const audio = this.o.audio;

    if (state.trackId !== undefined && state.trackId !== this.loadedTrack) {
      this.loadedTrack = state.trackId;
      audio.src = await this.o.resolveTrack(state.trackId);
    }
    if (state.trackId === undefined) {
      audio.pause();
      return;
    }

    if (this.startTimer !== null) {
      clearTimeout(this.startTimer);
      this.startTimer = null;
    }

    if (state.status === 'paused') {
      audio.pause();
      audio.currentTime = state.positionMs / 1000;
      return;
    }

    // The buffer barrier: the server put the start in the future so every
    // client could load and seek first. Seek now, start then.
    const waitMs = state.startedAtMs - this.serverNowMs;
    audio.currentTime = state.positionMs / 1000;
    if (waitMs > 20) {
      this.startTimer = setTimeout(() => {
        void audio.play().catch(() => {
          /* Autoplay policy. The page shows a button; this is not an error. */
        });
      }, waitMs);
      return;
    }
    // Joined late: start immediately at wherever the room already is, and
    // let the drift corrector finish the job.
    audio.currentTime = targetPositionMs(state, this.serverNowMs) / 1000;
    await audio.play().catch(() => {});
  }

  /** Once a second: where are we, where should we be, and what about it. */
  private async correct(): Promise<void> {
    const state = this.state;
    const audio = this.o.audio;
    if (this.stopped || state === null || state.status !== 'playing') return;
    if (!this.clock.ready || audio.paused || audio.readyState < 2) return;

    const target = targetPositionMs(state, this.serverNowMs);
    // Before the barrier there is nothing to correct towards.
    if (this.serverNowMs < state.startedAtMs) return;

    const drift = audio.currentTime * 1000 - target;
    const canSeek = mono() - this.lastSeekAt > SEEK_COOLDOWN_MS;
    const action = actionFor(drift, canSeek);
    this.o.on({ type: 'drift', driftMs: drift, action });

    switch (action) {
      case 'none':
        if (audio.playbackRate !== 1) audio.playbackRate = 1;
        return;
      case 'nudge':
        // Behind the room: speed up. Ahead of it: slow down.
        audio.playbackRate = drift < 0 ? 1 + NUDGE_RATE : 1 - NUDGE_RATE;
        return;
      case 'seek':
        audio.playbackRate = 1;
        audio.currentTime = (target + SEEK_LEAD_MS) / 1000;
        this.lastSeekAt = mono();
        return;
      case 'reload':
        audio.playbackRate = 1;
        this.loadedTrack = null;
        await this.apply(state);
        return;
    }
  }
}
