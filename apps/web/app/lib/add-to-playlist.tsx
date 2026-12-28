'use client';

import { useId, useState } from 'react';

import { Button } from '@earshot/ui';

import type { Page, Playlist, Track } from './library';
import { useSession } from './session';

/**
 * Not a select: moving through one with the arrow keys changes it at every
 * step, and here every change would be a track added somewhere.
 */
export function AddToPlaylist({ track }: { track: Track }) {
  const { authedFetch } = useSession();
  const id = useId();
  const [open, setOpen] = useState(false);
  const [playlists, setPlaylists] = useState<Playlist[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [said, setSaid] = useState('');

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
      setOpen(false);
      setSaid(`Added to ${playlist.title}.`);
    } catch (err) {
      setSaid((err instanceof Error && err.message) || 'Could not add it.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <Button
        variant="quiet"
        size="sm"
        aria-label={`Add ${track.title} to a playlist`}
        aria-expanded={open}
        aria-controls={id}
        onClick={() => void toggle()}
      >
        Add
      </Button>
      <div id={id} className="flex basis-full flex-wrap items-center gap-2 empty:hidden">
        {open && playlists !== null && (
          <>
            {playlists.map((p) => (
              <Button key={p.id} size="sm" disabled={busy} onClick={() => void add(p)}>
                <span className="max-w-48 truncate">{p.title}</span>
              </Button>
            ))}
            <Button variant="quiet" size="sm" disabled={busy} onClick={() => void add(null)}>
              New playlist
            </Button>
          </>
        )}
        {said !== '' && (
          <p role="status" className="text-[11px] text-muted">
            {said}
          </p>
        )}
      </div>
    </>
  );
}
