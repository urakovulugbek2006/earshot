'use client';

import Link from 'next/link';

import { Button, Panel } from '@earshot/ui';

import { moved, neighbours } from '../lib/library';
import { OrderedTracks } from '../lib/ordered-tracks';
import { usePlayer } from '../lib/player';
import { useSession } from '../lib/session';

export default function QueuePage() {
  const { state } = useSession();
  const { player, queue, trouble, playItem, change } = usePlayer();
  const current = 'track' in player ? player.itemId : null;

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Queue</h1>
            <p className="mt-1 text-[11.5px] text-muted">The same on every device you sign in on.</p>
          </div>
          <Link href="/listen">
            <Button variant="quiet">Catalogue</Button>
          </Link>
        </header>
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
                  onClick={() => change(queue.filter((i) => i.id === current), '/queue', 'DELETE')}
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
      </div>
    </main>
  );
}
