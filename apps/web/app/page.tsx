'use client';

/**
 * The walking skeleton's last link: a form that actually signs you in.
 *
 * Browser -> Next (rewrite) -> BFF -> identity -> Postgres, and back with a
 * token the page holds in memory and a cookie it cannot read.
 */
import Link from 'next/link';
import { useState, type FormEvent } from 'react';

import { Button, Field, Panel, StatusChip } from '@earshot/ui';

import { RequestFailed, useSession } from './lib/session';

/** Problem codes to wording. Anything unlisted keeps the server's own title. */
const SAYS: Record<string, string> = {
  invalid_credentials: 'Wrong email or password.',
  email_taken: 'That email already has an account. Try signing in.',
  rate_limited: 'Too many attempts. Wait a moment.',
  session_expired: 'That session has ended. Sign in again.',
  refresh_reused: 'This session was ended for safety. Sign in again.',
};

export default function Home() {
  const { state, signIn, register, signOut } = useSession();

  const [mode, setMode] = useState<'sign-in' | 'register'>('sign-in');
  const [email, setEmail] = useState('');
  const [name, setName] = useState('');
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await (mode === 'sign-in' ? signIn(email, password) : register(email, password, name));
      setPassword('');
    } catch (err) {
      setError(
        err instanceof RequestFailed
          ? (SAYS[err.problem.code ?? ''] ??
              // The domain says which field and why; the title only that one was wrong.
              err.problem.detail ??
              'Check what you typed.')
          : 'Could not reach the server.'
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="min-h-dvh bg-base px-4 py-16 text-primary">
      <div className="mx-auto w-full max-w-sm">
        <header className="mb-8">
          <h1 className="text-[22px] font-semibold tracking-tight">Earshot</h1>
          <p className="mt-1 text-[11.5px] text-muted">
            Listen to the same thing, at the same moment.
          </p>
        </header>

        {state.status === 'restoring' ? (
          <Panel>
            {/* Not a spinner: this is one request, and a spinner that flashes
                for 80 ms reads as a glitch. */}
            <p className="p-4 text-[11.5px] text-muted">Checking for a session…</p>
          </Panel>
        ) : state.status === 'signed-in' ? (
          <Panel title="Signed in" aside={<StatusChip tone="live">session open</StatusChip>}>
            <div className="p-4">
              <p className="font-mono text-[12px] break-all">{state.user.email}</p>
              <p className="mt-1 text-[11.5px] text-muted">
                Joined {new Date(state.user.createdAt).toLocaleDateString()}
              </p>
              <NameForm key={state.user.id} name={state.user.displayName} />
              <div className="mt-5 flex flex-wrap gap-2">
                <Button variant="ghost" onClick={() => void signOut()}>
                  Sign out
                </Button>
                <Link href="/listen">
                  <Button variant="accent">Listen</Button>
                </Link>
                <Link href="/library">
                  <Button variant="ghost">Library</Button>
                </Link>
                <Link href="/rooms">
                  <Button variant="ghost">Rooms</Button>
                </Link>
                <Link href="/gallery">
                  <Button variant="quiet">Design gallery</Button>
                </Link>
              </div>
            </div>
          </Panel>
        ) : (
          <Panel title={mode === 'sign-in' ? 'Sign in' : 'Create an account'}>
            <form onSubmit={submit} noValidate className="p-4">
              <div className="grid gap-3">
                <Field
                  id="email"
                  label="Email"
                  type="email"
                  autoComplete="email"
                  required
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                />
                {mode === 'register' && (
                  <Field
                    id="display-name"
                    label="Your name"
                    autoComplete="nickname"
                    maxLength={40}
                    hint="What people in a room see. You can leave it for later."
                    value={name}
                    onChange={(e) => setName(e.target.value)}
                  />
                )}
                <Field
                  id="password"
                  label="Password"
                  type="password"
                  // Tells a password manager which box to fill, and which to
                  // offer to generate.
                  autoComplete={mode === 'sign-in' ? 'current-password' : 'new-password'}
                  required
                  minLength={12}
                  // Spread rather than hint={undefined}: the repo compiles
                  // with exactOptionalPropertyTypes, where "absent" and
                  // "present but undefined" are different things.
                  {...(mode === 'register'
                    ? { hint: 'At least 12 characters. Length only — no symbol rules.' }
                    : {})}
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>

              {error !== null && (
                // aria-live so a screen reader hears the failure; without it
                // the message appears silently and the form looks unchanged.
                <p role="alert" aria-live="polite" className="mt-3 text-[11.5px] text-error">
                  {error}
                </p>
              )}

              <div className="mt-5 flex items-center justify-between gap-3">
                <Button type="submit" variant="accent" disabled={busy}>
                  {busy ? 'Working…' : mode === 'sign-in' ? 'Sign in' : 'Create account'}
                </Button>
                <Button
                  type="button"
                  variant="quiet"
                  onClick={() => {
                    setMode(mode === 'sign-in' ? 'register' : 'sign-in');
                    setError(null);
                  }}
                >
                  {mode === 'sign-in' ? 'Create an account' : 'I have an account'}
                </Button>
              </div>
            </form>
          </Panel>
        )}

        <p className="mt-6 text-[11px] text-muted">
          The access token lives in memory for fifteen minutes. The refresh token is in a cookie
          this page cannot read.
        </p>
      </div>
    </main>
  );
}

function NameForm({ name }: { name: string | null }) {
  const { rename } = useSession();
  const [draft, setDraft] = useState(name ?? '');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      await rename(draft);
    } catch (err) {
      setError(
        err instanceof RequestFailed
          ? (err.problem.detail ?? 'That name will not do.')
          : 'Could not reach the server.'
      );
    } finally {
      setBusy(false);
    }
  }

  return (
    <form onSubmit={submit} className="mt-4">
      <div className="flex items-end gap-2">
        <Field
          id="display-name"
          label="Your name"
          className="min-w-0 flex-1"
          autoComplete="nickname"
          maxLength={40}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
        <Button type="submit" disabled={busy || draft.trim() === '' || draft === name}>
          Save
        </Button>
      </div>
      <p className="mt-1 text-[11px] text-muted">
        {name === null
          ? 'Until you give one, people in a room see a piece of your id.'
          : 'What people in a room see.'}
      </p>
      {error !== null && (
        <p role="alert" className="mt-1 text-[11.5px] text-error">
          {error}
        </p>
      )}
    </form>
  );
}
