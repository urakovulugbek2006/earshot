'use client';

import type { LiHTMLAttributes, ReactNode } from 'react';

import { Button } from '@earshot/ui';

import { ArtistLinks, QuietLink } from './artist-links';
import { KeepButton } from './keep-button';
import { mmss, type Track } from './library';
import { usePlayer } from './player';
import { RightsMark } from './rights';

/** What a list of tracks shows for each, wherever the list is. */
export function TrackRow({
  track,
  isCurrent,
  number,
  onPlay,
  onLiked,
  row,
  children,
}: {
  track: Track;
  /** For a list that knows better than by the track, which may be there twice. */
  isCurrent?: boolean | undefined;
  /** On its album's own page: where on it this is. */
  number?: number | undefined;
  onPlay: () => void;
  /** For a page that shows the same track in more than one list. */
  onLiked?: ((liked: boolean) => void) | undefined;
  /** For a list whose rows can be dragged. */
  row?: LiHTMLAttributes<HTMLLIElement>;
  children?: ReactNode;
}) {
  const { player, toggle } = usePlayer();
  const status =
    'track' in player && (isCurrent ?? player.track.id === track.id) ? player.status : null;
  const isPlaying = status === 'playing';
  return (
    <li
      {...row}
      className={`flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-hair px-4 py-3 first:border-t-0 ${status === null ? '' : 'bg-raised'} ${row?.className ?? ''}`}
      aria-current={status === null ? undefined : 'true'}
    >
      <Button
        variant={isPlaying ? 'ghost' : 'accent'}
        size="sm"
        aria-label={`${isPlaying ? 'Pause' : 'Play'} ${track.title}`}
        onClick={status === null || status === 'loading' ? onPlay : toggle}
      >
        {status === 'loading' ? '…' : isPlaying ? 'Pause' : 'Play'}
      </Button>
      {number !== undefined && (
        <span className="w-5 text-right font-mono text-[11px] text-muted">{number}</span>
      )}
      <TrackTitle track={track} onItsAlbum={number !== undefined} />
      {track.liked !== undefined && (
        <KeepButton
          path={`/tracks/${track.id}/like`}
          name={track.title}
          words={['Like', 'Liked']}
          kept={track.liked}
          onKept={onLiked}
        />
      )}
      {children}
    </li>
  );
}

function TrackTitle({ track, onItsAlbum }: { track: Track; onItsAlbum: boolean }) {
  return (
    <>
      {/* Not less than this: on a phone the buttons go under the title instead
          of leaving one letter of it. */}
      <div className="min-w-32 flex-1">
        <p className="truncate text-[12.5px]">{track.title}</p>
        {/* With an edge, or the ring round a link in it is cut off as well. */}
        <p className="-m-1 truncate p-1 text-[11px] text-muted">
          <ArtistLinks of={track} />
          {/* A single would only say its own title again. */}
          {!onItsAlbum && track.album.kind !== 'single' && (
            <>
              {' · '}
              <QuietLink href={`/albums/${track.album.id}`}>{track.album.title}</QuietLink>
            </>
          )}
          {/* None is not worth saying, and of a short track it says nothing. */}
          {!!track.plays &&
            ` · ${track.plays.toLocaleString('en')} ${track.plays === 1 ? 'play' : 'plays'}`}
        </p>
      </div>
      <span className="flex items-center gap-3 font-mono text-[11px] text-muted">
        <RightsMark of={track.rights} />
        {mmss(track.durationMs)}
      </span>
    </>
  );
}
