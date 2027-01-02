'use client';

import Link from 'next/link';

import { Button, Panel } from '@earshot/ui';

import { moved, neighbours } from '../lib/library';
import { LinkButton } from '../lib/link-button';
import { OrderedTracks } from '../lib/ordered-tracks';
import { PageFrame } from '../lib/page-frame';
import { usePlayer } from '../lib/player';
import { useSession } from '../lib/session';

export default function QueuePage() {
  const { state } = useSession();
  const { player, queue, trouble, playItem, change } = usePlayer();
  const current = 'track' in player ? player.itemId : null;

  return (
    <PageFrame
      title="Queue"
      intro="The same on every device you sign in on."
      actions={<LinkButton href="/listen" variant="quiet">Catalogue</LinkButton>}
    >
      {state.status === 'anonymous' ? (
        <Panel title="Sign in first">
          <p className="p-4 text-[11.5px] text-muted">
            A queue belongs to somebody.{' '}
            <Link href="/" className="text-accent underline">
              Sign in
            </Link>
            .
          </p>
        </Panel>
      ) : (
        <Panel
          title="Tracks"
          aside={
            queue?.some((i) => i.id !== current) ? (
              <Button
                variant="quiet"
                size="sm"
                onClick={() => {
                  change(queue.filter((i) => i.id === current), '/queue', 'DELETE');
                  // There is nothing to clear any more, nor a button for it.
                  document.getElementById('main')?.focus();
                }}
              >
                Clear
              </Button>
            ) : null
          }
        >
          {queue === null ? (
            <p className="p-4 text-[11.5px] text-muted">{trouble ?? 'Reading…'}</p>
          ) : queue.length === 0 ? (
            <p className="p-4 text-[11.5px] text-muted">
              Nothing lined up. Play a playlist, or add tracks from the{' '}
              <Link href="/listen" className="text-accent underline">
                catalogue
              </Link>
              .
            </p>
          ) : (
            <>
              {trouble !== null && (
                <p role="alert" className="px-4 pt-3 text-[11.5px] text-error">
                  {trouble}
                </p>
              )}
              <OrderedTracks
                items={queue}
                current={current}
                onPlay={playItem}
                edit={{
                  move: (from, to) => {
                    const next = moved(queue, from, to);
                    const { id } = next[to]!;
                    change(next, `/queue/items/${id}`, 'PATCH', neighbours(next, id));
                  },
                  remove: ({ id }) =>
                    change(queue.filter((i) => i.id !== id), `/queue/items/${id}`, 'DELETE'),
                }}
              />
            </>
          )}
        </Panel>
      )}
    </PageFrame>
  );
}
