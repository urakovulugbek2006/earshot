'use client';

/**
 * Listening alone: one track at a time, out of a queue, on one device at a time.
 *
 * Held above the router, like the session, so that going from one page to
 * another does not stop the music. The strip is at the top because that is
 * where what persists goes (ADR-0011), and it gives way to the room in a room.
 *
 * The queue and the place in it live in playback-svc, which is how another
 * device can carry on from here. The music does not depend on that: a track
 * plays whether or not the queue could be saved.
 */
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import { createContext, useContext, useEffect, useRef, useState, type ReactNode, type RefObject } from 'react';

import { Button, Num, StatusChip } from '@earshot/ui';

import { ArtistLinks } from './artist-links';
import { isPlayable, mmss, nextPlayable, queueFrom, type Item, type Mode, type Track } from './library';
import { RightsLine } from './rights';
import { RequestFailed, useSession } from './session';
import { VolumeControl } from './volume';

/** `itemId` is null until the queue has answered; `atMs` is where it was when this was said. */
type Playing = { track: Track; itemId: string | null; atMs: number };
export type PlayerState =
  | { status: 'idle' }
  | ({ status: 'loading' | 'playing' | 'paused' } & Playing)
  | ({ status: 'error'; message: string } & Playing);

type PlaybackState = {
  item: Item | null;
  positionMs: number;
  isPlaying: boolean;
  deviceId: string | null;
};

type Queue = Mode & { items: Item[] };

type Ctx = {
  player: PlayerState;
  /** Null until it has been read. */
  queue: Item[] | null;
  /** The queue could not be read, or a change to it was not saved. */
  trouble: string | null;
  /** Goes up each time a track has been played to its end. */
  finished: number;
  /** Right after what is playing, and now. The rest of the queue stays. */
  playNow(track: Track): void;
  /**
   * These become the queue, starting with the one at `at`. Null is wherever it
   * starts: the top, or anywhere if the queue is shuffled.
   */
  playAll(tracks: Track[], at: number | null): void;
  /** Something already in the queue. */
  playItem(item: Item & { track: Track }): void;
  toggle(): void;
  /** Rejects with what the server said, if it refused. */
  add(track: Track, where: 'next' | 'last'): Promise<void>;
  /** Shows `now` at once and saves it by `path`. */
  change(now: Item[], path: string, method: string, body?: object): void;
};

const PlayerContext = createContext<Ctx | null>(null);

/** Three of these fit in the time after which playback-svc stops believing it. */
const REPORT_EVERY_MS = 10_000;

