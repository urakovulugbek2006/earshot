'use client';

/**
 * The catalogue, and a player that actually plays it.
 *
 * Browser -> Next (rewrite) -> BFF -> catalog-svc -> Postgres for the list,
 * then a signed playlist URL and HLS segments straight from the media origin.
 * This is the first page where the whole system is doing something a person
 * would recognise as the product.
 */
import { useEffect, useState, type ReactNode } from 'react';

import { Field, Label, Panel, Select } from '@earshot/ui';

import { AddTrack } from '../lib/add-track';
import type { Genre, Track } from '../lib/library';
import { LinkButton } from '../lib/link-button';
import { PageFrame } from '../lib/page-frame';
import { PagedList } from '../lib/paged-list';
import { usePlayer } from '../lib/player';
import { SearchResults } from '../lib/search-results';
import { useSession } from '../lib/session';
import { TrackRow } from '../lib/track-row';
import { usePages } from '../lib/use-pages';
import { useSearch } from '../lib/use-search';

export default function Listen() {
  const { state } = useSession();
  const [genres, setGenres] = useState<Genre[] | null>(null);
  const [asked, setAsked] = useState('');
  const { playNow } = usePlayer();
  const [typed, setTyped] = useState('');
  // One that is not among those to choose from is no genre at all, or the page
  // would keep to something it does not say it is keeping to.
  const genre = genres?.find((g) => g.id === asked)?.id ?? null;
  const ready = asked === '' || genres !== null;
  const search = useSearch(ready ? typed : '', genre);
  // A track can be in the catalogue and among what was found, fetched at
  // different times. This is what has been pressed since.
  const [likes, setLikes] = useState<ReadonlyMap<string, boolean>>(new Map());

  // In the address, so that coming back from a playlist comes back to what was
  // found. Replaced and not pushed: nobody wants to go back letter by letter.
  useEffect(() => {
    const at = new URLSearchParams(window.location.search);
    setTyped(at.get('q') ?? '');
    setAsked(at.get('genre') ?? '');
  }, []);
  function lookFor(text: string, of: string) {
    setTyped(text);
    setAsked(of);
    const at = new URLSearchParams();
    if (text.trim() !== '') at.set('q', text);
    if (of !== '') at.set('genre', of);
    window.history.replaceState(null, '', `${window.location.pathname}${at.size > 0 ? `?${at}` : ''}`);
  }

  useEffect(() => {
    let cancelled = false;
    void fetch('/api/v1/genres')
      .then(async (res) => (res.ok ? ((await res.json()) as { items: Genre[] }).items : []))
      // Without them there is nothing to choose, and everything else is there.
      .catch(() => [])
      .then((all) => {
        if (!cancelled) setGenres(all);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const row = (track: Track) => {
    const liked = likes.get(track.id) ?? track.liked;
    return (
      <TrackRow
        key={track.id}
        track={liked === undefined ? track : { ...track, liked }}
        onPlay={() => playNow(track)}
        onLiked={(now) => setLikes((had) => new Map(had).set(track.id, now))}
      >
        {state.status === 'signed-in' && <AddTrack track={track} />}
      </TrackRow>
    );
  };

  return (
    <PageFrame
      title="Listen"
      heading="Earshot"
      intro="Everything published, newest first."
      actions={
        <>
          <LinkButton href="/library" variant="ghost">Library</LinkButton>
          <LinkButton href="/rooms" variant="ghost">Rooms</LinkButton>
          <LinkButton href="/" variant="quiet">
            {state.status === 'signed-in' ? 'Account' : 'Sign in'}
          </LinkButton>
        </>
      }
    >

      <form role="search" className="mb-6 flex gap-3" onSubmit={(e) => e.preventDefault()}>
        <Field
          id="search"
          label="Search"
          type="search"
          autoComplete="off"
          maxLength={200}
          className="min-w-0 flex-1"
          placeholder={state.status === 'signed-in' ? 'Tracks, artists, playlists' : 'Tracks and artists'}
          value={typed}
          onChange={(e) => lookFor(e.target.value, asked)}
        />
        {genres !== null && genres.length > 0 && (
          <Select
            id="genre"
            label="Genre"
            className="w-28 sm:w-44"
            value={genre ?? ''}
            onChange={(e) => lookFor(typed, e.target.value)}
          >
            <option value="">Any</option>
            {genres.map((g) => (
              <option key={g.id} value={g.id}>
                {g.name}
              </option>
            ))}
          </Select>
        )}
      </form>

      {!ready ? (
        <Panel title="Catalogue">
          <p className="p-4 text-[11.5px] text-muted">Reading…</p>
        </Panel>
      ) : search.status === 'idle' ? (
        // Made afresh for another genre, so that what is shown is never the
        // last one's.
        <Catalogue key={genre} genre={genre} row={row} />
      ) : (
        <SearchResults search={search} row={row} />
      )}
    </PageFrame>
  );
}

function Catalogue({ genre, row }: { genre: string | null; row: (track: Track) => ReactNode }) {
  // Browsing needs no account -- see the note on the BFF route: a shop window
  // does not ask for a password.
  const tracks = usePages<Track>(genre === null ? '/tracks' : `/tracks?genre=${genre}`, { open: true });
  const count = tracks.items?.length ?? 0;
  return (
    <Panel
      title="Catalogue"
      aside={
        // Not of a list that goes on: it would be how many are on the page.
        tracks.items !== null &&
        tracks.more === null && <Label>{count === 1 ? '1 track' : `${count} tracks`}</Label>
      }
    >
      <PagedList
        of={tracks}
        empty={
          genre === null
            ? 'Nothing published yet. What is uploaded appears here as soon as it is ready.'
            : 'Nothing of this genre any more.'
        }
        unreachable="Could not reach the catalogue."
      >
        {tracks.items?.map(row)}
      </PagedList>
    </Panel>
  );
}
