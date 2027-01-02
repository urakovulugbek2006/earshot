'use client';

import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useEffect, useState, type FormEvent } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import type { Artist, Page, Playlist, Track } from '../lib/library';
import { LinkButton } from '../lib/link-button';
import { LinkRow } from '../lib/link-row';
import { PageFrame } from '../lib/page-frame';
import { PagedList } from '../lib/paged-list';
import { usePlayer } from '../lib/player';
import { useSession } from '../lib/session';
import { TrackRow } from '../lib/track-row';
import { usePages } from '../lib/use-pages';

export default function Library() {
  const { state } = useSession();
  return (
    <PageFrame
      title="Library"
      intro="What you kept."
      actions={
        <>
          <LinkButton href="/upload" variant="ghost">Upload</LinkButton>
          <LinkButton href="/queue" variant="ghost">Queue</LinkButton>
          <LinkButton href="/listen" variant="quiet">Catalogue</LinkButton>
        </>
      }
    >
      {state.status === 'signed-in' ? (
        <div className="grid gap-6">
          <Playlists />
          <Recent />
          <Likes />
          <Following />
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
    </PageFrame>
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
        <Button type="submit" variant="accent" busy={busy} disabled={title.trim() === ''}>
          Create
        </Button>
      </form>
      {error && (
        <p role="alert" className="px-4 pt-3 text-[11.5px] text-error">
          Could not create it.
        </p>
      )}
      <PagedList of={mine} empty="No playlists yet.">
        {mine.items?.map((p) => (
          <LinkRow key={p.id} href={`/playlists/${p.id}`} title={p.title}>
            {p.visibility !== 'private' && <Label>{p.visibility}</Label>}
            <span className="font-mono text-[11px] text-muted">
              {p.trackCount === 1 ? '1 track' : `${p.trackCount} tracks`}
            </span>
          </LinkRow>
        ))}
      </PagedList>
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
      <PagedList of={{ items, failed, more: null }} empty="Nothing yet.">
        {items?.map((track) => (
          <TrackRow key={track.id} track={track} onPlay={() => playNow(track)} />
        ))}
      </PagedList>
    </Panel>
  );
}

function Likes() {
  const likes = usePages<{ trackId: string; track: Track | null }>('/me/likes');
  const { playAll } = usePlayer();
  const tracks = (likes.items ?? []).flatMap(({ track }) => (track === null ? [] : [track]));

  return (
    <Panel title="Liked">
      <PagedList of={likes} empty="Nothing yet. Like a track in the catalogue and it is kept here.">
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
      </PagedList>
    </Panel>
  );
}

function Following() {
  const following = usePages<{ artistId: string; artist: Artist | null }>('/me/following');

  return (
    <Panel title="Following">
      <PagedList of={following} empty="Nobody yet. Follow an artist on their page and they are kept here.">
        {following.items?.map(({ artistId, artist }) =>
          artist === null ? (
            <li key={artistId} className="border-t border-hair px-4 py-3 text-[11.5px] text-muted first:border-t-0">
              No longer available
            </li>
          ) : (
            <LinkRow key={artistId} href={`/artists/${artistId}`} title={artist.name} />
          )
        )}
      </PagedList>
    </Panel>
  );
}
