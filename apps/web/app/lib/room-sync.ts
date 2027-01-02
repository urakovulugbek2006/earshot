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
import { ChatLog, type ChatLine, type ChatMessage } from './chat.ts';

export type RoomState = {
  version: number;
  trackId?: string;
  status: 'playing' | 'paused';
  positionMs: number;
  startedAtMs: number;
};

/** The whole log each time rather than what changed: the page renders all of
 *  it, and an event it missed would otherwise be a message it never shows. */
export type RoomEvent =
  | { type: 'state'; state: RoomState }
  // `away` are those of `members` whose connection dropped and who are expected
  // back; the server gives up on them after half a minute.
  | { type: 'members'; members: string[]; away: string[]; host: string | undefined }
  | { type: 'chat'; lines: ChatLine[] }
  | { type: 'clock'; offsetMs: number; rttMs: number }
  | { type: 'drift'; driftMs: number; action: Action }
  | { type: 'status'; status: ConnectionStatus }
  | { type: 'error'; code: string; detail: string };

export type Action = 'none' | 'nudge' | 'seek' | 'reload';

/** `reconnecting` is its own state, not a flavour of `closed`: a page that
 *  says "closed" while it is in fact coming back makes people reload, which
 *  is the one thing that actually loses their place. */
export type ConnectionStatus = 'connecting' | 'open' | 'reconnecting' | 'closed';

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

/* ── reconnecting ─────────────────────────────────────────────────────────
   A socket dies for two quite different reasons: this one client's network
   blinked, or the service restarted and every client in every room is about
   to come back at once. The backoff is for the second case — a fixed delay
   turns a deploy into a thundering herd, and the jitter is what spreads it.
   The cap is low because the audio keeps playing while the socket is gone:
   waiting a minute to reconnect means a minute of nobody correcting drift. */
const RECONNECT_BASE_MS = 500;
const RECONNECT_CAP_MS = 10_000;
const RECONNECT_JITTER = 0.25;

/** Delay before attempt n (0-based), with jitter. Pure, so it has a test
 *  rather than a stopwatch. */
export function backoffMs(attempt: number, random: () => number = Math.random): number {
  const flat = Math.min(RECONNECT_BASE_MS * 2 ** Math.max(0, attempt), RECONNECT_CAP_MS);
  // ±25%: enough to spread a herd, not enough to make the wait surprising.
  return Math.round(flat * (1 + (random() * 2 - 1) * RECONNECT_JITTER));
}

/** performance.now(), never Date.now(): the latter jumps when NTP corrects
 *  the system clock or the user changes timezone, and a clock that jumps
 *  makes every client seek at once. */
const mono = () => performance.now();

/** Who the server says holds the controls. Absent, not empty-string, when it
 *  did not say: the page then falls back to the room's owner instead of
 *  treating "unknown" as "nobody". */
const hostOf = (msg: Record<string, unknown>): string | undefined =>
  typeof msg['host'] === 'string' && msg['host'] !== '' ? msg['host'] : undefined;

const membersOf = (msg: Record<string, unknown>): RoomEvent => ({
  type: 'members',
  members: (msg['members'] as string[] | undefined) ?? [],
  away: (msg['away'] as string[] | undefined) ?? [],
  host: hostOf(msg),
});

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

type Admission = { socketUrl: string; socketToken: string } | { refused: string };

export type RoomSyncOptions = {
  /** Fetches a socket address and a fresh ticket. Called for every attempt,
   *  not once: tickets live 60 seconds (pkg/ticket), so a reconnect after a
   *  two-minute tunnel needs a new one. `refused` means the room is no longer
   *  open to this user — closed, a revoked invite, put out by the host — and
   *  the client stops trying rather than hammering a door that will not open. */
  ticket(): Promise<Admission>;
  audio: HTMLAudioElement;
  /** Turns a track id into a playable URL. The room never carries one:
   *  playlist URLs expire (ADR-0017) and the room may outlive them. */
  resolveTrack(trackId: string): Promise<string>;
  on(event: RoomEvent): void;
};

