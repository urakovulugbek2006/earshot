'use client';

import Link from 'next/link';
import { useParams, useRouter } from 'next/navigation';
import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import { isPlayable, moved, neighbours, type Item, type Playlist } from '../../lib/library';
import { OrderedTracks } from '../../lib/ordered-tracks';
import { usePlayer } from '../../lib/player';
import { useSession } from '../../lib/session';

type Detail = Playlist & { items: Item[] };

export default function PlaylistPage() {
  const { id } = useParams<{ id: string }>();
  const { state, authedFetch } = useSession();
  const router = useRouter();

  const [playlist, setPlaylist] = useState<Detail | null>(null);
  const [problem, setProblem] = useState<'missing' | 'unreachable' | null>(null);
  const [error, setError] = useState<string | null>(null);
  const items = playlist?.items ?? [];

  const { playAll } = usePlayer();
  const playable = items.filter(isPlayable);
  const playFrom = (itemId: string | null) =>
    playAll(
      playable.map((i) => i.track),
      itemId === null ? null : playable.findIndex((i) => i.id === itemId)
    );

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

  function move(from: number, to: number) {
    if (playlist === null) return;
    const next = moved(items, from, to);
    const { id: itemId } = next[to]!;
    setError(null);
    setPlaylist({ ...playlist, items: next });
    void send(`/items/${itemId}`, 'PATCH', neighbours(next, itemId));
  }

  function remove({ id: itemId }: Item) {
    if (playlist === null) return;
    setError(null);
    setPlaylist({ ...playlist, items: items.filter((i) => i.id !== itemId) });
    void send(`/items/${itemId}`, 'DELETE');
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
              aside={
                <span className="flex items-center gap-3">
                  <Label>{items.length === 1 ? '1 track' : `${items.length} tracks`}</Label>
                  {playable[0] !== undefined && (
                    <Button
                      variant="accent"
                      size="sm"
                      onClick={() => playFrom(null)}
                    >
                      Play all
                    </Button>
                  )}
                </span>
              }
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
              <OrderedTracks
                items={items}
                onPlay={(item) => playFrom(item.id)}
                edit={isMine ? { move, remove } : undefined}
              />
            </Panel>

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
