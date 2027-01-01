'use client';

import type { ReactNode } from 'react';

import { Label, Panel } from '@earshot/ui';

import type { Track } from './library';
import { LinkRow } from './link-row';
import type { Search } from './use-search';

const count = (n: number, what: string) => (n === 1 ? `1 ${what}` : `${n} ${what}s`);

export function SearchResults({
  search,
  row,
}: {
  search: Exclude<Search, { status: 'idle' }>;
  row: (track: Track) => ReactNode;
}) {
  if (search.status !== 'found') {
    return (
      <Panel title="Search">
        {search.status === 'failed' ? (
          <p role="alert" className="p-4 text-[11.5px] text-error">
            Search is not answering. The catalogue is still here: clear the box to see it.
          </p>
        ) : (
          <p className="p-4 text-[11.5px] text-muted">Searching…</p>
        )}
      </Panel>
    );
  }

  const { tracks, artists, albums, playlists = [] } = search.found;
  const said = [
    tracks.length > 0 && count(tracks.length, 'track'),
    artists.length > 0 && count(artists.length, 'artist'),
    albums.length > 0 && count(albums.length, 'album'),
    playlists.length > 0 && count(playlists.length, 'playlist'),
  ].filter(Boolean);

  return (
    <div className="grid gap-6">
      <p role="status" className="sr-only">
        {said.length === 0 ? 'Nothing found' : `Found ${said.join(', ')}`}
      </p>
      {said.length === 0 && (
        <Panel title="Search">
          <p className="p-4 text-[11.5px] break-words text-muted">
            Nothing found for “{search.text}”.
          </p>
        </Panel>
      )}
      {artists.length > 0 && (
        <Panel title="Artists">
          <ul>
            {artists.map((a) => (
              <LinkRow key={a.id} href={`/artists/${a.id}`} title={a.name} />
            ))}
          </ul>
        </Panel>
      )}
      {tracks.length > 0 && (
        <Panel title="Tracks" aside={<Label>{count(tracks.length, 'track')}</Label>}>
          <ul>{tracks.map(row)}</ul>
        </Panel>
      )}
      {albums.length > 0 && (
        <Panel title="Albums">
          <ul>
            {albums.map((a) => (
              <LinkRow key={a.id} href={`/albums/${a.id}`} title={a.title}>
                <span className="max-w-40 truncate text-[11px] text-muted">{a.artist.name}</span>
              </LinkRow>
            ))}
          </ul>
        </Panel>
      )}
      {playlists.length > 0 && (
        <Panel title="Playlists">
          <ul>
            {playlists.map((p) => (
              <LinkRow key={p.id} href={`/playlists/${p.id}`} title={p.title}>
                <span className="font-mono text-[11px] text-muted">
                  {count(p.trackCount, 'track')}
                </span>
              </LinkRow>
            ))}
          </ul>
        </Panel>
      )}
    </div>
  );
}
