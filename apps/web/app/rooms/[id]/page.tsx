'use client';

/**
 * One room: the socket, the player, and enough numbers on screen to tell
 * whether the thing actually works.
 *
 * The drift and offset readouts are not debug clutter. The whole claim of
 * this feature is "under 250 ms apart", and a claim nobody can see is a
 * claim nobody can check — including the person who built it.
 */
import Link from 'next/link';
import { useParams, useSearchParams } from 'next/navigation';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

import { Button, Label, Panel, StatusChip } from '@earshot/ui';

import type { ChatLine } from '../../lib/chat';
import type { Rights } from '../../lib/licences';
import { labels, Names, type Person } from '../../lib/names';
import {
  RoomSync,
  targetPositionMs,
  type Action,
  type ConnectionStatus,
  type RoomState,
} from '../../lib/room-sync';
import { RightsLine } from '../../lib/rights';
import { useSession } from '../../lib/session';
import { Chat } from './chat';

type Room = {
  id: string;
  name: string;
  hostId: string;
  queuePermission: 'host_only' | 'open';
  inviteCode?: string;
};

type Track = { id: string; title: string; durationMs: number; artists: { name: string }[]; rights?: Rights };

const mmss = (ms: number) => {
  const total = Math.max(0, Math.round(ms / 1000));
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
};

