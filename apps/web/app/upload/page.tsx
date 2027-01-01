'use client';

import Link from 'next/link';
import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';

import { Button, Field, Label, Panel } from '@earshot/ui';

import type { Page } from '../lib/library';
import { PagedList } from '../lib/paged-list';
import { readProblem, useSession } from '../lib/session';
import {
  genresIn,
  isOnItsWay,
  MOST_BYTES,
  MOST_GENRES,
  readAgain,
  stateOf,
  type Upload,
} from '../lib/uploads';

export default function UploadPage() {
  const { state } = useSession();
  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Upload</h1>
            <p className="mt-1 text-[11.5px] text-muted">Your own music, for everybody to hear.</p>
          </div>
          <Link href="/listen">
            <Button variant="quiet">Catalogue</Button>
          </Link>
        </header>
        {state.status === 'signed-in' ? (
          <Mine />
        ) : state.status === 'anonymous' ? (
          <Panel title="Sign in first">
            <p className="p-4 text-[11.5px] text-muted">
              <Link href="/" className="text-accent underline">
                Sign in
              </Link>{' '}
              to upload something.
            </p>
          </Panel>
        ) : null}
      </div>
    </main>
  );
}

function Mine() {
  const { authedFetch } = useSession();
  const [items, setItems] = useState<Upload[] | null>(null);
  const [cursor, setCursor] = useState<string | null>(null);
  const [mayUpload, setMayUpload] = useState(false);
  const [failed, setFailed] = useState(false);
  const seen = useRef(false);

  const load = useCallback(
    async (after: string | null) => {
      const query = after === null ? '' : `&cursor=${encodeURIComponent(after)}`;
      try {
        const res = await authedFetch(`/me/uploads?limit=20${query}`);
        if (!res.ok) throw new Error(String(res.status));
        const page = (await res.json()) as Page<Upload> & { mayUpload: boolean };
        setItems((had) =>
          after === null ? readAgain(had ?? [], page.items) : [...(had ?? []), ...page.items]
        );
        // Where the list goes on from is where "Show more" left it, and the top
        // being read again does not change that.
        setCursor((had) => (after === null && seen.current ? had : page.nextCursor));
        seen.current = true;
        setMayUpload(page.mayUpload);
        setFailed(false);
      } catch {
        setFailed(true);
      }
    },
    [authedFetch]
  );
  useEffect(() => void load(null), [load]);

  // Asked about while there is something to hear of, and only then. Further down
  // than what is read again there is nothing to hear.
  const waiting = items?.slice(0, 20).some(isOnItsWay) ?? false;
  useEffect(() => {
    if (!waiting) return;
    const again = setInterval(() => void load(null), 2000);
    return () => clearInterval(again);
  }, [waiting, load]);

  return (
    <div className="grid gap-6">
      {mayUpload ? (
        <NewUpload onSent={(upload) => setItems((had) => readAgain(had ?? [], [upload]))} />
      ) : (
        items !== null && (
          <Panel title="New track">
            <p className="p-4 text-[11.5px] text-muted">
              Uploading is by invitation for now, and this account has none.
            </p>
          </Panel>
        )
      )}
      <Panel title="What you uploaded">
        <PagedList
          of={{ items, failed, more: cursor === null ? null : () => void load(cursor) }}
          empty="Nothing yet."
          unreachable="Could not read what you uploaded."
        >
          {items?.map((upload) => (
            <UploadRow
              key={upload.id}
              upload={upload}
              onChanged={(now) =>
                setItems((had) => had?.map((u) => (u.id === now.id ? now : u)) ?? null)
              }
            />
          ))}
        </PagedList>
      </Panel>
    </div>
  );
}

