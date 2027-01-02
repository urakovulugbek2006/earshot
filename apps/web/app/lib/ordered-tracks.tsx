'use client';

import { useLayoutEffect, useRef, useState } from 'react';

import { Button } from '@earshot/ui';

import type { Item, Track } from './library';
import { TrackRow } from './track-row';

const nameOf = (item: Item) => item.track?.title ?? 'Unavailable track';

/** Tracks in an order somebody chose, and can change by dragging or by keyboard. */
export function OrderedTracks({
  items,
  current,
  onPlay,
  edit,
}: {
  items: Item[];
  /** Which one is playing, where that is known by item and not by track. */
  current?: string | null;
  onPlay: (item: Item & { track: Track }, at: number) => void;
  /** Absent for somebody who may only look. */
  edit?: { move: (from: number, to: number) => void; remove: (item: Item) => void } | undefined;
}) {
  const [dragging, setDragging] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const [said, setSaid] = useState('');
  const list = useRef<HTMLUListElement | null>(null);
  const pressed = useRef<{ id: string; way: 'up' | 'down' | 'remove' } | null>(null);

  function put(itemId: string, to: number) {
    const from = items.findIndex((i) => i.id === itemId);
    if (edit === undefined || from === -1 || from === to) return;
    setSaid(`${nameOf(items[from] as Item)} is now ${to + 1} of ${items.length}.`);
    edit.move(from, to);
  }

  // Moving a row takes the focus off the button inside it, and a button that
  // reaches the end of the list is disabled, which takes it too. Without this
  // moving something five places by keyboard means finding it again five times.
  useLayoutEffect(() => {
    if (pressed.current === null) return;
    const { id: itemId, way } = pressed.current;
    pressed.current = null;
    const find = (w: string) =>
      list.current?.querySelector<HTMLButtonElement>(`[data-move="${w} ${itemId}"]:enabled`);
    if (way === 'remove') {
      const its = list.current?.querySelector<HTMLButtonElement>(`[data-move="remove ${itemId}"]`);
      // What is playing cannot be taken out, and after the last one there is no next.
      const near = its?.disabled ? its.closest('li')?.querySelector('button') : its;
      (near ?? document.getElementById('main'))?.focus();
    } else (find(way) ?? find(way === 'up' ? 'down' : 'up'))?.focus();
  }, [items]);

  return (
    <>
      <ul ref={list}>
        {items.map((item, at) => {
          const isCurrent = current === undefined ? undefined : current === item.id;
          const controls = edit !== undefined && (
            <span className="ml-auto flex gap-1">
              {(['up', 'down'] as const).map((way) => (
                <Button
                  key={way}
                  variant="quiet"
                  size="sm"
                  data-move={`${way} ${item.id}`}
                  aria-label={`Move ${nameOf(item)} ${way}`}
                  disabled={way === 'up' ? at === 0 : at === items.length - 1}
                  onClick={() => {
                    pressed.current = { id: item.id, way };
                    put(item.id, way === 'up' ? at - 1 : at + 1);
                  }}
                >
                  {way === 'up' ? '↑' : '↓'}
                </Button>
              ))}
              <Button
                variant="quiet"
                size="sm"
                data-move={`remove ${item.id}`}
                aria-label={`Remove ${nameOf(item)}`}
                // Then nobody could say what comes after it.
                disabled={isCurrent === true}
                onClick={() => {
                  setSaid(`${nameOf(item)} removed.`);
                  const next = items[at + 1] ?? items[at - 1];
                  pressed.current = { id: next?.id ?? '', way: 'remove' };
                  edit.remove(item);
                }}
              >
                ✕
              </Button>
            </span>
          );
          const row = {
            ...(edit !== undefined && {
              draggable: true,
              onDragStart: (e: React.DragEvent) => {
                // Firefox starts no drag that carries nothing.
                e.dataTransfer.setData('text/plain', nameOf(item));
                e.dataTransfer.effectAllowed = 'move';
                setDragging(item.id);
              },
              onDragOver: (e: React.DragEvent) => {
                if (dragging === null) return;
                e.preventDefault();
                setOver(item.id);
              },
              onDrop: (e: React.DragEvent) => {
                if (dragging === null) return;
                e.preventDefault();
                put(dragging, at);
              },
              onDragEnd: () => {
                setDragging(null);
                setOver(null);
              },
            }),
            className: `${edit !== undefined ? 'cursor-grab' : ''} ${
              over === item.id && dragging !== item.id ? 'bg-raised' : ''
            } ${dragging === item.id ? 'opacity-50' : ''}`,
          };
          const { track } = item;
          return track === null ? (
            <li
              key={item.id}
              {...row}
              className={`flex items-center gap-3 border-t border-hair px-4 py-3 first:border-t-0 ${row.className}`}
            >
              <span className="flex-1 text-[11.5px] text-muted">No longer available</span>
              {controls}
            </li>
          ) : (
            <TrackRow
              key={item.id}
              track={track}
              isCurrent={isCurrent}
              onPlay={() => onPlay({ ...item, track }, at)}
              row={row}
            >
              {controls}
            </TrackRow>
          );
        })}
      </ul>
      <p role="status" className="sr-only">
        {said}
      </p>
    </>
  );
}
