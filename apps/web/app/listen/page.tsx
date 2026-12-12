'use client';

/**
 * The catalogue, and a player that actually plays it.
 *
 * Browser -> Next (rewrite) -> BFF -> catalog-svc -> Postgres for the list,
 * then a signed playlist URL and HLS segments straight from the media origin.
 * This is the first page where the whole system is doing something a person
 * would recognise as the product.
 */
import Link from 'next/link';
import { useCallback, useEffect, useRef, useState } from 'react';

import { Button, Label, Panel, StatusChip } from '@earshot/ui';

import { RequestFailed, useSession } from '../lib/session';

type Artist = { id: string; name: string };
type Track = {
  id: string;
  title: string;
  durationMs: number;
  album: { id: string; title: string; kind: string; artist: Artist };
  artists: (Artist & { role: string })[];
};

type PlayerState =
  | { status: 'idle' }
  | { status: 'loading'; track: Track }
  | { status: 'playing'; track: Track }
  | { status: 'paused'; track: Track }
  | { status: 'error'; track: Track; message: string };

const mmss = (ms: number) => {
  const total = Math.round(ms / 1000);
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
};

export default function Listen() {
  const { state, authedFetch } = useSession();
  const [tracks, setTracks] = useState<Track[] | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const [player, setPlayer] = useState<PlayerState>({ status: 'idle' });

  const audio = useRef<HTMLAudioElement | null>(null);
  // hls.js holds buffers and a worker, so an instance that is not destroyed
  // keeps fetching segments for a track nobody is listening to.
  const hls = useRef<{ destroy(): void } | null>(null);

  useEffect(() => {
    let cancelled = false;
    // Browsing needs no account, so this is a plain fetch -- see the note on
    // the BFF route: a shop window does not ask for a password.
    void fetch('/api/v1/tracks?limit=50')
      .then(async (res) => {
        if (!res.ok) throw new Error(String(res.status));
        return (await res.json()) as { items: Track[] };
      })
      .then((page) => {
        if (!cancelled) setTracks(page.items);
      })
      .catch(() => {
        if (!cancelled) setListError('Could not reach the catalogue.');
      });
    return () => {
      cancelled = true;
    };
  }, []);

  // Whatever happens to this page, the player stops. Leaving audio running
  // after a route change is the bug every music app ships once.
  useEffect(
    () => () => {
      hls.current?.destroy();
      hls.current = null;
    },
    []
  );

  const play = useCallback(
    async (track: Track) => {
      hls.current?.destroy();
      hls.current = null;
      setPlayer({ status: 'loading', track });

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
        const message =
          err instanceof RequestFailed && err.status === 401
            ? 'Sign in to listen.'
            : 'Could not get a playback ticket.';
        setPlayer({ status: 'error', track, message });
        return;
      }

      const el = audio.current;
      if (el === null) return;

      // Safari plays HLS natively and hls.js refuses to run there, so the
      // native path is not a fallback -- it is the only path on iOS, which
      // is half the phones a music app meets.
      if (el.canPlayType('application/vnd.apple.mpegurl') !== '') {
        el.src = playlistUrl;
        await el.play().catch(() => setPlayer({ status: 'error', track, message: 'Playback failed.' }));
        return;
      }

      // Loaded on demand: hls.js is ~120 KiB (measured in spikes/hls-sync),
      // and a visitor who only browses should never pay for it.
      const { default: Hls } = await import('hls.js');
      if (!Hls.isSupported()) {
        setPlayer({ status: 'error', track, message: 'This browser cannot play HLS.' });
        return;
      }
      const instance = new Hls({ enableWorker: true });
      hls.current = instance;
      instance.on(Hls.Events.ERROR, (_event, data) => {
        if (!data.fatal) return;
        // A 403 means the six-hour signature expired (ADR-0017). The fix is
        // another ticket, not an error message -- but only once, or a dead
        // track becomes an infinite loop against our own endpoint.
        setPlayer({
          status: 'error',
          track,
          message: data.response?.code === 403 ? 'That link expired. Press play again.' : 'Playback failed.',
        });
      });
      instance.loadSource(playlistUrl);
      instance.attachMedia(el);
      await el.play().catch(() => {
        /* A browser that blocks autoplay is not an error: the controls work. */
      });
    },
    [authedFetch]
  );

  const current = 'track' in player ? player.track : null;

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Earshot</h1>
            <p className="mt-1 text-[11.5px] text-muted">Everything published, newest first.</p>
          </div>
          <div className="flex gap-2">
            <Link href="/rooms">
              <Button variant="ghost">Rooms</Button>
            </Link>
            <Link href="/">
              <Button variant="quiet">{state.status === 'signed-in' ? 'Account' : 'Sign in'}</Button>
            </Link>
          </div>
        </header>

        <Panel
          title="Catalogue"
          aside={
            tracks === null ? null : <Label>{tracks.length === 1 ? '1 track' : `${tracks.length} tracks`}</Label>
          }
        >
          {listError !== null ? (
            <p role="alert" className="p-4 text-[11.5px] text-error">
              {listError}
            </p>
          ) : tracks === null ? (
            <p className="p-4 text-[11.5px] text-muted">Reading the catalogue…</p>
          ) : tracks.length === 0 ? (
            <p className="p-4 text-[11.5px] text-muted">
              Nothing published yet. Upload a file and it appears here the moment the worker
              finishes.
            </p>
          ) : (
            <ul>
              {tracks.map((track) => {
                const isCurrent = current?.id === track.id;
                return (
                  <li
                    key={track.id}
                    className="flex items-center gap-3 border-t border-hair px-4 py-3 first:border-t-0"
                  >
                    <Button
                      variant={isCurrent && player.status === 'playing' ? 'ghost' : 'accent'}
                      size="sm"
                      aria-label={`Play ${track.title}`}
                      onClick={() => void play(track)}
                    >
                      {isCurrent && player.status === 'loading' ? '…' : 'Play'}
                    </Button>
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-[12.5px]">{track.title}</p>
                      <p className="truncate text-[11px] text-muted">
                        {track.artists.map((a) => a.name).join(', ')}
                      </p>
                    </div>
                    <span className="font-mono text-[11px] text-muted">{mmss(track.durationMs)}</span>
                  </li>
                );
              })}
            </ul>
          )}
        </Panel>

        <div className="mt-6">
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
                {current === null ? 'Nothing selected' : current.title}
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
                onPlaying={() => setPlayer((p) => ('track' in p ? { status: 'playing', track: p.track } : p))}
                onPause={() => setPlayer((p) => ('track' in p ? { status: 'paused', track: p.track } : p))}
              />
            </div>
          </Panel>
        </div>
      </div>
    </main>
  );
}
