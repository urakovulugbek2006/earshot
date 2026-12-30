'use client';

import Link from 'next/link';
import type { ReactNode } from 'react';

import { Button, Label, Panel } from '@earshot/ui';

import type { Track } from './library';
import type { Search } from './use-search';

const count = (n: number, what: string) => (n === 1 ? `1 ${what}` : `${n} ${what}s`);

export function SearchResults({
  search,
  onLookFor,
  row,
}: {
  search: Exclude<Search, { status: 'idle' }>;
  /** An artist and an album have no page yet, so theirs is what they made. */
  onLookFor: (text: string) => void;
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
          <div className="flex flex-wrap gap-2 p-4">
            {artists.map((a) => (
              <Button key={a.id} size="sm" onClick={() => onLookFor(a.name)}>
                <span className="max-w-60 truncate">{a.name}</span>
              </Button>
            ))}
          </div>
        </Panel>
      )}
      {tracks.length > 0 && (
        <Panel title="Tracks" aside={<Label>{count(tracks.length, 'track')}</Label>}>
          <ul>{tracks.map(row)}</ul>
        </Panel>
      )}
      {albums.length > 0 && (
        <Panel title="Albums">
          <div className="flex flex-wrap gap-2 p-4">
            {albums.map((a) => (
              <Button key={a.id} size="sm" onClick={() => onLookFor(a.title)}>
                <span className="max-w-60 truncate">
                  {a.title} · {a.artist.name}
                </span>
              </Button>
            ))}
          </div>
        </Panel>
      )}
      {playlists.length > 0 && (
        <Panel title="Playlists">
          <ul>
            {playlists.map((p) => (
              <li key={p.id} className="border-t border-hair first:border-t-0">
                <Link href={`/playlists/${p.id}`} className="flex items-center gap-3 px-4 py-3">
                  <span className="min-w-0 flex-1 truncate text-[12.5px]">{p.title}</span>
                  <span className="font-mono text-[11px] text-muted">
                    {count(p.trackCount, 'track')}
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        </Panel>
      )}
    </div>
  );
}
