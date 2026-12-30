'use client';

import { useRef, useState, type LiHTMLAttributes, type ReactNode } from 'react';

import { Button } from '@earshot/ui';

import { mmss, type Track } from './library';
import type { PlayerState } from './player';
import { useSession } from './session';

/** What a list of tracks shows for each, wherever the list is. */
export function TrackRow({
  track,
  as = track.id,
  player,
  onPlay,
  onLiked,
  row,
  children,
}: {
  track: Track;
  as?: string;
  player: PlayerState;
  onPlay: () => void;
  /** For a page that shows the same track in more than one list. */
  onLiked?: ((liked: boolean) => void) | undefined;
  /** For a list whose rows can be dragged. */
  row?: LiHTMLAttributes<HTMLLIElement>;
  children?: ReactNode;
}) {
  const status = 'track' in player && player.as === as ? player.status : null;
  return (
    <li
      {...row}
      className={`flex flex-wrap items-center gap-x-3 gap-y-2 border-t border-hair px-4 py-3 first:border-t-0 ${row?.className ?? ''}`}
      aria-current={status === null ? undefined : 'true'}
    >
      <Button
        variant={status === 'playing' ? 'ghost' : 'accent'}
        size="sm"
        aria-label={`Play ${track.title}`}
        onClick={onPlay}
      >
        {status === 'loading' ? '…' : 'Play'}
      </Button>
      <TrackTitle track={track} />
      {track.liked !== undefined && (
        <LikeButton track={track} liked={track.liked} onLiked={onLiked} />
      )}
      {children}
    </li>
  );
}

export function TrackTitle({ track }: { track: Track }) {
  return (
    <>
      {/* Not less than this: on a phone the buttons go under the title instead
          of leaving one letter of it. */}
      <div className="min-w-32 flex-1">
        <p className="truncate text-[12.5px]">{track.title}</p>
        <p className="truncate text-[11px] text-muted">
          {track.artists.map((a) => a.name).join(', ')}
        </p>
      </div>
      <span className="font-mono text-[11px] text-muted">{mmss(track.durationMs)}</span>
    </>
  );
}

function LikeButton({
  track,
  liked: initially,
  onLiked,
}: {
  track: Track;
  liked: boolean;
  onLiked: ((liked: boolean) => void) | undefined;
}) {
  const { authedFetch } = useSession();
  const [liked, setLiked] = useState(initially);
  // A second press waits its turn by being ignored. Sent at once, the two could
  // arrive in either order and leave the opposite of what is on the screen.
  const busy = useRef(false);

  async function toggle() {
    if (busy.current) return;
    busy.current = true;
    setLiked(!liked);
    const res = await authedFetch(`/tracks/${track.id}/like`, {
      method: liked ? 'DELETE' : 'PUT',
    }).catch(() => null);
    if (res?.ok) onLiked?.(!liked);
    else setLiked(liked);
    busy.current = false;
  }

  return (
    <Button
      variant={liked ? 'ghost' : 'quiet'}
      size="sm"
      // The name stays and the state is said by aria-pressed. Changing both
      // reads as "Unlike, pressed", which is neither.
      aria-label={`Like ${track.title}`}
      aria-pressed={liked}
      onClick={() => void toggle()}
    >
      {liked ? 'Liked' : 'Like'}
    </Button>
  );
}