export default function RoomPage() {
  const params = useParams<{ id: string }>();
  const search = useSearchParams();
  const { state: session, authedFetch } = useSession();

  const [room, setRoom] = useState<Room | null>(null);
  const [tracks, setTracks] = useState<Track[]>([]);
  /** What is on, if it is not among them. */
  const [other, setOther] = useState<Track | null>(null);
  const [roomState, setRoomState] = useState<RoomState | null>(null);
  const [members, setMembers] = useState<string[]>([]);
  const [away, setAway] = useState<string[]>([]);
  const [chat, setChat] = useState<ChatLine[]>([]);
  const [names, setNames] = useState<ReadonlyMap<string, string>>(new Map());
  const [removed, setRemoved] = useState<string[]>([]);
  const [changingCode, setChangingCode] = useState(false);
  // Who holds the controls now. Not `room.hostId`: that is the owner, and the
  // controls move when the owner is gone.
  const [host, setHost] = useState<string | null>(null);
  const [connection, setConnection] = useState<ConnectionStatus>('connecting');
  const [clock, setClock] = useState<{ offsetMs: number; rttMs: number } | null>(null);
  const [drift, setDrift] = useState<{ driftMs: number; action: Action } | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [needsGesture, setNeedsGesture] = useState(false);

  const audio = useRef<HTMLAudioElement | null>(null);
  const sync = useRef<RoomSync | null>(null);
  const directory = useRef<Names | null>(null);

  const roomId = params.id;
  const signedIn = session.status === 'signed-in';

  /** A playback ticket per track, fetched when the room asks for one.
   *  Playlist URLs expire (ADR-0017), so the room carries a track id and
   *  never a URL — a room that outlives six hours would otherwise hand
   *  latecomers a dead link. */
  const resolveTrack = useCallback(
    async (trackId: string) => {
      const res = await authedFetch(`/tracks/${trackId}/playback`);
      if (!res.ok) throw new Error('no playback ticket');
      const { playlistUrl } = (await res.json()) as { playlistUrl: string };
      return playlistUrl;
    },
    [authedFetch]
  );

  // The catalogue, so the host has something to put on.
  useEffect(() => {
    void fetch('/api/v1/tracks?limit=50')
      .then((res) => (res.ok ? res.json() : { items: [] }))
      .then((page: { items: Track[] }) => setTracks(page.items))
      .catch(() => setTracks([]));
  }, []);

  useEffect(() => {
    if (!signedIn) return;
    let cancelled = false;
    const code = search.get('code');

    // Joining is also how a ticket is minted, so this is the function the
    // sync engine calls for every connection attempt and not just the first:
    // a ticket is good for 60 seconds, and a reconnect after a tunnel needs
    // a fresh one. A flat refusal — the room closed, the invite was rotated,
    // the host put this person out — tells the engine to stop trying.
    const ticket = async () => {
      const res = await authedFetch('/rooms/join', {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        // The code from the link may have been changed since. The id is for
        // coming back without it, which the server allows to those who were here.
        body: JSON.stringify(code === null ? { roomId } : { roomId, inviteCode: code }),
      });
      if (res.status === 403) {
        return { refused: ((await res.json()) as { title: string }).title };
      }
      if (res.status === 401 || res.status === 404) {
        return { refused: 'That room is closed, or its invite code has changed.' };
      }
      if (!res.ok) throw new Error(`join: ${res.status}`);
      const body = (await res.json()) as { room: Room; socketUrl: string; socketToken: string };
      if (!cancelled) setRoom(body.room);
      return { socketUrl: body.socketUrl, socketToken: body.socketToken };
    };

    // No separate first fetch: the engine asks for a ticket itself, on this
    // attempt and on every retry, and a refusal arrives as an error event
    // like any other. One code path for the first connection and the
    // hundredth is one code path to get wrong.
    const element = audio.current;
    const names = new Names(async (ids) => {
      const res = await authedFetch(`/users?ids=${ids.join(',')}`);
      if (!res.ok) throw new Error(`names: ${res.status}`);
      return ((await res.json()) as { items: Person[] }).items;
    }, setNames);
    directory.current = names;
    if (element !== null) {
      const engine = new RoomSync({
        ticket,
        audio: element,
        resolveTrack,
        on: (event) => {
          switch (event.type) {
            case 'state':
              // Whatever was refused is over once something is accepted.
              setError(null);
              return setRoomState(event.state);
            case 'members':
              setHost(event.host ?? null);
              setAway(event.away);
              names.members(event.members);
              return setMembers(event.members);
            case 'chat':
              names.mentioned(
                event.lines.flatMap((l) => (l.status === 'sent' ? [l.author] : []))
              );
              return setChat(event.lines);
            case 'clock':
              // The engine's offset is from this page's own stopwatch, which
              // starts at zero, so it is a date. What a person can read is how
              // far this device's clock is from the server's.
              return setClock({
                offsetMs: event.offsetMs - (Date.now() - performance.now()),
                rttMs: event.rttMs,
              });
            case 'drift':
              return setDrift({ driftMs: event.driftMs, action: event.action });
            case 'status':
              // A connection that came back clears whatever the loss of the
              // last one put on screen. Leaving a stale "retrying…" under a
              // working room is how people reload a page that was fine.
              if (event.status === 'open') setError(null);
              return setConnection(event.status);
            case 'error':
              return setError(event.detail || event.code);
          }
        },
      });
      sync.current = engine;
      engine.connect();
    }

    return () => {
      cancelled = true;
      names.close();
      sync.current?.close();
      sync.current = null;
    };
  }, [roomId, signedIn, search, authedFetch, resolveTrack]);

  // The browser will not start audio without a gesture, and a room's first
  // track usually starts because somebody else pressed play. So watch for
  // the refusal and offer a button, rather than looking broken.
  useEffect(() => {
    const element = audio.current;
    if (element === null) return;
    const check = () => {
      if (roomState?.status === 'playing' && element.paused) setNeedsGesture(true);
      if (!element.paused) setNeedsGesture(false);
    };
    const id = setInterval(check, 1000);
    return () => clearInterval(id);
  }, [roomState]);

  // The owner, which is not always who holds the controls: see `host` above.
  const owner = room !== null && signedIn && room.hostId === session.user.id;
  const door = `/rooms/${roomId}/removed`;

  const readRemoved = useCallback(async () => {
    const res = await authedFetch(door);
    if (!res.ok) return;
    const { userIds } = (await res.json()) as { userIds: string[] };
    directory.current?.mentioned(userIds);
    setRemoved(userIds);
  }, [authedFetch, door]);

  useEffect(() => {
    if (owner) void readRemoved();
  }, [owner, readRemoved]);

  const showTheDoor = async (method: 'PUT' | 'DELETE', person: string) => {
    const res = await authedFetch(`${door}/${person}`, { method }).catch(() => null);
    if (res === null || !res.ok) setError('That did not work. Try again.');
    await readRemoved().catch(() => {});
  };

  const changeCode = async () => {
    setChangingCode(true);
    const res = await authedFetch(`/rooms/${roomId}/invite-code`, { method: 'POST' }).catch(
      () => null
    );
    if (res?.ok) setRoom((await res.json()) as Room);
    else setError('The code was not changed. Try again.');
    setChangingCode(false);
  };

  const you = session.status === 'signed-in' ? session.user.id : '';
  // The member list and the chat together, so that a name shared between
  // somebody here and somebody who only wrote is told apart in both.
  const called = useMemo(
    () =>
      labels(
        [...members, ...removed, ...chat.flatMap((l) => (l.status === 'sent' ? [l.author] : []))],
        names,
        you
      ),
    [members, removed, chat, names, you]
  );

  const mayControl =
    room !== null &&
    session.status === 'signed-in' &&
    (room.queuePermission === 'open' || (host ?? room.hostId) === session.user.id);

  const playing = roomState?.status === 'playing';
  const nowTrack = [...tracks, other].find((t) => t?.id === roomState?.trackId);

  // Older than the fifty newest, or newer than this page. Whose music it is has
  // to be there to see all the same.
  const unknown = nowTrack === undefined ? roomState?.trackId : undefined;
  useEffect(() => {
    if (unknown === undefined) return;
    void fetch(`/api/v1/tracks/${unknown}`)
      .then(async (res) => res.ok && setOther((await res.json()) as Track))
      .catch(() => {});
  }, [unknown]);

  return (
    <main className="min-h-dvh bg-base px-4 py-12 text-primary">
      <div className="mx-auto w-full max-w-2xl">
        <header className="mb-8 flex items-end justify-between gap-4">
          <div>
            <h1 className="text-[22px] font-semibold tracking-tight">
              {room?.name ?? 'Room'}
            </h1>
            <p className="mt-1 text-[11.5px] text-muted">
              {room === null
                ? 'Joining…'
                : room.queuePermission === 'open'
                  ? 'Anyone here can control playback.'
                  : 'The host controls playback.'}
            </p>
          </div>
          <Link href="/rooms">
            <Button variant="quiet">Leave</Button>
          </Link>
        </header>

        {error !== null && (
          <p role="alert" data-testid="room-error" className="mb-4 text-[11.5px] text-error">
            {error}
          </p>
        )}

        <Panel
          title="Now playing"
          aside={
            connection === 'open' ? (
              playing ? (
                <StatusChip tone="live">
                  <span data-testid="connection">in sync</span>
                </StatusChip>
              ) : (
                <StatusChip tone="neutral">
                  <span data-testid="connection">paused</span>
                </StatusChip>
              )
            ) : (
              <StatusChip tone="warn">
                <span data-testid="connection">{connection}</span>
              </StatusChip>
            )
          }
        >
          <div className="p-4">
            <p className="text-[12.5px]" data-testid="room-track">
              {nowTrack?.title ?? (roomState?.trackId === undefined ? 'Nothing yet' : 'Loading…')}
            </p>
            <p className="mt-0.5 text-[11px] text-muted">
              {nowTrack?.artists.map((a) => a.name).join(', ') ?? ''}
            </p>
            <RightsLine of={nowTrack?.rights} />

            {needsGesture && (
              <div className="mt-3">
                <Button
                  variant="accent"
                  size="sm"
                  onClick={() => void audio.current?.play().then(() => setNeedsGesture(false))}
                >
                  Join playback
                </Button>
                <span className="ml-2 text-[11px] text-muted">
                  Your browser needs one click before it will make a sound.
                </span>
              </div>
            )}

            <audio ref={audio} data-testid="room-audio" className="mt-3 w-full" controls={false} />

            <div className="mt-4 flex items-center gap-2">
              <Button
                variant="accent"
                size="sm"
                disabled={!mayControl || roomState?.trackId === undefined}
                onClick={() => (playing ? sync.current?.pause() : sync.current?.play())}
              >
                {playing ? 'Pause' : 'Play'}
              </Button>
              <Button
                variant="ghost"
                size="sm"
                disabled={!mayControl || roomState?.trackId === undefined}
                onClick={() => sync.current?.seek(0)}
              >
                Restart
              </Button>
              {!mayControl && <span className="text-[11px] text-muted">Only the host can.</span>}
            </div>
          </div>
        </Panel>

        {/* The numbers that say whether the feature works. */}
        <div className="mt-6 grid gap-6 sm:grid-cols-2">
          <Panel title="Sync">
            <dl className="grid grid-cols-2 gap-x-4 gap-y-2 p-4 font-mono text-[11px]">
              <dt className="text-muted">clock offset</dt>
              <dd data-testid="offset">{clock === null ? '—' : `${clock.offsetMs.toFixed(1)} ms`}</dd>
              <dt className="text-muted">round trip</dt>
              <dd>{clock === null ? '—' : `${clock.rttMs.toFixed(1)} ms`}</dd>
              <dt className="text-muted">drift</dt>
              <dd data-testid="drift">
                {drift === null ? '—' : `${drift.driftMs.toFixed(0)} ms`}
              </dd>
              <dt className="text-muted">correcting</dt>
              <dd>{drift?.action ?? '—'}</dd>
              <dt className="text-muted">room position</dt>
              <dd data-testid="room-position">
                {roomState === null || sync.current === null
                  ? '—'
                  : mmss(targetPositionMs(roomState, sync.current.serverNowMs))}
              </dd>
              <dt className="text-muted">version</dt>
              <dd>{roomState?.version ?? '—'}</dd>
            </dl>
          </Panel>

          <Panel title="Here now" aside={<Label>{members.length}</Label>}>
            <ul className="p-4 font-mono text-[11px]">
              {members.map((m) => (
                <li
                  key={m}
                  data-testid="member"
                  data-away={away.includes(m)}
                  className="flex items-baseline text-muted"
                >
                  <bdi data-testid="member-name" className="truncate">
                    {called.get(m)}
                  </bdi>
                  {m === host && <span className="ml-2 text-accent">host</span>}
                  {away.includes(m) && <span className="ml-2 text-warn">reconnecting</span>}
                  {owner && m !== you && (
                    <button
                      type="button"
                      className="ml-auto pl-3 underline"
                      aria-label={`Remove ${called.get(m)} from the room`}
                      onClick={() => void showTheDoor('PUT', m)}
                    >
                      Remove
                    </button>
                  )}
                </li>
              ))}
            </ul>
            {removed.length > 0 && (
              <div className="border-t border-hair p-4">
                <Label>Removed</Label>
                <ul className="mt-2 font-mono text-[11px]">
                  {removed.map((m) => (
                    <li key={m} data-testid="removed" className="flex items-baseline text-muted">
                      <bdi className="truncate">{called.get(m)}</bdi>
                      <button
                        type="button"
                        className="ml-auto pl-3 underline"
                        aria-label={`Let ${called.get(m)} back in`}
                        onClick={() => void showTheDoor('DELETE', m)}
                      >
                        Let back in
                      </button>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </Panel>
        </div>

        <div className="mt-6">
          <Chat
            lines={chat}
            called={called}
            say={(body, again) => sync.current?.say(body, again)}
            mayRemove={(author) => connection === 'open' && (owner || author === you)}
            unsay={(id) => sync.current?.unsay(id)}
          />
        </div>

        {room?.inviteCode !== undefined && (
          <div className="mt-6">
            <Panel title="Invite">
              <div className="p-4">
                <p className="text-[11.5px] text-muted">
                  Anyone with this can come in. It does not expire. Changing it keeps out
                  whoever has the old one, and nobody who is here now.
                </p>
                <code
                  data-testid="invite-code"
                  className="mt-2 block rounded-sm border border-hair bg-base p-2 font-mono text-[11px] break-all"
                >
                  {room.inviteCode}
                </code>
                <div className="mt-3">
                  <Button
                    variant="ghost"
                    size="sm"
                    disabled={changingCode}
                    onClick={() => void changeCode()}
                  >
                    Change the code
                  </Button>
                </div>
              </div>
            </Panel>
          </div>
        )}

        {mayControl && (
          <div className="mt-6">
            <Panel title="Put something on">
              <ul>
                {tracks.map((track) => (
                  <li
                    key={track.id}
                    className="flex items-center gap-3 border-t border-hair px-4 py-3 first:border-t-0"
                  >
                    <Button
                      variant="ghost"
                      size="sm"
                      aria-label={`Load ${track.title}`}
                      onClick={() => sync.current?.load(track.id)}
                    >
                      Load
                    </Button>
                    <span className="min-w-0 flex-1 truncate text-[12px]">{track.title}</span>
                    <span className="font-mono text-[11px] text-muted">
                      {mmss(track.durationMs)}
                    </span>
                  </li>
                ))}
              </ul>
            </Panel>
          </div>
        )}
      </div>
    </main>
  );
}
