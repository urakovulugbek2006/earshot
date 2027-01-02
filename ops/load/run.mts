/**
 * Many people at once, against a stack that is already running.
 *
 *   NODE_NO_WARNINGS=1 node --experimental-strip-types ops/load/run.mts streams rooms ladder search pages catalogue
 *
 * Not k6, which docs/00 had in mind: whether a room is together can only be
 * told by whoever works out where they should be, and that is the page's own
 * RoomSync. It is the same file here, with an audio element that is a stopwatch.
 *
 * Every person comes from an address of their own, which the BFF believes
 * because of TRUST_PROXY=loopback. Otherwise this would measure its limits.
 */
import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { cpus } from 'node:os';
import { performance } from 'node:perf_hooks';
import { setTimeout as sleep } from 'node:timers/promises';

import { RoomSync, type RoomState } from '../../apps/web/app/lib/room-sync.ts';

const BFF = process.env['BFF_URL'] ?? 'http://127.0.0.1:4000';
const WEB = process.env['WEB_URL'] ?? 'http://127.0.0.1:3000';
const SECONDS = Number(process.env['SECONDS_EACH'] ?? 40);
const now = () => performance.now();

/* ── who they are ─────────────────────────────────────────────────────── */

type Person = { token: string; from: string };
let born = 0;
const addressOf = (n: number) => `10.${(n >> 16) & 255}.${(n >> 8) & 255}.${n & 255}`;

