'use client';

/**
 * Opening a room, or getting into one.
 *
 * Deliberately two things on one page: the whole feature is "listen with
 * someone", and splitting the two halves of that across two screens makes
 * the first thing a visitor does a navigation decision.
 */
import { useRouter } from 'next/navigation';
import Link from 'next/link';
import { useState, type FormEvent } from 'react';

import { Button, Field, Panel } from '@earshot/ui';

import { useSession } from '../lib/session';

export default function Rooms() {
  const { state, authedFetch } = useSession();
  const router = useRouter();
  const [name, setName] = useState('');
  const [everyone, setEveryone] = useState(false);
  const [code, setCode] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const signedIn = state.status === 'signed-in';

  async function openRoom(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await authedFetch('/rooms', {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({
          name,
          queuePermission: everyone ? 'open' : 'host_only',
        }),
      });
      if (!res.ok) throw new Error(String(res.status));
      const room = (await res.json()) as { id: string };
      router.push(`/rooms/${room.id}`);
    } catch {
      setError('Could not open that room.');
      setBusy(false);
    }
  }

  async function joinRoom(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      const res = await authedFetch('/rooms/join', {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body: JSON.stringify({ inviteCode: code.trim() }),
      });
      if (!res.ok) throw new Error(String(res.status));
      const ticket = (await res.json()) as { room: { id: string } };
      // The ticket is fetched again by the room page. It lasts a minute
      // and is spent in a second, so re-asking costs nothing and keeps
      // this page from having to hand state across a navigation.
      router.push(`/rooms/${ticket.room.id}?code=${encodeURIComponent(code.trim())}`);
    } catch {
      setError('No room with that code.');
      setBusy(false);
    }
  }

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">Rooms</h1>
            <p className="mt-1 text-[11.5px] text-muted">
              Listen to the same thing, at the same moment.
            </p>
          </div>
          <Link href="/listen">
            <Button variant="quiet">Catalogue</Button>
          </Link>
        </header>

        {!signedIn ? (
          <Panel title="Sign in first">
            <p className="p-4 text-[11.5px] text-muted">
              A room needs to know who is in it.{' '}
              <Link href="/" className="text-accent underline">
                Sign in
              </Link>
              .
            </p>
          </Panel>
        ) : (
          <div className="grid gap-6">
            <Panel title="Open a room">
              <form onSubmit={openRoom} className="p-4">
                <Field
                  id="room-name"
                  label="Name"
                  required
                  maxLength={80}
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
                <label className="mt-3 flex items-center gap-2 text-[11.5px] text-muted">
                  <input
                    type="checkbox"
                    checked={everyone}
                    onChange={(e) => setEveryone(e.target.checked)}
                  />
                  Let everyone control playback
                </label>
                <div className="mt-5">
                  <Button type="submit" variant="accent" disabled={busy || name.trim() === ''}>
                    {busy ? 'Working…' : 'Open'}
                  </Button>
                </div>
              </form>
            </Panel>

            <Panel title="Join one">
              <form onSubmit={joinRoom} className="p-4">
                <Field
                  id="invite-code"
                  label="Invite code"
                  hint="The host has it. It is long on purpose."
                  required
                  value={code}
                  onChange={(e) => setCode(e.target.value)}
                />
                <div className="mt-5">
                  <Button type="submit" variant="ghost" disabled={busy || code.trim() === ''}>
                    Join
                  </Button>
                </div>
              </form>
            </Panel>

            {error !== null && (
              <p role="alert" className="text-[11.5px] text-error">
                {error}
              </p>
            )}
          </div>
        )}
      </div>
    </main>
  );
}
