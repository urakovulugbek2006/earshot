'use client';

/**
 * The session, held above the router.
 *
 * Three decisions here, each with a reason that outlives this file:
 *
 * **The access token lives in a variable, not in storage.** `localStorage`
 * and `sessionStorage` are readable by any script on the page, so putting it
 * there would undo the httpOnly cookie. In memory it dies with the tab, which
 * is why `restore()` exists.
 *
 * **Restoring a session is a refresh call.** On a reload the token is gone but
 * the cookie is not, so the first thing the app does is ask the BFF to trade
 * the cookie for a new token. That round trip is the visible cost of keeping
 * the long-lived credential out of JavaScript's reach, and it is worth it.
 *
 * **A 401 is retried exactly once.** The token lasts fifteen minutes, so an
 * expiry mid-session is normal, not exceptional: refresh and try again. Once,
 * though — retrying a second time after a refresh that also failed is how you
 * build an infinite loop against your own login endpoint.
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

export type User = {
  id: string;
  email: string;
  /** What other listeners see. Null until one is given. */
  displayName: string | null;
  emailVerified: boolean;
  createdAt: string;
};

export type SessionState =
  | { status: 'restoring' }
  | { status: 'anonymous' }
  | { status: 'signed-in'; user: User };

/** The shape every failure arrives in — RFC 9457, from packages/contracts. */
type Problem = { code?: string; title?: string; detail?: string; status?: number };

export class RequestFailed extends Error {
  constructor(readonly problem: Problem, readonly status: number) {
    super(problem.title ?? `request failed with ${status}`);
    this.name = 'RequestFailed';
  }
}

type Ctx = {
  state: SessionState;
  signIn(email: string, password: string): Promise<void>;
  register(email: string, password: string, displayName: string): Promise<void>;
  /** Changes what other listeners see. */
  rename(displayName: string): Promise<void>;
  signOut(): Promise<void>;
  /** Calls the API with the access token, refreshing once if it has expired. */
  authedFetch(path: string, init?: RequestInit): Promise<Response>;
  /** PUTs a piece of a file, saying as it goes what share of it has gone. */
  sendPart(path: string, part: Blob, on: { onSent: (share: number) => void; signal: AbortSignal }): Promise<Response>;
};

const SessionContext = createContext<Ctx | null>(null);

/** Same origin: next.config.ts rewrites /api/v1 to the BFF, so the cookie just works. */
const API = '/api/v1';

/** How long a part that is being sent may make no progress. */
const SILENCE = 30_000;

/** A tab that waits for an answer that never comes keeps the others waiting too. */
const PATIENCE = 15_000;

/**
 * One tab at a time. They all have the same cookie, and two that trade it at the
 * same moment look like somebody who stole it. The second finds the new one.
 */
function oneTabAtATime<T>(work: () => Promise<T>): Promise<T> {
  // Not there on a page that came over plain http, other than from localhost.
  return navigator.locks === undefined ? work() : navigator.locks.request('earshot-refresh', work);
}

export async function readProblem(res: Response): Promise<Problem> {
  try {
    return (await res.json()) as Problem;
  } catch {
    return { status: res.status, title: 'Something went wrong' };
  }
}