async function api(p: Person | null, path: string, body?: object) {
  const res = await fetch(`${BFF}/api/v1${path}`, {
    method: body === undefined ? 'GET' : 'POST',
    headers: {
      'x-forwarded-for': p?.from ?? addressOf(++born),
      ...(p?.token ? { authorization: `Bearer ${p.token}` } : {}),
      ...(body === undefined ? {} : { 'content-type': 'application/json' }),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const text = await res.text();
  if (!res.ok) throw new Error(`${path.split('?')[0]}: ${res.status}`);
  return JSON.parse(text);
}

const people: Person[] = [];
async function crowd(size: number): Promise<Person[]> {
  const began = now();
  const missing = size - people.length;
  const stamp = Date.now();
  const arrive = async () => {
    while (people.length + waiting < size) {
      waiting++;
      const from = addressOf(++born);
      const { accessToken } = await api({ token: '', from }, '/auth/register', {
        email: `load-${stamp}-${born}@example.com`,
        password: 'correct horse battery',
      });
      waiting--;
      people.push({ token: accessToken, from });
    }
  };
  let waiting = 0;
  await Promise.all(Array.from({ length: 16 }, arrive));
  if (missing > 0) say('accounts made', `${missing}, ${Math.round(missing / ((now() - began) / 1000))} a second`);
  return people.slice(0, size);
}

/* ── what is written down ─────────────────────────────────────────────── */

const say = (what: string, is: string) => console.log(`  ${what.padEnd(44)} ${is}`);
function spread(ms: number[]): string {
  const s = ms.toSorted((a, b) => a - b);
  const at = (q: number) => (s[Math.min(s.length - 1, Math.floor(q * s.length))] ?? NaN).toFixed(0);
  return `p50 ${at(0.5)}  p95 ${at(0.95)}  p99 ${at(0.99)}  worst ${at(1)} ms  (${s.length})`;
}

/** Seconds of processor each program of the stack has had so far. */
function cpu(): Map<string, number> {
  const names = /(catalogd|mediad|sociald|playbackd|analyticsd|identity\/src|bff\/src|next-server|round-robin|load\/run|postgres|redis-server|meilisearch|clickhouse)/;
  const spent = new Map<string, number>();
  for (const line of execFileSync('ps', ['-eo', 'pid=,args='], { encoding: 'utf8' }).split('\n')) {
    const [, pid, args] = /^\s*(\d+)\s+(.*)/.exec(line) ?? [];
    const name = args && names.exec(args)?.[1];
    if (!name) continue;
    try {
      const stat = readFileSync(`/proc/${pid}/stat`, 'utf8').split(') ')[1]!.split(' ');
      spent.set(name, (spent.get(name) ?? 0) + (Number(stat[11]) + Number(stat[12])) / 100);
    } catch {
      /* Gone since. */
    }
  }
  return spent;
}
async function measured(title: string, work: () => Promise<void>) {
  console.log(`\n${title}`);
  const [before, began] = [cpu(), now()];
  await work();
  const took = (now() - began) / 1000;
  const busy = [...cpu()]
    .map(([name, s]) => [name, (s - (before.get(name) ?? 0)) / took] as const)
    .filter(([, cores]) => cores > 0.03)
    .toSorted((a, b) => b[1] - a[1]);
  say('cores in use, on average', busy.map(([n, c]) => `${n} ${c.toFixed(2)}`).join(', '));
}

/* ── streams ──────────────────────────────────────────────────────────── */

async function longTrack(): Promise<{ id: string; durationMs: number }> {
  const { items } = await api(null, '/tracks?limit=100');
  const long = items.find((t: { durationMs: number }) => t.durationMs >= 200_000);
  if (!long) throw new Error('needs a published track of 200 s or more: docs/10 tells how');
  return long;
}

/** Listens as hls.js does: some ahead, and then one at a time. */
async function listen(p: Person, track: string, until: number, out: { ms: number[]; late: number; bytes: number; startMs: number[]; failed: number }) {
  const began = now();
  const ticket = await api(p, `/tracks/${track}/playback`);
  const lines = async (url: string) => (await (await fetch(url)).text()).split('\n').filter((l) => l !== '');
  const media: string = ticket.playlistUrl;
  const list = await lines(media);
  let starts = 0;
  let playing = 0;
  for (const [i, line] of list.entries()) {
    if (line.startsWith('#')) continue;
    const length = Number(/#EXTINF:([\d.]+)/.exec(list[i - 1]!)?.[1] ?? 4) * 1000;
    // Twelve seconds ahead and no more.
    if (playing > 0) await sleep(Math.max(0, playing + starts - 12_000 - now()));
    if (now() > until) return;
    const asked = now();
    const res = await fetch(new URL(line, media));
    const got = (await res.arrayBuffer()).byteLength;
    if (!res.ok) out.failed++;
    out.ms.push(now() - asked);
    out.bytes += got;
    if (playing === 0) {
      playing = now();
      out.startMs.push(playing - began);
    } else if (now() > playing + starts) {
      out.late++;
      playing = now() - starts;
    }
    starts += length;
  }
}

async function streams(size = 500) {
  const all = await crowd(size);
  const track = await longTrack();
  await measured(`${size} people listening for ${SECONDS} s`, async () => {
    const out = { ms: [] as number[], late: 0, bytes: 0, startMs: [] as number[], failed: 0 };
    const began = now();
    // Pressed play within ten seconds of each other, which is a crowd already.
    const ended = await Promise.allSettled(
      all.map(async (p, i) => {
        await sleep((i / size) * 10_000);
        await listen(p, track.id, began + SECONDS * 1000, out);
      })
    );
    const lost = ended.filter((e) => e.status === 'rejected');
    say('from pressing play to the first segment', spread(out.startMs));
    say('a segment', spread(out.ms));
    say('segments that came too late to be heard', `${out.late} of ${out.ms.length}`);
    say('refused or broken', `${out.failed + lost.length} ${lost[0]?.reason ?? ''}`);
    say('sent', `${((out.bytes * 8) / 1e6 / ((now() - began) / 1000)).toFixed(0)} Mbit/s`);
  });
}

/* ── rooms ────────────────────────────────────────────────────────────── */

/** An audio element that is never late by itself, so whatever is left is ours. */
class Stopwatch extends EventTarget {
  paused = true;
  readyState = 4;
  playbackRateIs = 1;
  at = 0;
  since = 0;
  get currentTime() {
    return this.paused ? this.at : this.at + ((now() - this.since) / 1000) * this.playbackRateIs;
  }
  set currentTime(s: number) {
    this.at = s;
    this.since = now();
  }
  get playbackRate() {
    return this.playbackRateIs;
  }
  set playbackRate(r: number) {
    this.currentTime = this.currentTime;
    this.playbackRateIs = r;
  }
  set src(_: string) {
    this.currentTime = 0;
    queueMicrotask(() => this.dispatchEvent(new Event('canplay')));
  }
  async play() {
    this.currentTime = this.currentTime;
    this.paused = false;
  }
  pause() {
    this.currentTime = this.currentTime;
    this.paused = true;
  }
}

async function rooms(count = 50, each = 10) {
  const all = await crowd(count * each);
  const track = await longTrack();
  await measured(`${count} rooms of ${each} for ${SECONDS} s, each moved about every 5 s`, async () => {
    const heard: number[] = [];
    const apart: number[] = [];
    let errors = 0;
    let broke = 0;
    const open = await Promise.all(
      Array.from({ length: count }, async (_, r) => {
        const members = all.slice(r * each, (r + 1) * each);
        const room = await api(members[0]!, '/rooms', { name: `load ${r}` });
        let asked = { version: Infinity, at: 0 };
        let version = 0;
        const seats = members.map((p) => {
          const audio = new Stopwatch();
          const sync = new RoomSync({
            audio: audio as unknown as HTMLAudioElement,
            resolveTrack: async () => '',
            ticket: () => api(p, '/rooms/join', { roomId: room.id, inviteCode: room.inviteCode }),
            on: (e) => {
              if (e.type === 'error') errors++;
              if (e.type === 'status' && e.status === 'reconnecting') broke++;
              if (e.type === 'state') {
                const s: RoomState = e.state;
                if (s.version > version) version = s.version;
                if (s.version >= asked.version) heard.push(now() - asked.at);
              }
            },
          });
          sync.connect();
          return { audio, sync };
        });
        const host = seats[0]!.sync;
        const tell = (command: () => void) => {
          asked = { version: version + 1, at: now() };
          command();
        };
        return { seats, host, tell };
      })
    );
    // Eight samples of the clock, 200 ms apart, and some for getting in.
    await sleep(4000);
    for (const r of open) r.tell(() => r.host.load(track.id));
    await sleep(500);
    for (const r of open) r.tell(() => r.host.play());
    // The start is in the future, so that everybody can have loaded.
    await sleep(3000);
    const until = now() + SECONDS * 1000;
    const quietUntil = open.map(() => 0);
    for (let t = 0; now() < until; t++) {
      open.forEach((r, i) => {
        // Not all at the same moment, and a room is looked at once it has
        // had the time to start again.
        if (t % 20 === i % 20) {
          r.tell(() => r.host.seek(10_000 + ((t * 977) % 100_000)));
          quietUntil[i] = now() + 2500;
        } else if (now() > quietUntil[i]!) {
          const where = r.seats.filter((s) => !s.audio.paused).map((s) => s.audio.currentTime * 1000);
          if (where.length === each) apart.push(Math.max(...where) - Math.min(...where));
          else errors++;
        }
      });
      await sleep(250);
    }
    for (const r of open) for (const s of r.seats) s.sync.close();
    say('from the host to everybody', spread(heard));
    say('the two furthest apart in a room', spread(apart));
    say('errors, connections that broke', `${errors}, ${broke}`);
  });
}

/* ── requests, as many as there are and not as many as are answered ──── */

async function atRate(perSecond: number, seconds: number, ask: (i: number) => Promise<unknown>) {
  const ms: number[] = [];
  const failed = new Map<string, number>();
  const began = now();
  const flying: Promise<void>[] = [];
  for (let i = 0; i < perSecond * seconds; i++) {
    const due = began + (i / perSecond) * 1000;
    if (due > now()) await sleep(due - now());
    flying.push(
      ask(i).then(
        // From when it was due. Otherwise a server that stops answering also
        // stops being asked, and looks fast.
        () => void ms.push(now() - due),
        (e) => void failed.set(String(e.message), (failed.get(String(e.message)) ?? 0) + 1)
      )
    );
  }
  await Promise.all(flying);
  say(`${perSecond} a second`, `${spread(ms)}${failed.size ? `  failed: ${JSON.stringify([...failed])}` : ''}`);
}

const WORDS = ['qur', 'qurultoy', 'uzoq', 'kecha', 'yulduzlar', 'yuldz', 'shabada', 'bobur', 'yozgi tun', 'zzzz'];
const RATES = [50, 100, 200, 400];

async function search() {
  const all = await crowd(200);
  for (const rate of RATES) {
    await measured('searching, signed in', () =>
      atRate(rate, 8, (i) => api(all[i % all.length]!, `/search?q=${encodeURIComponent(WORDS[i % WORDS.length]!)}`))
    );
  }
}

async function pages() {
  for (const rate of RATES) {
    await measured('the page itself', () =>
      atRate(rate, 8, async () => {
        const res = await fetch(`${WEB}/listen`);
        await res.arrayBuffer();
        if (!res.ok) throw new Error(String(res.status));
      })
    );
  }
}

async function catalogue() {
  const all = await crowd(200);
  for (const rate of RATES) {
    await measured('the catalogue, signed in', () =>
      atRate(rate, 8, (i) => api(all[i % all.length]!, '/tracks?limit=20'))
    );
  }
}

const parts: Record<string, () => Promise<void>> = {
  streams: () => streams(),
  rooms: () => rooms(),
  /** One room, more and more of them in it: where does it come apart? */
  ladder: async () => {
    for (const size of [10, 40, 100, 250, 500]) await rooms(1, size);
  },
  search,
  pages,
  catalogue,
};
console.log(`${cpus().length} cores, ${cpus()[0]?.model.trim()}, and this program is on them too`);
for (const name of process.argv.slice(2)) {
  const part = parts[name];
  if (!part) throw new Error(`no such part: ${name}. There are ${Object.keys(parts).join(', ')}`);
  await part();
}
process.exit(0);
