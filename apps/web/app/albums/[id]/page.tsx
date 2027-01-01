'use client';

import Link from 'next/link';
import { useParams } from 'next/navigation';

import { Button, Label, Panel } from '@earshot/ui';

import { AddTrack } from '../../lib/add-track';
import { ArtistLinks } from '../../lib/artist-links';
import { mmss, type Album, type Track } from '../../lib/library';
import { usePlayer } from '../../lib/player';
import { useSession } from '../../lib/session';
import { TrackRow } from '../../lib/track-row';
import { useOne } from '../../lib/use-one';

export default function AlbumPage() {
  const { id } = useParams<{ id: string }>();
  return <OneAlbum key={id} path={`/albums/${encodeURIComponent(id)}`} />;
}

function OneAlbum({ path }: { path: string }) {
  const { state } = useSession();
  const { playAll } = usePlayer();
  const { found: album, problem } = useOne<Album & { tracks: Track[] }>(path);
  const tracks = album?.tracks ?? [];

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex flex-wrap items-end justify-between gap-4">
          <div className="min-w-0">
            <h1 className="truncate text-[22px] font-semibold tracking-tight">
              {album?.title ?? 'Album'}
            </h1>
            {album !== null && (
              <p className="mt-1 text-[11.5px] text-muted">
                <ArtistLinks of={{ artists: [album.artist] }} />
              </p>
            )}
          </div>
          <Link href="/listen">
            <Button variant="quiet">Catalogue</Button>
          </Link>
        </header>
        {album === null ? (
          <Panel>
            <p className="p-4 text-[11.5px] text-muted">
              {problem === 'missing'
                ? 'There is no such album, or nothing on it can be heard any more.'
                : problem === 'unreachable'
                  ? 'Could not reach the catalogue.'
                  : 'Reading…'}
            </p>
          </Panel>
        ) : (
          <Panel
            title="Tracks"
            aside={
              <span className="flex items-center gap-3">
                <Label>{mmss(tracks.reduce((all, t) => all + t.durationMs, 0))}</Label>
                <Button variant="accent" size="sm" onClick={() => playAll(tracks, null)}>
                  Play all
                </Button>
              </span>
            }
          >
            <ol>
              {tracks.map((track, i) => (
                // From here on, and not this one alone: an album is in an order
                // for a reason.
                <TrackRow
                  key={track.id}
                  track={track}
                  number={track.position}
                  onPlay={() => playAll(tracks, i)}
                >
                  {state.status === 'signed-in' && <AddTrack track={track} />}
                </TrackRow>
              ))}
            </ol>
          </Panel>
        )}
      </div>
    </main>
  );
}
