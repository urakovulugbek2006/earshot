'use client';

import { useId, useRef, useState } from 'react';

import { Button } from '@earshot/ui';

import type { Page, Playlist, Track } from './library';
import { usePlayer } from './player';
import { RequestFailed, useSession } from './session';

/**
 * To the queue or to a playlist.
 *
 * Not a select: moving through one with the arrow keys changes it at every
 * step, and here every change would be a track added somewhere.
 */
export function AddTrack({ track }: { track: Track }) {
  const { authedFetch } = useSession();
  const { add: addToQueue } = usePlayer();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [playlists, setPlaylists] = useState<Playlist[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState('');
  const opener = useRef<HTMLButtonElement>(null);

  // What was pressed goes away with the rest of what was opened, and the focus
  // would go with it.
  function close() {
    opener.current?.focus();
    setOpen(false);
  }

  const ask = async <T,>(path: string, body?: object): Promise<T> => {
    const res = await authedFetch(
      path,
      body === undefined
        ? undefined
        : {
            method: 'POST',
            headers: { 'content-type': 'application/json' },
            body: JSON.stringify(body),
          }
    );
    const answer = await res.json();
    if (!res.ok) throw new Error((answer as { title?: string }).title);
    return answer as T;
  };

  async function toggle() {
    setOpen(!open);
    setSaid('');
    if (open) return;
    try {
      // Asked every time it opens: the last one added to comes first.
      setPlaylists((await ask<Page<Playlist>>('/me/playlists?limit=100')).items);
    } catch {
      setSaid('Could not read your playlists.');
    }
  }

  async function add(to: Playlist | null) {
    setBusy(true);
    try {
      const playlist = to ?? (await ask<Playlist>('/playlists', { title: track.title }));
      await ask(`/playlists/${playlist.id}/items`, { trackId: track.id });
      close();
      setSaid(`Added to ${playlist.title}.`);
    } catch (err) {
      setSaid((err instanceof Error && err.message) || 'Could not add it.');
    } finally {
      setBusy(false);
    }
  }

  async function line(where: 'next' | 'last') {
    setBusy(true);
    try {
      await addToQueue(track, where);
      close();
      setSaid(where === 'next' ? 'Plays next.' : 'Added to the queue.');
    } catch (err) {
      setSaid((err instanceof RequestFailed && err.problem.title) || 'Could not add it.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Button
        ref={opener}
        variant="quiet"
        size="sm"
        aria-label={`Add ${track.title}`}
        aria-expanded={open}
        aria-controls={id}
        onClick={() => void toggle()}
      >
        Add
      </Button>
      <div id={id} className="flex basis-full flex-wrap items-center gap-2 empty:hidden">
        {open && (
          <>
            <Button variant="quiet" size="sm" busy={busy} onClick={() => void line('next')}>
              Play next
            </Button>
            <Button variant="quiet" size="sm" busy={busy} onClick={() => void line('last')}>
              To the queue
            </Button>
          </>
        )}
        {open && playlists !== null && (
          <>
            {playlists.map((p) => (
              <Button key={p.id} size="sm" busy={busy} onClick={() => void add(p)}>
                <span className="max-w-48 truncate">{p.title}</span>
              </Button>
            ))}
            <Button variant="quiet" size="sm" busy={busy} onClick={() => void add(null)}>
              New playlist
            </Button>
          </>
        )}
      </div>
      {/* Always there: what comes together with its words is often not read out. */}
      <p role="status" className={said === '' ? 'sr-only' : 'basis-full text-[11px] text-muted'}>
        {said}
      </p>
    </>
  );
}
