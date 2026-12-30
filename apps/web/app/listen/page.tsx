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
import { useEffect, useState } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import { AddToPlaylist } from '../lib/add-to-playlist';
import type { Page, Track } from '../lib/library';
import { usePlayer } from '../lib/player';
import { SearchResults } from '../lib/search-results';
import { useSession } from '../lib/session';
import { TrackRow } from '../lib/track-row';
import { useSearch } from '../lib/use-search';

export default function Listen() {
  const { state, authedFetch } = useSession();
  const [tracks, setTracks] = useState<Track[] | null>(null);
  const [listError, setListError] = useState<string | null>(null);
  const { player, play, panel } = usePlayer();
  const [typed, setTyped] = useState('');
  const search = useSearch(typed);
  // A track can be in the catalogue and among what was found, fetched at
  // different times. This is what has been pressed since.
  const [likes, setLikes] = useState<ReadonlyMap<string, boolean>>(new Map());

  // In the address, so that coming back from a playlist comes back to what was
  // found. Replaced and not pushed: nobody wants to go back letter by letter.
  useEffect(() => {
    setTyped(new URLSearchParams(window.location.search).get('q') ?? '');
  }, []);
  function lookFor(text: string) {
    setTyped(text);
    const q = text.trim() === '' ? '' : `?q=${encodeURIComponent(text)}`;
    window.history.replaceState(null, '', `${window.location.pathname}${q}`);
  }

  useEffect(() => {
    if (state.status === 'restoring') return;
    let cancelled = false;
    // Browsing needs no account -- see the note on the BFF route: a shop
    // window does not ask for a password. With one, the tracks come back
    // saying which of them are liked.
    const get = state.status === 'signed-in' ? authedFetch : (path: string) => fetch(`/api/v1${path}`);
    void get('/tracks?limit=50')
      .then(async (res) => {
        if (!res.ok) throw new Error(String(res.status));
        return (await res.json()) as Page<Track>;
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
  }, [state.status, authedFetch]);

  const row = (track: Track) => {
    const liked = likes.get(track.id) ?? track.liked;
    return (
      <TrackRow
        key={track.id}
        track={liked === undefined ? track : { ...track, liked }}
        player={player}
        onPlay={() => void play(track)}
        onLiked={(now) => setLikes((had) => new Map(had).set(track.id, now))}
      >
        {state.status === 'signed-in' && <AddToPlaylist track={track} />}
      </TrackRow>
    );
  };

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Earshot</h1>
            <p className="mt-1 text-[11.5px] text-muted">Everything published, newest first.</p>
          </div>
          <div className="flex gap-2">
            <Link href="/library">
              <Button variant="ghost">Library</Button>
            </Link>
            <Link href="/rooms">
              <Button variant="ghost">Rooms</Button>
            </Link>
            <Link href="/">
              <Button variant="quiet">{state.status === 'signed-in' ? 'Account' : 'Sign in'}</Button>
            </Link>
          </div>
        </header>

        <form role="search" className="mb-6" onSubmit={(e) => e.preventDefault()}>
          <Field
            id="search"
            label="Search"
            type="search"
            autoComplete="off"
            maxLength={200}
            placeholder={state.status === 'signed-in' ? 'Tracks, artists, playlists' : 'Tracks and artists'}
            value={typed}
            onChange={(e) => lookFor(e.target.value)}
          />
        </form>

        {search.status === 'idle' ? (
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
              <ul>{tracks.map(row)}</ul>
            )}
          </Panel>
        ) : (
          <SearchResults search={search} onLookFor={lookFor} row={row} />
        )}

        <div className="mt-6">{panel}</div>
      </div>
    </main>
  );
}
