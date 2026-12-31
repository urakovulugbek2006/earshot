'use client';

import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useEffect, useState, type FormEvent, type ReactNode } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import type { Page, Playlist, Track } from '../lib/library';
import { usePlayer } from '../lib/player';
import { useSession } from '../lib/session';
import { TrackRow } from '../lib/track-row';
import { usePages } from '../lib/use-pages';

export default function Library() {
  const { state } = useSession();
  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Library</h1>
            <p className="mt-1 text-[11.5px] text-muted">What you kept.</p>
          </div>
          <div className="flex gap-2">
            <Link href="/queue">
              <Button variant="ghost">Queue</Button>
            </Link>
            <Link href="/listen">
              <Button variant="quiet">Catalogue</Button>
            </Link>
          </div>
        </header>
        {state.status === 'signed-in' ? (
          <div className="grid gap-6">
            <Playlists />
            <Recent />
            <Likes />
          </div>
        ) : state.status === 'anonymous' ? (
          <Panel title="Sign in first">
            <p className="p-4 text-[11.5px] text-muted">
              A library belongs to somebody.{' '}
              <Link href="/" className="text-accent underline">
                Sign in
              </Link>
              .
            </p>
          </Panel>
        ) : null}
      </div>
    </main>
  );
}

function List({
  of: { items, failed, more },
  empty,
  children,
}: {
  of: { items: unknown[] | null; failed: boolean; more: (() => void) | null };
  empty: string;
  children: ReactNode;
}) {
  return (
    <>
      {items === null && !failed && <p className="p-4 text-[11.5px] text-muted">Reading…</p>}
      {items?.length === 0 && <p className="p-4 text-[11.5px] text-muted">{empty}</p>}
      <ul>{children}</ul>
      {failed && (
        <p role="alert" className="p-4 text-[11.5px] text-error">
          Could not reach your library.
        </p>
      )}
      {more !== null && (
        <div className="border-t border-hair p-3">
          <Button variant="quiet" size="sm" onClick={more}>
            Show more
          </Button>
        </div>
      )}
    </>
  );
}

function Playlists() {
  const { authedFetch } = useSession();
  const router = useRouter();
  const mine = usePages<Playlist>('/me/playlists');
  const [title, setTitle] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(false);

  async function create(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(false);
    try {
      const res = await authedFetch('/playlists', {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ title }),
      });
      if (!res.ok) throw new Error(String(res.status));
      router.push(`/playlists/${((await res.json()) as Playlist).id}`);
    } catch {
      setError(true);
      setBusy(false);
    }
  }

  return (
    <Panel title="Playlists">
      <form onSubmit={create} className="flex items-end gap-2 border-b border-hair p-4">
        <Field
          id="playlist-title"
          label="New playlist"
          className="min-w-0 flex-1"
          maxLength={200}
          value={title}
          onChange={(e) => setTitle(e.target.value)}
        />
        <Button type="submit" variant="accent" disabled={busy || title.trim() === ''}>
          Create
        </Button>
      </form>
      {error && (
        <p role="alert" className="px-4 pt-3 text-[11.5px] text-error">
          Could not create it.
        </p>
      )}
      <List of={mine} empty="No playlists yet.">
        {mine.items?.map((p) => (
          <li key={p.id} className="border-t border-hair first:border-t-0">
            <Link href={`/playlists/${p.id}`} className="flex items-center gap-3 px-4 py-3">
              <span className="min-w-0 flex-1 truncate text-[12.5px]">{p.title}</span>
              {p.visibility !== 'private' && <Label>{p.visibility}</Label>}
              <span className="font-mono text-[11px] text-muted">
                {p.trackCount === 1 ? '1 track' : `${p.trackCount} tracks`}
              </span>
            </Link>
          </li>
        ))}
      </List>
    </Panel>
  );
}

function Recent() {
  const { authedFetch } = useSession();
  const { playNow, finished } = usePlayer();
  const [items, setItems] = useState<Track[] | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    void authedFetch('/me/recently-played?limit=10')
      .then(async (res) => {
        if (!res.ok) throw new Error(String(res.status));
        const page = (await res.json()) as Page<Track>;
        if (cancelled) return;
        setItems(page.items);
        setFailed(false);
      })
      .catch(() => {
        if (!cancelled) setFailed(true);
      });
    return () => {
      cancelled = true;
    };
  }, [authedFetch, finished]);

  return (
    <Panel title="Recently played">
      <List of={{ items, failed, more: null }} empty="Nothing yet.">
        {items?.map((track) => (
          <TrackRow key={track.id} track={track} onPlay={() => playNow(track)} />
        ))}
      </List>
    </Panel>
  );
}

function Likes() {
  const likes = usePages<{ trackId: string; track: Track | null }>('/me/likes');
  const { playAll } = usePlayer();
  const tracks = (likes.items ?? []).flatMap(({ track }) => (track === null ? [] : [track]));

  return (
    <Panel title="Liked">
      <List of={likes} empty="Nothing yet. Like a track in the catalogue and it is kept here.">
        {likes.items?.map(({ trackId, track }) =>
          track === null ? (
            <li key={trackId} className="border-t border-hair px-4 py-3 text-[11.5px] text-muted first:border-t-0">
              No longer available
            </li>
          ) : (
            <TrackRow
              key={trackId}
              track={track}
              onPlay={() => playAll(tracks, tracks.indexOf(track))}
            />
          )
        )}
      </List>
    </Panel>
  );
}