export function PlayerProvider({ children }: { children: ReactNode }) {
  const { state: session, authedFetch } = useSession();
  const inRoom = usePathname().startsWith('/rooms/');

  const [player, setPlayer] = useState<PlayerState>({ status: 'idle' });
  const [queue, setQueue] = useState<Item[] | null>(null);
  const [mode, setMode] = useState<Mode>({ shuffled: false, repeat: 'off' });
  const [trouble, setTrouble] = useState<string | null>(null);
  const [elsewhere, setElsewhere] = useState(false);
  const [finished, setFinished] = useState(0);

  // What the event handlers and the answers that come back late look at. The
  // state above is what was drawn last, which may be a moment behind.
  const now = useRef<PlayerState>(player);
  const items = useRef<Item[]>([]);
  const how = useRef<Mode>(mode);
  const show = (state: PlayerState) => {
    now.current = state;
    setPlayer(state);
  };
  const lay = (list: Item[]) => {
    items.current = list;
    setQueue(list);
  };
  const playAs = (now: Mode) => {
    how.current = now;
    setMode(now);
  };
  const layAll = ({ items: list, shuffled, repeat }: Queue) => {
    lay(list);
    playAs({ shuffled, repeat });
  };

  const audio = useRef<HTMLAudioElement | null>(null);
  // hls.js holds buffers and a worker, so an instance that is not destroyed
  // keeps fetching segments for a track nobody is listening to.
  const hls = useRef<{ destroy(): void } | null>(null);
  // Which press of Play is the latest. A ticket that arrives for an earlier
  // one would start a track over the one asked for since.
  const press = useRef(0);
  /** The audio element holds what is shown. If not, it is only remembered. */
  const loaded = useRef(false);
  /** Somebody pressed play here, and playback-svc has not been told yet. */
  const taking = useRef(false);
  // One per open page and not per browser: two tabs are two players. Not made
  // up front, because it needs https or localhost and browsing does not.
  const device = useRef<string | null>(null);
  const deviceId = () => (device.current ??= crypto.randomUUID());

  async function ask<T>(
    path: string,
    method = 'GET',
    body?: object,
    init?: RequestInit
  ): Promise<T> {
    const res = await authedFetch(path, {
      ...init,
      method,
      ...(body === undefined
        ? {}
        : { headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) }),
    });
    if (!res.ok) throw new RequestFailed(await res.json().catch(() => ({})), res.status);
    return (res.status === 204 ? null : await res.json()) as T;
  }

  /* ── the queue ─────────────────────────────────────────────────────── */

  // One change after another, in the order they were made. The screen does not
  // wait for them, so a second one is often described in terms of the first.
  const line = useRef<Promise<unknown>>(Promise.resolve());
  const turns = useRef(0);
  function inLine<T>(fn: (turn: number) => Promise<T>): Promise<T> {
    const turn = ++turns.current;
    const result = line.current.then(() => fn(turn));
    line.current = result.catch(() => undefined);
    return result;
  }

  const readQueue = () =>
    inLine(async (turn) => {
      const all = await ask<Queue>('/queue');
      // Something was changed on the screen while this was on its way. That is
      // in line after it, and this answer does not have it.
      if (turn === turns.current) layAll(all);
    }).catch(() => setTrouble('Could not reach the queue.'));

  // What "next" is after. Not the item being shown, which has no id yet while
  // the one before it in line is still being added.
  const place = useRef<string | null>(null);

  async function add(track: Track, where: 'now' | 'next' | 'last') {
    const id = await inLine(async () => {
      const put = (after: string | null) =>
        ask<Item>('/queue/items', 'POST', { trackId: track.id, after });
      const after = where === 'last' ? null : place.current;
      const item = await put(after).catch((err: unknown) => {
        // Another device has made a different queue since. The end of that one
        // is as good a place as any.
        if (after !== null && err instanceof RequestFailed && err.status === 404) return put(null);
        throw err;
      });
      if (where === 'now') place.current = item.id;
      return item.id;
    });
    void readQueue();
    return id;
  }

  function save(request: (turn: number) => Promise<unknown>) {
    setTrouble(null);
    void inLine(request).catch(async () => {
      await readQueue();
      setTrouble('That was not saved. This is how the queue is now.');
    });
  }

  function change(list: Item[], path: string, method: string, body?: object) {
    lay(list);
    save(() => ask(path, method, body));
  }

  function changeMode(to: Partial<Mode>) {
    playAs({ ...how.current, ...to });
    save(async (turn) => {
      // What is on goes to the top, or shuffle would leave out as many tracks
      // as happened to land above it.
      const first = to.shuffled && place.current;
      const all = await ask<Queue>('/queue', 'PATCH', { ...to, ...(first && { first }) });
      if (turn === turns.current) layAll(all);
    });
  }

  /* ── playing ───────────────────────────────────────────────────────── */

  function unload() {
    press.current += 1;
    loaded.current = false;
    hls.current?.destroy();
    hls.current = null;
    audio.current?.pause();
  }

  async function start(
    track: Track,
    item: string | Promise<string>,
    { atMs = 0, take = true } = {}
  ) {
    unload();
    const mine = press.current;
    taking.current = take;
    if (typeof item === 'string') place.current = item;
    setElsewhere(false);
    setTrouble(null);
    show({ status: 'loading', track, itemId: typeof item === 'string' ? item : null, atMs });
    const fail = (message: string) => {
      if (press.current !== mine) return;
      loaded.current = false;
      show({ ...(now.current as Playing), status: 'error', message });
    };
    if (session.status === 'anonymous') return fail('Sign in to listen.');

    if (typeof item !== 'string') {
      void item.then(
        (itemId) => {
          if (press.current !== mine || !('track' in now.current)) return;
          show({ ...now.current, itemId });
          if (now.current.status === 'playing') report();
        },
        () => {
          if (press.current === mine) setTrouble('The queue was not saved. This one plays anyway.');
        }
      );
    }

    let playlistUrl: string;
    try {
      // The ticket needs a session: segments are bandwidth, and bandwidth
      // is a bill (ADR-0021, and the 401 in the contract).
      ({ playlistUrl } = await ask<{ playlistUrl: string }>(`/tracks/${track.id}/playback`));
    } catch (err) {
      return fail(
        err instanceof RequestFailed && err.status === 401
          ? 'Sign in to listen.'
          : 'Could not get a playback ticket.'
      );
    }

    const el = audio.current;
    if (el === null || press.current !== mine) return;

    // Safari plays HLS natively and hls.js refuses to run there, so the
    // native path is not a fallback -- it is the only path on iOS, which
    // is half the phones a music app meets.
    if (el.canPlayType('application/vnd.apple.mpegurl') !== '') {
      el.src = playlistUrl;
      if (atMs > 0) {
        el.addEventListener('loadedmetadata', () => (el.currentTime = atMs / 1000), { once: true });
      }
      loaded.current = true;
      await el.play().catch(() => fail('Playback failed.'));
      return;
    }

    // Loaded on demand: hls.js is ~120 KiB (measured in spikes/hls-sync),
    // and a visitor who only browses should never pay for it.
    const { default: Hls } = await import('hls.js');
    if (press.current !== mine) return;
    if (!Hls.isSupported()) return fail('This browser cannot play HLS.');
    const instance = new Hls({ enableWorker: true, startPosition: atMs / 1000 });
    hls.current = instance;
    instance.on(Hls.Events.ERROR, (_event, data) => {
      if (!data.fatal) return;
      // A 403 means the six-hour signature expired (ADR-0017). The fix is
      // another ticket, not an error message -- but only once, or a dead
      // track becomes an infinite loop against our own endpoint.
      fail(data.response?.code === 403 ? 'That link expired. Press play again.' : 'Playback failed.');
    });
    instance.loadSource(playlistUrl);
    instance.attachMedia(el);
    loaded.current = true;
    await el.play().catch(() => {
      // A browser that blocks autoplay is not an error: Play is still there.
      if (press.current === mine) show({ ...(now.current as Playing), status: 'paused' });
    });
  }

  const positionMs = () =>
    loaded.current && audio.current !== null
      ? Math.round(audio.current.currentTime * 1000)
      : 'track' in now.current
        ? now.current.atMs
        : 0;

  async function toggle() {
    const was = now.current;
    if (was.status === 'playing') return audio.current?.pause();
    if (!('track' in was) || was.status === 'loading') return;
    // Asked every time. Another device may have got further since this one was
    // paused, and nothing tells this one so.
    const mine = press.current;
    const state = await ask<PlaybackState>('/playback/state').catch(() => null);
    if (press.current !== mine) return;
    if (loaded.current && (state === null || state.item === null || state.deviceId === device.current)) {
      taking.current = true;
      await audio.current?.play().catch(() => undefined);
    } else if (state?.item?.track) {
      void start(state.item.track, state.item.id, { atMs: state.positionMs });
    } else if (was.itemId !== null) {
      void start(was.track, was.itemId, { atMs: was.atMs });
    } else {
      playNow(was.track);
    }
  }

  function seek(ms: number) {
    const was = now.current;
    if (loaded.current && audio.current !== null) audio.current.currentTime = ms / 1000;
    else if ('track' in was && was.itemId !== null) void start(was.track, was.itemId, { atMs: ms });
  }

  function skip(way: 'next' | 'previous') {
    const was = now.current;
    if (!('track' in was)) return;
    // Back is to the start of this one first, the way it has been since CDs.
    if (way === 'previous' && positionMs() > 3000) return seek(0);
    const list = way === 'next' ? items.current : [...items.current].reverse();
    // Asked for another one, and so "one" does not hold it here.
    const to = nextPlayable(list, (i) => i.id === was.itemId, how.current.repeat === 'all');
    if (to) playItem(to);
    else if (way === 'previous') seek(0);
  }

  const playItem = (item: Item & { track: Track }) => void start(item.track, item.id);

  function playNow(track: Track) {
    // Refused before the id is looked at.
    if (session.status === 'anonymous') void start(track, '');
    else void start(track, add(track, 'now'));
  }

  function playAll(all: Track[], from: number | null) {
    const anywhere = how.current.shuffled ? Math.floor(Math.random() * all.length) : 0;
    const { tracks, at } = queueFrom(all, from ?? anywhere);
    const track = tracks[at];
    if (track === undefined) return;
    if (session.status === 'anonymous') return void start(track, '');
    void start(
      track,
      inLine(async () => {
        const body = { trackIds: tracks.map((t) => t.id), first: at };
        const all = await ask<Queue>('/queue', 'PUT', body);
        layAll(all);
        // Shuffled, the one that was started is at the top.
        place.current = (all.items[all.shuffled ? 0 : at] as Item).id;
        return place.current;
      })
    );
  }

  /* ── telling playback-svc, and hearing from it ─────────────────────── */

  // In order as well: a "paused" that overtook a "playing" would leave the
  // other devices seeing this one play for half a minute more.
  const reports = useRef<Promise<unknown>>(Promise.resolve());

  function report(over: { finished?: boolean; isPlaying?: boolean } = {}) {
    const el = audio.current;
    if (el === null || !loaded.current || !('track' in now.current)) return;
    const { itemId } = now.current;
    if (itemId === null) return;
    const take = taking.current;
    taking.current = false;
    const mine = press.current;
    const body = {
      deviceId: deviceId(),
      itemId,
      positionMs: positionMs(),
      isPlaying: !el.paused,
      ...(take && { take }),
      ...over,
    };
    reports.current = reports.current
      // The last one leaves with the page, and has to outlive it.
      .then(() => ask('/playback/state', 'PUT', body, { keepalive: true }))
      .then(
        () => {
          if (over.finished) setFinished((n) => n + 1);
        },
        (err: unknown) => {
          if (press.current !== mine) return;
          if (err instanceof RequestFailed && err.problem.code === 'playing_elsewhere') {
            show({ ...(now.current as Playing), status: 'paused', atMs: positionMs() });
            unload();
            void readState();
          } else if (take) taking.current = true;
        }
      );
  }

  /** What is remembered, shown ready to be carried on with. */
  async function readState() {
    const mine = press.current;
    const state = await ask<PlaybackState>('/playback/state').catch(() => null);
    if (state === null || press.current !== mine) return;
    if (loaded.current && (state.item === null || state.deviceId === device.current)) return;
    unload();
    if (state.item?.track) {
      const { track, id: itemId } = state.item;
      place.current = itemId;
      show({ status: 'paused', track, itemId, atMs: state.positionMs });
      setElsewhere(state.isPlaying);
    } else show({ status: 'idle' });
  }

  const signedIn = session.status === 'signed-in';
  useEffect(() => {
    if (!signedIn) return;
    const look = () => {
      const { status } = now.current;
      if (document.visibilityState === 'visible' && status !== 'playing' && status !== 'loading') {
        void readState();
        void readQueue();
      }
    };
    look();
    document.addEventListener('visibilitychange', look);
    const leave = () => {
      if (now.current.status === 'playing') report({ isPlaying: false });
    };
    window.addEventListener('pagehide', leave);
    return () => {
      document.removeEventListener('visibilitychange', look);
      window.removeEventListener('pagehide', leave);
      // Signed out. What is on belongs to whoever that was.
      unload();
      show({ status: 'idle' });
      items.current = [];
      place.current = null;
      setQueue(null);
      playAs({ shuffled: false, repeat: 'off' });
      setTrouble(null);
    };
    // Everything in here reads what it needs from the refs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [signedIn]);

  const isPlaying = player.status === 'playing';
  useEffect(() => {
    if (!isPlaying) return;
    const timer = setInterval(report, REPORT_EVERY_MS);
    return () => clearInterval(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isPlaying]);

  // The room has its own sound, and two at once is none.
  useEffect(() => {
    if (!inRoom) return;
    if (now.current.status === 'loading') {
      unload();
      show({ ...now.current, status: 'paused' });
    } else audio.current?.pause();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [inRoom]);

  const became = (status: 'playing' | 'paused') => {
    if (!loaded.current || !('track' in now.current)) return;
    const { track, itemId } = now.current;
    show({ status, track, itemId, atMs: positionMs() });
    report();
  };

  return (
    <PlayerContext.Provider
      value={{
        player,
        queue,
        trouble,
        finished,
        playNow,
        playAll,
        playItem,
        toggle: () => void toggle(),
        add: async (track, where) => void (await add(track, where)),
        change,
      }}
    >
      {player.status !== 'idle' && !inRoom && (
        <Strip
          player={player}
          audio={audio}
          mode={mode}
          onMode={changeMode}
          note={trouble ?? (elsewhere ? 'Playing on another device. Play moves it here.' : null)}
          onToggle={() => void toggle()}
          onSkip={skip}
          onSeek={seek}
        />
      )}
      <audio
        ref={audio}
        data-testid="player"
        onPlaying={() => became('playing')}
        onPause={() => {
          // Only when it was playing: the pause that makes way for the next
          // track arrives after that one has been shown as loading. And the
          // end of a track is a pause too, which is dealt with below.
          if (now.current.status === 'playing' && !audio.current?.ended) became('paused');
        }}
        onSeeked={() => {
          if (now.current.status === 'playing' || now.current.status === 'paused') report();
        }}
        onEnded={() => {
          const was = now.current;
          if (!('track' in was)) return;
          report({ finished: true, isPlaying: false });
          const { repeat } = how.current;
          const isIt = (i: Item) => i.id === was.itemId;
          const next =
            repeat === 'one'
              ? items.current.filter(isPlayable).find(isIt)
              : nextPlayable(items.current, isIt, repeat === 'all');
          // Not a press of play: if another device has taken over since, this
          // one finds out instead of taking it back.
          if (next) void start(next.track, next.id, { take: false });
          else show({ ...was, status: 'paused', atMs: 0 });
        }}
      />
      {children}
    </PlayerContext.Provider>
  );
}

export function usePlayer(): Ctx {
  const ctx = useContext(PlayerContext);
  if (ctx === null) throw new Error('usePlayer must be used inside <PlayerProvider>');
  return ctx;
}

const AFTER = { off: 'all', all: 'one', one: 'off' } as const;

function Strip({
  player,
  audio,
  mode,
  onMode,
  note,
  onToggle,
  onSkip,
  onSeek,
}: {
  player: Exclude<PlayerState, { status: 'idle' }>;
  audio: RefObject<HTMLAudioElement | null>;
  mode: Mode;
  onMode: (to: Partial<Mode>) => void;
  note: string | null;
  onToggle: () => void;
  onSkip: (way: 'next' | 'previous') => void;
  onSeek: (ms: number) => void;
}) {
  const { track, status } = player;
  // Kept down here: it changes four times a second, and only this looks at it.
  const [ms, setMs] = useState(player.atMs);
  /** Where the handle is while it is being dragged. */
  const [held, setHeld] = useState<number | null>(null);

  useEffect(() => {
    setMs(player.atMs);
    const el = audio.current;
    if (el === null || (status !== 'playing' && status !== 'paused')) return;
    const tick = () => {
      // An element that has just been emptied says it is at zero.
      if (el.readyState > 0) setMs(el.currentTime * 1000);
    };
    el.addEventListener('timeupdate', tick);
    return () => el.removeEventListener('timeupdate', tick);
  }, [player, status, audio]);

  // A screen reader moves the handle without a key or a finger that is lifted.
  const gripped = useRef(false);
  const settle = useRef(() => {});
  useEffect(() => {
    if (held === null || gripped.current) return;
    const soon = setTimeout(() => settle.current(), 500);
    return () => clearTimeout(soon);
  }, [held]);

  const letGo = () => {
    gripped.current = false;
    if (held === null) return;
    setMs(held);
    setHeld(null);
    onSeek(held);
  };
  settle.current = letGo;
  const at = Math.min(held ?? ms, track.durationMs);

  return (
    <section
      aria-label="Player"
      data-player
      // Magnified, or on a phone on its side, it would be all there is to see.
      className="z-10 border-b border-hair bg-raised text-primary [@media(min-height:30rem)]:sticky [@media(min-height:30rem)]:top-0"
    >
      <div className="mx-auto flex w-full max-w-2xl flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2">
        <div className="min-w-32 flex-1">
          <p className="truncate text-[12.5px]" data-testid="now-playing">
            {track.title}
          </p>
          <p className="-m-1 truncate p-1 text-[11px] text-muted">
            <ArtistLinks of={track} />
          </p>
        </div>
        {status === 'playing' ? (
          <StatusChip tone="live">playing</StatusChip>
        ) : status === 'error' ? (
          <StatusChip tone="error">stopped</StatusChip>
        ) : null}
        <div className="flex gap-1">
          <Button size="sm" aria-label="Previous track" onClick={() => onSkip('previous')}>
            ◀◀
          </Button>
          <Button
            size="sm"
            variant="accent"
            aria-label={status === 'playing' ? 'Pause' : 'Play'}
            onClick={onToggle}
          >
            {status === 'loading' ? '…' : status === 'playing' ? '❙❙' : '▶'}
          </Button>
          <Button size="sm" aria-label="Next track" onClick={() => onSkip('next')}>
            ▶▶
          </Button>
        </div>
        <Link
          href="/queue"
          className="inline-flex items-center font-mono text-[10.5px] uppercase text-muted underline"
        >
          Queue
        </Link>
        <div className="flex basis-full items-center gap-3 text-[11px]">
          <Button
            size="sm"
            variant={mode.shuffled ? 'on' : 'quiet'}
            aria-label="Shuffle"
            aria-pressed={mode.shuffled}
            onClick={() => onMode({ shuffled: !mode.shuffled })}
          >
            <span className="text-[15px] leading-none">⇄</span>
          </Button>
          <Num tone="muted">
            <span data-testid="position">{mmss(at)}</span>
          </Num>
          <input
            type="range"
            aria-label="Position"
            aria-valuetext={`${mmss(at)} of ${mmss(track.durationMs)}`}
            className="min-w-0 flex-1 accent-accent"
            min={0}
            max={track.durationMs}
            step={1000}
            value={at}
            // Moved while it is dragged, and played from where it is let go:
            // every step in between would be another segment fetched.
            onChange={(e) => setHeld(Number(e.target.value))}
            onPointerDown={() => {
              gripped.current = true;
            }}
            onPointerUp={letGo}
            onKeyUp={letGo}
            onBlur={letGo}
          />
          <Num tone="muted">{mmss(track.durationMs)}</Num>
          {/* Three states, which aria-pressed does not have, so the name says which. */}
          <Button
            size="sm"
            variant={mode.repeat === 'off' ? 'quiet' : 'on'}
            aria-label={`Repeat: ${mode.repeat}`}
            onClick={() => onMode({ repeat: AFTER[mode.repeat] })}
          >
            <span className="text-[15px] leading-none">↻</span>
            {mode.repeat === 'one' && '1'}
          </Button>
        </div>
        <div className="flex basis-full flex-wrap items-center justify-between gap-x-3">
          <RightsLine of={track.rights} />
          <span className="ml-auto">
            <VolumeControl of={audio} />
          </span>
        </div>
        {player.status === 'error' && (
          <p role="alert" data-testid="player-error" className="basis-full text-[11.5px] text-error">
            {player.message}
          </p>
        )}
        {note !== null && (
          <p role="status" className="basis-full text-[11.5px] text-muted">
            {note}
          </p>
        )}
      </div>
    </section>
  );
}
