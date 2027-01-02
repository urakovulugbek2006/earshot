'use client';

import { useEffect, useState } from 'react';

import type { Artist, Playlist, Track } from './library';
import { useSession } from './session';

export type Found = {
  tracks: Track[];
  artists: Artist[];
  albums: { id: string; title: string; artist: Artist }[];
  /** Absent when signed out, for a genre, or when the library did not answer. */
  playlists?: Playlist[];
};

export type Search =
  | { status: 'idle' }
  | { status: 'searching' }
  | { status: 'failed' }
  | { status: 'found'; text: string; found: Found };

/** Long enough that a word typed at speed is one question and not six. */
const PAUSE_MS = 150;

export function useSearch(typed: string, genre: string | null): Search {
  const { state, authedFetch } = useSession();
  const [search, setSearch] = useState<Search>({ status: 'idle' });
  const text = typed.trim();

  useEffect(() => {
    if (text === '') {
      setSearch({ status: 'idle' });
      return;
    }
    if (state.status === 'restoring') return;
    // What was found for the last word stays until there is something for this
    // one. Cleared at every letter, the page would blink all the way through.
    setSearch((s) => (s.status === 'found' ? s : { status: 'searching' }));

    // Aborted when the text changes, which is what keeps a slow answer to an
    // earlier word from arriving over a later one.
    const asking = new AbortController();
    const timer = setTimeout(async () => {
      const path = `/search?q=${encodeURIComponent(text)}${genre === null ? '' : `&genre=${genre}`}`;
      const init = { signal: asking.signal };
      try {
        const res = await (state.status === 'signed-in'
          ? authedFetch(path, init)
          : fetch(`/api/v1${path}`, init));
        if (!res.ok) throw new Error(String(res.status));
        const found = (await res.json()) as Found;
        if (!asking.signal.aborted) setSearch({ status: 'found', text, found });
      } catch {
        if (!asking.signal.aborted) setSearch({ status: 'failed' });
      }
    }, PAUSE_MS);
    return () => {
      clearTimeout(timer);
      asking.abort();
    };
  }, [text, genre, state.status, authedFetch]);

  return search;
}
