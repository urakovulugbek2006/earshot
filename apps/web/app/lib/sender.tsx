'use client';

/**
 * The one file that is being sent. Above the pages, like the player: a part
 * takes long enough for somebody to go and listen to something, and a page that
 * went away would take the file with it.
 */
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from 'react';

import { useSession } from './session';
import { Refused, sendParts, type Upload } from './uploads';

type Ctx = {
  /** `waiting` is between two tries: what was on its way broke off. */
  now: { id: string; share: number; waiting: boolean } | null;
  /** Why the last one stopped, if it was not for the connection. */
  trouble: { id: string; text: string } | null;
  /** The last one that got there, as it was then. Newer than a list that was read before. */
  sent: Upload | null;
  send(upload: Upload, file: File): void;
  stop(id: string): void;
};

const SenderContext = createContext<Ctx | null>(null);

export function useSender(): Ctx {
  const ctx = useContext(SenderContext);
  if (ctx === null) throw new Error('useSender outside of SenderProvider');
  return ctx;
}

/** Twice as long each time, up to half a minute, or until there is a network again. */
function pause(tries: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    const on = () => {
      clearTimeout(timer);
      window.removeEventListener('online', on);
      signal.removeEventListener('abort', on);
      resolve();
    };
    const timer = setTimeout(on, Math.min(30, 2 ** tries) * 1000);
    window.addEventListener('online', on);
    signal.addEventListener('abort', on);
  });
}

export function SenderProvider({ children }: { children: ReactNode }) {
  const { state, sendPart } = useSession();
  const [now, setNow] = useState<Ctx['now']>(null);
  const [trouble, setTrouble] = useState<Ctx['trouble']>(null);
  const [sent, setSent] = useState<Upload | null>(null);
  const current = useRef<{ id: string; stop: AbortController } | null>(null);

  const send = useCallback(
    (upload: Upload, file: File) => {
      const { id, sending } = upload;
      if (current.current !== null || sending === undefined) return;
      const stop = new AbortController();
      current.current = { id, stop };
      setTrouble(null);
      setNow({ id, share: 0, waiting: false });
      sendParts(file, sending, {
        signal: stop.signal,
        put: async (number, part, onSent) => {
          const res = await sendPart(`/uploads/${id}/parts/${number}`, part, { onSent, signal: stop.signal });
          const answer = res.ok ? ((await res.clone().json()) as Upload) : null;
          if (answer !== null && answer.sending === undefined) setSent(answer);
          return res;
        },
        onShare: (share) => setNow({ id, share, waiting: false }),
        pause: (tries) => {
          setNow((had) => had && { ...had, waiting: true });
          return pause(tries, stop.signal);
        },
      })
        .catch((err: unknown) => {
          if (stop.signal.aborted) return;
          setTrouble({ id, text: err instanceof Refused ? err.message : 'That file could not be read.' });
        })
        .finally(() => {
          current.current = null;
          setNow(null);
        });
    },
    [sendPart]
  );

  const stop = useCallback((id: string) => {
    if (current.current?.id === id) current.current.stop.abort();
  }, []);

  // It is in the name of somebody who is not there any more.
  useEffect(() => {
    if (state.status === 'anonymous') current.current?.stop.abort();
  }, [state.status]);

  const busy = now !== null;
  useEffect(() => {
    if (!busy) return;
    const stay = (e: BeforeUnloadEvent) => e.preventDefault();
    window.addEventListener('beforeunload', stay);
    return () => window.removeEventListener('beforeunload', stay);
  }, [busy]);

  const value = useMemo(() => ({ now, trouble, sent, send, stop }), [now, trouble, sent, send, stop]);
  return <SenderContext.Provider value={value}>{children}</SenderContext.Provider>;
}