function NewUpload({ onSent }: { onSent: (upload: Upload) => void }) {
  const { sendFile } = useSession();
  const [title, setTitle] = useState('');
  const [artist, setArtist] = useState('');
  const [album, setAlbum] = useState('');
  const [position, setPosition] = useState('1');
  const [genres, setGenres] = useState('');
  const [sent, setSent] = useState<number | null>(null);
  const [said, setSaid] = useState<{ tone: 'error' | 'muted'; text: string } | null>(null);
  const picker = useRef<HTMLInputElement>(null);

  const busy = sent !== null;
  useEffect(() => {
    if (!busy) return;
    const stay = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', stay);
    return () => window.removeEventListener('beforeunload', stay);
  }, [busy]);

  async function send(e: FormEvent) {
    e.preventDefault();
    const file = picker.current?.files?.[0];
    if (file === undefined || busy) return;
    if (file.size > MOST_BYTES) {
      setSaid({ tone: 'error', text: 'That file is too large.' });
      return;
    }
    const named = genresIn(genres);
    if (named.length > MOST_GENRES) {
      setSaid({ tone: 'error', text: `A track has up to ${MOST_GENRES} genres.` });
      return;
    }
    const about = new URLSearchParams({ title, artist });
    if (album.trim() !== '') {
      about.set('album', album);
      about.set('position', position);
    }
    for (const genre of named) about.append('genre', genre);

    setSaid(null);
    setSent(0);
    try {
      const res = await sendFile(`/uploads?${about}`, file, setSent);
      if (!res.ok) {
        setSaid({ tone: 'error', text: (await readProblem(res)).title ?? 'That did not work.' });
        return;
      }
      onSent((await res.json()) as Upload);
      setSaid({ tone: 'muted', text: `${title.trim()} has been sent. What becomes of it is said below.` });
      // What the next track of the same album would have again is left.
      setTitle('');
      setPosition(String(Number(position) + 1));
      if (picker.current) picker.current.value = '';
    } catch {
      setSaid({ tone: 'error', text: 'The connection was lost. Nothing was kept, so send it again.' });
    } finally {
      setSent(null);
    }
  }

  const percent = Math.round((sent ?? 0) * 100);
  return (
    <Panel title="New track">
      <form onSubmit={send} className="p-4">
        <fieldset disabled={busy} className="grid gap-3 disabled:opacity-60">
          <div>
            <label htmlFor="file" className="mb-1.5 block">
              <Label>File</Label>
            </label>
            <input
              ref={picker}
              id="file"
              type="file"
              required
              accept=".mp3,.flac,.wav,.m4a,audio/mpeg,audio/flac,audio/wav,audio/mp4"
              className="w-full text-[11.5px] text-muted file:mr-3 file:rounded-sm file:border file:border-hair file:bg-surface file:px-3 file:py-2 file:text-primary"
            />
            <p className="mt-1.5 text-[11px] leading-snug text-muted">
              MP3, FLAC, WAV or M4A, up to half an hour.
            </p>
          </div>
          <Field
            id="title"
            label="Title"
            required
            maxLength={300}
            value={title}
            onChange={(e) => setTitle(e.target.value)}
          />
          <Field
            id="artist"
            label="Artist"
            required
            maxLength={200}
            value={artist}
            onChange={(e) => setArtist(e.target.value)}
          />
          <div className="flex gap-3">
            <Field
              id="album"
              label="Album"
              className="min-w-0 flex-1"
              placeholder="None: a single"
              maxLength={300}
              value={album}
              onChange={(e) => setAlbum(e.target.value)}
            />
            {album.trim() !== '' && (
              <Field
                id="position"
                label="Track number"
                mono
                className="w-28"
                type="number"
                required
                min={1}
                max={100}
                value={position}
                onChange={(e) => setPosition(e.target.value)}
              />
            )}
          </div>
          <Genres value={genres} onChange={setGenres} id="genres" />
        </fieldset>
        <div className="mt-4 flex flex-wrap items-center gap-3">
          <Button type="submit" variant="accent" disabled={busy}>
            Upload
          </Button>
          {busy && (
            <>
              <progress
                aria-label="Sent"
                max={100}
                value={percent}
                className="h-1.5 min-w-0 flex-1 accent-accent"
              />
              <span className="font-mono text-[11px] tabular-nums text-muted">{percent}%</span>
            </>
          )}
          {said !== null && (
            <p
              role={said.tone === 'error' ? 'alert' : 'status'}
              className={`min-w-0 flex-1 text-[11.5px] ${said.tone === 'error' ? 'text-error' : 'text-muted'}`}
            >
              {said.text}
            </p>
          )}
        </div>
      </form>
    </Panel>
  );
}

