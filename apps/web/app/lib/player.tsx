'use client';

import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react';

import { Panel, StatusChip } from '@earshot/ui';

import type { Track } from './library';
import { RequestFailed, useSession } from './session';

/** `as` is what was pressed: a playlist may hold one track twice. */
type Playing = { track: Track; as: string };
export type PlayerState =
  | { status: 'idle' }
  | ({ status: 'loading' | 'playing' | 'paused' } & Playing)
  | ({ status: 'error'; message: string } & Playing);

/**
 * One track at a time, for listening alone. `onEnded` hears which one finished,
 * and may well play another.
 */
export function usePlayer(onEnded?: (as: string) => void): {
  player: PlayerState;
  play: (track: Track, as?: string) => Promise<void>;
  panel: ReactNode;
} {
  const { authedFetch } = useSession();
  const [player, setPlayer] = useState<PlayerState>({ status: 'idle' });

  const audio = useRef<HTMLAudioElement | null>(null);
  // hls.js holds buffers and a worker, so an instance that is not destroyed
  // keeps fetching segments for a track nobody is listening to.
  const hls = useRef<{ destroy(): void } | null>(null);
  // Which press of Play is the latest. A ticket that arrives for an earlier
  // one would start a track over the one asked for since.
  const press = useRef(0);

  // Whatever happens to this page, the player stops. Leaving audio running
  // after a route change is the bug every music app ships once.
  useEffect(
    () => () => {
      press.current += 1;
      hls.current?.destroy();
      hls.current = null;
    },
    []
  );

  const play = useCallback(
    async (track: Track, as = track.id) => {
      const mine = ++press.current;
      const fail = (message: string) => {
        if (press.current === mine) setPlayer({ status: 'error', track, as, message });
      };
      hls.current?.destroy();
      hls.current = null;
      audio.current?.pause();
      setPlayer({ status: 'loading', track, as });

      let playlistUrl: string;
      try {
        // The ticket needs a session: segments are bandwidth, and bandwidth
        // is a bill (ADR-0021, and the 401 in the contract).
        const res = await authedFetch(`/tracks/${track.id}/playback`);
        if (!res.ok) {
          throw new RequestFailed(await res.json().catch(() => ({})), res.status);
        }
        ({ playlistUrl } = (await res.json()) as { playlistUrl: string });
      } catch (err) {
        fail(
          err instanceof RequestFailed && err.status === 401
            ? 'Sign in to listen.'
            : 'Could not get a playback ticket.'
        );
        return;
      }

      const el = audio.current;
      if (el === null || press.current !== mine) return;

      // Safari plays HLS natively and hls.js refuses to run there, so the
      // native path is not a fallback -- it is the only path on iOS, which
      // is half the phones a music app meets.
      if (el.canPlayType('application/vnd.apple.mpegurl') !== '') {
        el.src = playlistUrl;
        await el.play().catch(() => fail('Playback failed.'));
        return;
      }

      // Loaded on demand: hls.js is ~120 KiB (measured in spikes/hls-sync),
      // and a visitor who only browses should never pay for it.
      const { default: Hls } = await import('hls.js');
      if (press.current !== mine) return;
      if (!Hls.isSupported()) {
        fail('This browser cannot play HLS.');
        return;
      }
      const instance = new Hls({ enableWorker: true });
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
      await el.play().catch(() => {
        /* A browser that blocks autoplay is not an error: the controls work. */
      });
    },
    [authedFetch]
  );

  const became = (status: 'playing' | 'paused') =>
    setPlayer((p) => ('track' in p ? { status, track: p.track, as: p.as } : p));

  const panel = (
    <Panel
      title="Player"
      aside={
        player.status === 'playing' ? (
          <StatusChip tone="live">playing</StatusChip>
        ) : player.status === 'error' ? (
          <StatusChip tone="error">stopped</StatusChip>
        ) : null
      }
    >
      <div className="p-4">
        <p className="text-[12.5px]" data-testid="now-playing">
          {'track' in player ? player.track.title : 'Nothing selected'}
        </p>
        {player.status === 'error' && (
          <p role="alert" data-testid="player-error" className="mt-1 text-[11.5px] text-error">
            {player.message}
          </p>
        )}
        {/* The browser's own controls. A custom transport belongs with
            the room player, where position is shared; building one here
            would be a second thing to keep in sync. */}
        <audio
          ref={audio}
          controls
          className="mt-3 w-full"
          data-testid="player"
          onPlaying={() => became('playing')}
          // Only when it was playing: the pause that makes way for the next
          // track arrives after that one has been shown as loading.
          onPause={() => {
            if (player.status === 'playing') became('paused');
          }}
          onEnded={() => {
            if ('track' in player) onEnded?.(player.as);
          }}
        />
      </div>
    </Panel>
  );

  return { player, play, panel };
}