export class RoomSync {
  private ws: WebSocket | null = null;
  private readonly clock = new ClockEstimate();
  private readonly chat = new ChatLog();
  private state: RoomState | null = null;
  private loadedTrack: string | null = null;
  private timers: ReturnType<typeof setInterval>[] = [];
  private startTimer: ReturnType<typeof setTimeout> | null = null;
  private retryTimer: ReturnType<typeof setTimeout> | null = null;
  private lastSeekAt = -Infinity;
  private stopped = false;
  private attempt = 0;
  /** The last correction, folded into the next heartbeat. The server cannot
   *  measure drift — it happens in two browsers — so this is how the
   *  product's central claim becomes a number on a graph. */
  private report: { driftMs: number; action: Action } | null = null;
  /** How long the last new track took to become playable. Separate from
   *  `report` on purpose: a track loaded while the room is paused has this and
   *  no drift, and tying them together would drop exactly that measurement. */
  private readyMs: number | null = null;
  private cancelReady: (() => void) | null = null;
  private onVisible: (() => void) | null = null;

  private readonly o: RoomSyncOptions;

  // Written out rather than a parameter property: the repo runs TypeScript
  // through Node's strip-only mode, which cannot erase `private x` in a
  // constructor signature because doing so would mean emitting code.
  constructor(options: RoomSyncOptions) {
    this.o = options;
  }

  connect(): void {
    void this.open('connecting');
    // Coming back to a backgrounded tab: setTimeout is clamped to a second
    // or more in the background, so the clock samples in there are late and
    // the drift corrector has been running on stale information. Resample
    // immediately rather than waiting up to thirty seconds for the next
    // scheduled resync.
    if (typeof document !== 'undefined' && this.onVisible === null) {
      this.onVisible = () => {
        if (document.visibilityState === 'visible') this.ping();
      };
      document.addEventListener('visibilitychange', this.onVisible);
    }
  }

  close(): void {
    this.stopped = true;
    this.clearTimers();
    if (this.onVisible !== null && typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', this.onVisible);
      this.onVisible = null;
    }
    this.ws?.close();
    this.ws = null;
  }

  private async open(status: 'connecting' | 'reconnecting'): Promise<void> {
    if (this.stopped) return;
    this.o.on({ type: 'status', status });

    let credentials: Admission;
    try {
      credentials = await this.o.ticket();
    } catch {
      // Could not even ask — usually the network, sometimes a BFF restart.
      // Worth retrying: the room itself said nothing.
      this.retry();
      return;
    }
    if ('refused' in credentials) {
      // An answer, and the answer is no. Retrying would be a loop.
      this.stopped = true;
      // The audio outlives a lost connection on purpose. This is not one.
      this.o.audio.pause();
      this.o.on({ type: 'status', status: 'closed' });
      this.o.on({ type: 'error', code: 'refused', detail: credentials.refused });
      return;
    }
    if (this.stopped) return;

    // The version this client last saw, so the server can say whether
    // anything happened while it was away. A resume that missed nothing
    // costs no re-seek, which is the difference between a blink and a jump.
    const resume = this.state === null ? '' : `&last_version=${this.state.version}`;
    const url = `${credentials.socketUrl}?ticket=${encodeURIComponent(credentials.socketToken)}${resume}`;
    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.attempt = 0;
      this.o.on({ type: 'status', status: 'open' });
      // Whatever the last connection took with it, or was typed since.
      for (const m of this.chat.unconfirmed) this.send({ type: 'chat', ...m });
      // Eight samples 200 ms apart, as the room fills. Enough to find a
      // good one; few enough to be done before the first track starts.
      for (let i = 0; i < 8; i++) setTimeout(() => this.ping(), i * 200);
      this.timers.push(setInterval(() => this.ping(), RESYNC_EVERY_MS));
      this.timers.push(setInterval(() => this.heartbeat(), HEARTBEAT_MS));
      this.timers.push(setInterval(() => void this.correct(), TICK_MS));
    };