function Genres({ id, value, onChange }: { id: string; value: string; onChange: (typed: string) => void }) {
  return (
    <Field
      id={id}
      label="Genres"
      placeholder="Folk, Pop"
      maxLength={400}
      hint={`In your own words, with commas between them. Up to ${MOST_GENRES}.`}
      value={value}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}

function UploadRow({ upload, onChanged }: { upload: Upload; onChanged: (now: Upload) => void }) {
  const { authedFetch } = useSession();
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState('');
  const [genres, setGenres] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const form = `edit-${upload.id}`;

  function toggle() {
    // As it is now, and not as it was when the page opened.
    setTitle(upload.title);
    setGenres(upload.genres.join(', '));
    setError(null);
    setOpen(!open);
  }

  async function change(changes: Partial<Pick<Upload, 'title' | 'genres' | 'withdrawn'>>) {
    if ((changes.genres?.length ?? 0) > MOST_GENRES) {
      setError(`A track has up to ${MOST_GENRES} genres.`);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await authedFetch(`/uploads/${upload.id}`, {
        method: 'PATCH',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify(changes),
      });
      if (!res.ok) throw new Error((await readProblem(res)).title);
      onChanged((await res.json()) as Upload);
      setOpen(false);
    } catch {
      setError('That was not saved.');
    } finally {
      setBusy(false);
    }
  }

  return (
    <li className="border-t border-hair px-4 py-3 first:border-t-0">
      <div className="flex items-center gap-3">
        <div className="min-w-0 flex-1">
          <p className="truncate text-[12.5px]">{upload.title}</p>
          <p className="truncate text-[11px] text-muted">
            {[
              upload.artist,
              upload.album !== undefined && `${upload.album}, ${upload.position}`,
              ...upload.genres,
            ]
              .filter(Boolean)
              .join(' · ')}
          </p>
        </div>
        <Label>{stateOf(upload)}</Label>
        {upload.status === 'published' && (
          <Button
            variant="quiet"
            size="sm"
            aria-label={`Edit ${upload.title}`}
            aria-expanded={open}
            aria-controls={form}
            onClick={toggle}
          >
            Edit
          </Button>
        )}
      </div>
      {upload.failureReason !== undefined && (
        <p className="mt-1 text-[11.5px] text-error">{upload.failureReason}</p>
      )}
      {open && (
        <form
          id={form}
          className="mt-3 grid gap-3"
          onSubmit={(e) => {
            e.preventDefault();
            void change({ title, genres: genresIn(genres) });
          }}
        >
          <Field
            id={`${form}-title`}
            label="Title"
            required
            maxLength={300}
            value={title}
            onChange={(e) => setTitle(e.target.value)}
          />
          <Genres id={`${form}-genres`} value={genres} onChange={setGenres} />
          <p className="text-[11px] leading-snug text-muted">
            {upload.withdrawn
              ? 'Nobody can find or play it now. Showing it puts it back where it was.'
              : 'Hiding it takes it out of the catalogue and search, and nobody can play it. It can be shown again.'}
          </p>
          <div className="flex items-center gap-2">
            <Button type="submit" variant="accent" disabled={busy || title.trim() === ''}>
              Save
            </Button>
            <Button
              variant="quiet"
              className="ml-auto"
              disabled={busy}
              onClick={() => void change({ withdrawn: !upload.withdrawn })}
            >
              {upload.withdrawn ? 'Show' : 'Hide'}
            </Button>
          </div>
        </form>
      )}
      {error !== null && (
        <p role="alert" className="mt-2 text-[11.5px] text-error">
          {error}
        </p>
      )}
    </li>
  );
}
