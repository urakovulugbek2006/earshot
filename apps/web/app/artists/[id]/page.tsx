'use client';

import Link from 'next/link';
import { useParams } from 'next/navigation';
import { useState } from 'react';

import { Button, Panel } from '@earshot/ui';

import { AddTrack } from '../../lib/add-track';
import { KeepButton } from '../../lib/keep-button';
import { MOST_IN_QUEUE, type Album, type Artist, type Page, type Track } from '../../lib/library';
import { LinkRow } from '../../lib/link-row';
import { PagedList } from '../../lib/paged-list';
import { usePlayer } from '../../lib/player';
import { useSession } from '../../lib/session';
import { TrackRow } from '../../lib/track-row';
import { useOne } from '../../lib/use-one';
import { usePages } from '../../lib/use-pages';

export default function ArtistPage() {
  const { id } = useParams<{ id: string }>();
  // Made afresh for another artist. Otherwise one would be shown over the
  // other's tracks until both answers were in.
  return <OneArtist key={id} path={`/artists/${encodeURIComponent(id)}`} />;
}

function OneArtist({ path }: { path: string }) {
  const { found: artist, problem } = useOne<Artist>(path);

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex flex-wrap items-end justify-between gap-4">
          <div className="flex min-w-0 items-center gap-3">
            <h1 className="truncate text-[22px] font-semibold tracking-tight">
              {artist?.name ?? 'Artist'}
            </h1>
            {artist?.followed !== undefined && (
              <KeepButton
                path={`${path}/follow`}
                name={artist.name}
                words={['Follow', 'Following']}
                kept={artist.followed}
              />
            )}
          </div>
          <div className="flex gap-2">
            <Link href="/library">
              <Button variant="ghost">Library</Button>
            </Link>
            <Link href="/listen">
              <Button variant="quiet">Catalogue</Button>
            </Link>
          </div>
        </header>
        {artist !== null ? (
          <div className="grid gap-6">
            <Albums path={`${path}/albums`} />
            <Tracks path={`${path}/tracks`} />
          </div>
        ) : (
          <Panel>
            <p className="p-4 text-[11.5px] text-muted">
              {problem === 'missing'
                ? 'There is no such artist, or nothing of theirs can be heard any more.'
                : problem === 'unreachable'
                  ? 'Could not reach the catalogue.'
                  : 'Reading…'}
            </p>
          </Panel>
        )}
      </div>
    </main>
  );
}

/** Nothing at all for somebody who only makes singles, rather than a panel saying so. */
function Albums({ path }: { path: string }) {
  const albums = usePages<Album>(path, { open: true });
  if (!albums.failed && (albums.items ?? []).length === 0) return null;
  return (
    <Panel title="Albums">
      <PagedList of={albums} empty="" unreachable="Could not reach the catalogue.">
        {albums.items?.map((a) => (
          <LinkRow key={a.id} href={`/albums/${a.id}`} title={a.title} />
        ))}
      </PagedList>
    </Panel>
  );
}

function Tracks({ path }: { path: string }) {
  const { state, authedFetch } = useSession();
  const { playNow, playAll } = usePlayer();
  const tracks = usePages<Track>(path, { open: true });
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);

  /** All of them, and not as many as happen to be on the page. */
  async function playThemAll() {
    setFailed(false);
    if (tracks.more === null) return playAll(tracks.items ?? [], null);
    setBusy(true);
    try {
      const all: Track[] = [];
      let cursor: string | null = null;
      do {
        const after: string = cursor === null ? '' : `&cursor=${encodeURIComponent(cursor)}`;
        const res = await authedFetch(`${path}?limit=100${after}`);
        if (!res.ok) throw new Error(String(res.status));
        const page = (await res.json()) as Page<Track>;
        all.push(...page.items);
        cursor = page.nextCursor;
      } while (cursor !== null && all.length < MOST_IN_QUEUE);
      playAll(all, null);
    } catch {
      setFailed(true);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Panel
      title="Tracks"
      aside={
        (tracks.items ?? []).length > 0 && (
          <Button variant="accent" size="sm" disabled={busy} onClick={() => void playThemAll()}>
            Play all
          </Button>
        )
      }
    >
      {failed && (
        <p role="alert" className="px-4 pt-3 text-[11.5px] text-error">
          Could not read all of them.
        </p>
      )}
      <PagedList of={tracks} empty="Nothing here." unreachable="Could not reach the catalogue.">
        {tracks.items?.map((track) => (
          <TrackRow key={track.id} track={track} onPlay={() => playNow(track)}>
            {state.status === 'signed-in' && <AddTrack track={track} />}
          </TrackRow>
        ))}
      </PagedList>
    </Panel>
  );
}
