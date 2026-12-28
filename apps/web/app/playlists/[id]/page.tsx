'use client';

import Link from 'next/link';
import { useParams, useRouter } from 'next/navigation';
import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import { moved, neighbours, nextPlayable, type Playlist, type PlaylistItem } from '../../lib/library';
import { usePlayer } from '../../lib/player';
import { useSession } from '../../lib/session';
import { TrackRow } from '../../lib/track-row';

type Detail = Playlist & { items: PlaylistItem[] };

const nameOf = (item: PlaylistItem) => item.track?.title ?? 'Unavailable track';

export default function PlaylistPage() {
  const { id } = useParams<{ id: string }>();
  const { state, authedFetch } = useSession();
  const router = useRouter();

  const [playlist, setPlaylist] = useState<Detail | null>(null);
  const [problem, setProblem] = useState<'missing' | 'unreachable' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [said, setSaid] = useState('');
  const items = playlist?.items ?? [];

  const { player, play, panel } = usePlayer((as) => {
    const next = nextPlayable(items, (i) => i.id === as);
    if (next) void play(next.track, next.id);
  });

  const load = useCallback(async () => {
    const res = await authedFetch(`/playlists/${encodeURIComponent(id)}`).catch(() => null);
    if (res?.ok) {
      setPlaylist((await res.json()) as Detail);
      setProblem(null);
    } else setProblem(res?.status === 404 ? 'missing' : 'unreachable');
  }, [authedFetch, id]);

  const signedIn = state.status === 'signed-in';
  useEffect(() => {
    if (signedIn) void load();
  }, [signedIn, load]);

  // One change after another, in the order they were made. The screen does not
  // wait for them, so a second one is often described in terms of the first.
  const queue = useRef<Promise<unknown>>(Promise.resolve());
  const send = useCallback(
    (path: string, method: string, body?: object): Promise<Response | null> => {
      const request = queue.current.then(async () => {
        const res = await authedFetch(`/playlists/${encodeURIComponent(id)}${path}`, {
          method,
          ...(body === undefined
            ? {}
            : { headers: { 'content-type': 'application/json' }, body: JSON.stringify(body) }),
        }).catch(() => null);
        if (!res?.ok) {
          setError('That was not saved. This is how the playlist is now.');
          await load();
          return null;
        }
        return res;
      });
      queue.current = request;
      return request;
    },
    [authedFetch, id, load]
  );

  /* ── order ─────────────────────────────────────────────────────────── */

  const [dragging, setDragging] = useState<string | null>(null);
  const [over, setOver] = useState<string | null>(null);
  const list = useRef<HTMLUListElement | null>(null);
  const pressed = useRef<{ id: string; way: 'up' | 'down' } | null>(null);

  function put(itemId: string, to: number) {
    const from = items.findIndex((i) => i.id === itemId);
    if (playlist === null || from === -1 || from === to) return;
    const next = moved(items, from, to);
    setError(null);
    setPlaylist({ ...playlist, items: next });
    setSaid(`${nameOf(items[from] as PlaylistItem)} is now ${to + 1} of ${items.length}.`);
    void send(`/items/${itemId}`, 'PATCH', neighbours(next, itemId));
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
    (find(way) ?? find(way === 'up' ? 'down' : 'up'))?.focus();
  }, [playlist]);

  function remove(item: PlaylistItem) {
    if (playlist === null) return;
    setError(null);
    setPlaylist({ ...playlist, items: items.filter((i) => i.id !== item.id) });
    setSaid(`${nameOf(item)} removed.`);
    void send(`/items/${item.id}`, 'DELETE');
  }

  const isMine = signedIn && playlist?.ownerId === state.user.id;

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div className="min-w-0">
            <h1 className="truncate text-[22px] font-semibold tracking-tight">
              {playlist?.title ?? 'Playlist'}
            </h1>
            {playlist?.description != null && (
              <p className="mt-1 whitespace-pre-line text-[11.5px] text-muted">
                {playlist.description}
              </p>
            )}
          </div>
          <Link href="/library">
            <Button variant="quiet">Library</Button>
          </Link>
        </header>

        {state.status === 'anonymous' ? (
          <Panel title="Sign in first">
            <p className="p-4 text-[11.5px] text-muted">
              <Link href="/" className="text-accent underline">
                Sign in
              </Link>{' '}
              to open this playlist.
            </p>
          </Panel>
        ) : playlist === null ? (
          <Panel>
            <p className="p-4 text-[11.5px] text-muted">
              {problem === 'missing'
                ? 'There is no such playlist, or it is private.'
                : problem === 'unreachable'
                  ? 'Could not reach your library.'
                  : 'Reading…'}
            </p>
          </Panel>
        ) : (
          <div className="grid gap-6">
            <Panel
              title="Tracks"
              aside={<Label>{items.length === 1 ? '1 track' : `${items.length} tracks`}</Label>}
            >
              {error !== null && (
                <p role="alert" className="px-4 pt-3 text-[11.5px] text-error">
                  {error}
                </p>
              )}
              {items.length === 0 && (
                <p className="p-4 text-[11.5px] text-muted">
                  Empty. Tracks are added from the{' '}
                  <Link href="/listen" className="text-accent underline">
                    catalogue
                  </Link>
                  .
                </p>
              )}
              <ul ref={list}>
                {items.map((item, at) => {
                  const controls = isMine && (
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
                        aria-label={`Remove ${nameOf(item)}`}
                        onClick={() => remove(item)}
                      >
                        ✕
                      </Button>
                    </span>
                  );
                  const track = item.track;
                  const row = {
                    ...(isMine && {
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
                    className: `${isMine ? 'cursor-grab' : ''} ${
                      over === item.id && dragging !== item.id ? 'bg-raised' : ''
                    } ${dragging === item.id ? 'opacity-50' : ''}`,
                  };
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
                      as={item.id}
                      track={track}
                      player={player}
                      onPlay={() => void play(track, item.id)}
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
            </Panel>

            {panel}

            {isMine && (
              <Settings
                playlist={playlist}
                onSave={async (changes) => {
                  setError(null);
                  const res = await send('', 'PATCH', changes);
                  if (res === null) return false;
                  const now = (await res.json()) as Playlist;
                  setPlaylist((p) => p && { ...p, ...now });
                  return true;
                }}
                onDelete={async () => {
                  if ((await send('', 'DELETE')) !== null) router.push('/library');
                }}
              />
            )}
          </div>
        )}
      </div>
    </main>
  );
}

const WHO: Record<Playlist['visibility'], string> = {
  private: 'Only you',
  unlisted: 'Anyone with the link',
  public: 'Everyone',
};

function Settings({
  playlist,
  onSave,
  onDelete,
}: {
  playlist: Playlist;
  onSave: (changes: Pick<Playlist, 'title' | 'description' | 'visibility'>) => Promise<boolean>;
  onDelete: () => Promise<void>;
}) {
  const [title, setTitle] = useState(playlist.title);
  const [description, setDescription] = useState(playlist.description ?? '');
  const [visibility, setVisibility] = useState(playlist.visibility);
  const [sure, setSure] = useState(false);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);

  async function save(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setSaved(await onSave({ title, description: description.trim() || null, visibility }));
    setBusy(false);
  }

  return (
    <Panel title="About it">
      <form onSubmit={save} onChange={() => setSaved(false)} className="grid gap-3 p-4">
        <Field
          id="title"
          label="Title"
          maxLength={200}
          value={title}
          onChange={(e) => setTitle(e.target.value)}
        />
        <Field
          id="description"
          label="Description"
          maxLength={2000}
          value={description}
          onChange={(e) => setDescription(e.target.value)}
        />
        <fieldset>
          <legend>
            <Label>Who can open it</Label>
          </legend>
          <div className="mt-2 flex flex-wrap gap-x-4 gap-y-2">
            {(Object.keys(WHO) as Playlist['visibility'][]).map((v) => (
              <label key={v} className="flex items-center gap-2 text-[11.5px]">
                <input
                  type="radio"
                  name="visibility"
                  checked={visibility === v}
                  onChange={() => setVisibility(v)}
                />
                {WHO[v]}
              </label>
            ))}
          </div>
        </fieldset>
        <div className="mt-2 flex items-center gap-2">
          <Button type="submit" variant="accent" disabled={busy || title.trim() === ''}>
            Save
          </Button>
          <span role="status" className="text-[11px] text-muted">
            {saved ? 'Saved.' : ''}
          </span>
          <Button
            variant="quiet"
            className="ml-auto"
            onBlur={() => setSure(false)}
            onClick={() => (sure ? void onDelete() : setSure(true))}
          >
            {sure ? 'Really delete?' : 'Delete'}
          </Button>
        </div>
      </form>
    </Panel>
  );
}
