'use client';

import { useCallback, useEffect, useRef, useState } from 'react';

import type { Page } from './library';
import { useSession } from './session';

/**
 * A list that comes a page at a time, with the first one fetched already. An
 * open one is shown to people who have not signed in as well.
 */
export function usePages<T>(path: string, { open = false } = {}) {
  const { state, authedFetch } = useSession();
  const [items, setItems] = useState<T[] | null>(null);
  const [cursor, setCursor] = useState<string | null>(null);
  const [failed, setFailed] = useState(false);
  const busy = useRef(false);

  const load = useCallback(
    async (after: string | null) => {
      if (busy.current) return;
      busy.current = true;
      try {
        const query = after === null ? '' : `&cursor=${encodeURIComponent(after)}`;
        const res = await authedFetch(`${path}${path.includes('?') ? '&' : '?'}limit=20${query}`);
        if (!res.ok) throw new Error(String(res.status));
        const page = (await res.json()) as Page<T>;
        setItems((had) => (after === null ? page.items : [...(had ?? []), ...page.items]));
        setCursor(page.nextCursor);
        setFailed(false);
      } catch {
        setFailed(true);
      } finally {
        busy.current = false;
      }
    },
    [authedFetch, path]
  );

  // For an open list too, not before it is known who is asking: the answer says
  // what they have liked.
  const ready = state.status === 'signed-in' || (open && state.status === 'anonymous');
  useEffect(() => {
    if (ready) void load(null);
  }, [ready, load]);

  return { items, failed, more: cursor === null ? null : () => void load(cursor) };
}