export function SessionProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<SessionState>({ status: 'restoring' });
  const token = useRef<string | null>(null);

  const adopt = useCallback((body: { user: User; accessToken: string }) => {
    token.current = body.accessToken;
    setState({ status: 'signed-in', user: body.user });
  }, []);

  const forget = useCallback(() => {
    token.current = null;
    setState({ status: 'anonymous' });
  }, []);

  /**
   * Trades the httpOnly cookie for a fresh access token.
   *
   * One trade at a time, shared by whoever needs it. A page that asks for four
   * lists finds out four times over that the token has expired, and a cookie
   * that is traded twice looks stolen: identity ends the session.
   *
   * Says whether there is a new one. Being told to sign in again is the end of
   * the session. Any other refusal is as good as a line that broke: it throws,
   * and the next request asks again.
   */
  const trade = useRef<Promise<boolean> | null>(null);
  const refresh = useCallback((): Promise<boolean> => {
    trade.current ??= (async () => {
      const res = await oneTabAtATime(() =>
        fetch(`${API}/auth/refresh`, { method: 'POST', signal: AbortSignal.timeout(PATIENCE) })
      );
      // Said to be of no interest, or its connection is kept for whoever may
      // still read it.
      if (!res.ok) void res.body?.cancel();
      if (res.status === 401) {
        forget();
        return false;
      }
      if (!res.ok) throw new Error(`refreshing was answered with ${res.status}`);
      adopt(await res.json());
      return true;
    })().finally(() => {
      trade.current = null;
    });
    return trade.current;
  }, [adopt, forget]);

  useEffect(() => {
    // A reload loses the token but not the cookie. No cookie, no session —
    // which is the ordinary case for a first visit, not an error.
    let cancelled = false;
    void refresh()
      // Unreachable is not signed in either, and pages wait for one or the other.
      .catch(() => false)
      .then((ok) => {
        if (!cancelled && !ok) forget();
      });
    return () => {
      cancelled = true;
    };
  }, [refresh, forget]);

  const open = useCallback(
    async (path: string, body: Record<string, string>) => {
      const res = await fetch(`${API}${path}`, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify(body),
      });
      if (!res.ok) throw new RequestFailed(await readProblem(res), res.status);
      adopt(await res.json());
    },
    [adopt]
  );

  // Its own callback, so that it keeps its identity when the state changes. A
  // room's connection is an effect that depends on this function: made afresh
  // on every refresh, it would hang up on the room each time a token expired.
  const authedFetch = useCallback(
    async (path: string, init?: RequestInit) => {
      const send = () =>
        fetch(`${API}${path}`, {
          ...init,
          headers: {
            ...(init?.headers ?? {}),
            ...(token.current === null ? {} : { authorization: `Bearer ${token.current}` }),
          },
        });

      const first = await send();
      if (first.status !== 401) return first;

      // Expired, most likely. One refresh, one retry, then give up.
      if (!(await refresh())) return first;
      void first.body?.cancel();
      return send();
    },
    [refresh]
  );

  const sendPart = useCallback<Ctx['sendPart']>(
    async (path, part, { onSent, signal }) => {
      // Not fetch, which does not say how much of a body has gone.
      const send = () =>
        new Promise<Response>((resolve, reject) => {
          const xhr = new XMLHttpRequest();
          // A phone that leaves the house keeps its connection open and hears
          // nothing on it, for minutes. This is when to believe that it is gone.
          let silence: ReturnType<typeof setTimeout>;
          const heard = () => {
            clearTimeout(silence);
            silence = setTimeout(() => xhr.abort(), SILENCE);
          };
          const abort = () => xhr.abort();
          xhr.open('PUT', `${API}${path}`);
          xhr.setRequestHeader('authorization', `Bearer ${token.current}`);
          xhr.upload.onprogress = (e) => {
            heard();
            onSent(e.loaded / e.total);
          };
          xhr.onload = () => resolve(new Response(xhr.responseText, { status: xhr.status }));
          xhr.onerror = xhr.onabort = () => reject(new Error('the connection was lost'));
          xhr.onloadend = () => {
            clearTimeout(silence);
            signal.removeEventListener('abort', abort);
          };
          signal.addEventListener('abort', abort);
          heard();
          xhr.send(part);
        });

      const first = await send();
      if (first.status !== 401) return first;
      return (await refresh()) ? send() : first;
    },
    [refresh]
  );

  const value = useMemo<Ctx>(
    () => ({
      state,
      signIn: (email, password) => open('/auth/login', { email, password }),
      register: (email, password, displayName) =>
        open('/auth/register', {
          email,
          password,
          // Absent, not empty: an empty name is a mistake and no name is not.
          ...(displayName.trim() === '' ? {} : { displayName }),
        }),

      async rename(displayName) {
        const res = await authedFetch('/me', {
          method: 'PATCH',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ displayName }),
        });
        if (!res.ok) throw new RequestFailed(await readProblem(res), res.status);
        setState({ status: 'signed-in', user: (await res.json()) as User });
      },

      async signOut() {
        // Clear locally whatever the server says. A logout that appears to
        // fail leaves someone looking at a page they asked to leave.
        try {
          await fetch(`${API}/auth/logout`, { method: 'POST' });
        } finally {
          forget();
        }
      },

      authedFetch,
      sendPart,
    }),
    [state, open, forget, authedFetch, sendPart]
  );

  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

export function useSession(): Ctx {
  const ctx = useContext(SessionContext);
  if (ctx === null) throw new Error('useSession must be used inside <SessionProvider>');
  return ctx;
}
