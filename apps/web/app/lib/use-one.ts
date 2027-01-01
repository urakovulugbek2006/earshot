'use client';

import { useEffect, useState } from 'react';

import { useSession } from './session';

/**
 * One thing out of the catalogue, for a page that is about it and open to
 * anybody. Keep a page for each path, with `key`: this one does not forget what
 * it has when the path changes.
 */
export function useOne<T>(path: string) {
  const { state, authedFetch } = useSession();
  const [found, setFound] = useState<T | null>(null);
  const [problem, setProblem] = useState<'missing' | 'unreachable' | null>(null);

  useEffect(() => {
    // Not before it is known who is asking: the answer says what they like.
    if (state.status === 'restoring') return;
    let cancelled = false;
    void authedFetch(path)
      .catch(() => null)
      .then(async (res) => {
        const one = res?.ok ? ((await res.json()) as T) : null;
        if (cancelled) return;
        setFound(one);
        setProblem(one !== null ? null : res?.status === 404 ? 'missing' : 'unreachable');
      });
    return () => {
      cancelled = true;
    };
  }, [state.status, authedFetch, path]);

  return { found, problem };
}