    ws.onclose = () => {
      this.clearTimers();
      if (this.stopped) {
        this.o.on({ type: 'status', status: 'closed' });
        return;
      }
      this.retry();
    };

    ws.onmessage = (ev) => void this.receive(ev);
  }

  private retry(): void {
    if (this.stopped || this.retryTimer !== null) return;
    const wait = backoffMs(this.attempt);
    this.attempt++;
    this.o.on({ type: 'status', status: 'reconnecting' });
    this.retryTimer = setTimeout(() => {
      this.retryTimer = null;
      void this.open('reconnecting');
    }, wait);
  }

  /** The heartbeat says "still here", and carries this client's own
   *  measurements if it has made any since the last one. */
  private heartbeat(): void {
    const report = this.report;
    const readyMs = this.readyMs;
    this.report = null;
    this.readyMs = null;
    this.send({
      type: 'heartbeat',
      // Spread, not `undefined`: an absent field means "no measurement" to the
      // server, and JSON.stringify drops undefined but a null would not be.
      ...(report === null
        ? {}
        : { driftMs: report.driftMs, rttMs: this.clock.rttMs, action: report.action }),
      ...(readyMs === null ? {} : { readyMs }),
    });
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

  /** Says something, now or as soon as there is a connection. `again` is the id
   *  of a refused message being retried. */
  say(body: string, again?: string): void {
    const id = again ?? crypto.randomUUID();
    this.chat.add(id, body);
    this.o.on({ type: 'chat', lines: this.chat.lines });
    this.send({ type: 'chat', id, body });
  }

  /** Takes a message back, for everybody. */
  unsay(id: string): void {
    this.send({ type: 'unsay', id });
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
    if (this.retryTimer !== null) clearTimeout(this.retryTimer);
    this.retryTimer = null;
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
          this.o.on(membersOf(msg));
        }
        if (state === undefined) return;
        const resumed =
          msg['resumed'] === true &&
          state.trackId === this.loadedTrack &&
          !this.o.audio.paused;
        this.state = state;
        this.o.on({ type: 'state', state });
        // A resume that missed nothing: the audio element never stopped, so
        // re-applying would seek it for no reason. Leave it playing and let
        // the once-a-second corrector take care of whatever it drifted while
        // the socket was down.
        if (resumed) return;
        await this.apply(state);
        return;
      }
      case 'members':
        this.o.on(membersOf(msg));
        return;
      case 'chat':
        this.chat.heard((msg['messages'] as ChatMessage[] | undefined) ?? []);
        this.o.on({ type: 'chat', lines: this.chat.lines });
        return;
      case 'error':
        // About one message, so it belongs beside that message and not across
        // the top of the room.
        if (
          typeof msg['ref'] === 'string' &&
          this.chat.refused(msg['ref'], String(msg['detail'] ?? ''))
        ) {
          this.o.on({ type: 'chat', lines: this.chat.lines });
          return;
        }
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
      // From the moment the room said "this track", which includes asking for
      // the playback ticket: that is part of what the start lead has to cover.
      const askedAt = mono();
      this.cancelReady?.();
      audio.src = await this.o.resolveTrack(state.trackId);
      this.watchReady(audio, askedAt);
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
    // Stopped, if it was playing: moved and left running, it would be ahead of
    // the room by the whole wait.
    if (waitMs > 20) audio.pause();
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

  /** Time until the element can play what it was just given. Listened for
   *  after `src` is set, so a `canplay` from the previous track cannot be
   *  mistaken for this one; this is the number the server's start lead
   *  (`LeadMs`) is meant to be chosen from. */
  private watchReady(audio: HTMLAudioElement, askedAt: number): void {
    const done = (): void => {
      this.cancelReady = null;
      this.readyMs = mono() - askedAt;
    };
    audio.addEventListener('canplay', done, { once: true });
    this.cancelReady = () => audio.removeEventListener('canplay', done);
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
    this.report = { driftMs: drift, action };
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
