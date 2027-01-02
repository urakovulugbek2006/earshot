/**
 * Which queries are slow, over the database that ops/load/full.sql fills.
 *
 * Asks the BFF for everything that can be read, as the one who has the most of
 * it and as others, deep into the lists as well as at their top, and then asks
 * Postgres what it took. Not how long the answer took: on one machine that says
 * more about the machine.
 *
 * Usage: the stack up over that database, and in it
 *   create extension pg_stat_statements
 * which needs shared_preload_libraries. ACCESS_TOKEN_SECRET and DATABASE_URL.
 */
import { createRequire } from 'node:module';

import { makeAccessTokenMinter } from '../../services/identity/src/adapters/jwt.ts';
import type { UserId } from '../../services/identity/src/ports.ts';

const { Client } = createRequire(new URL('../../services/identity/package.json', import.meta.url))('pg');
const BFF = process.env.BFF_URL ?? 'http://127.0.0.1:4000';
const ROUNDS = Number(process.env.ROUNDS ?? 40);

const id = (kind: number, n: number) =>
  `${kind.toString(16).padStart(8, '0')}-0000-4000-8000-${n.toString(16).padStart(12, '0')}`;
const some = (most: number) => Math.floor(Math.random() * most);

const db = new Client({ connectionString: process.env.DATABASE_URL });
await db.connect();
await db.query('select pg_stat_statements_reset()');

const { mint } = makeAccessTokenMinter(process.env.ACCESS_TOKEN_SECRET ?? '');
const wrong = new Map<string, number>();
async function ask(path: string, user: string, method = 'GET', body?: object): Promise<any> {
  const { token } = await mint(user as UserId, new Date());
  const res = await fetch(`${BFF}/api/v1${path}`, {
    method,
    headers: { authorization: `Bearer ${token}`, ...(body && { 'content-type': 'application/json' }) },
    ...(body && { body: JSON.stringify(body) }),
  });
  if (!res.ok) wrong.set(`${res.status} ${method} ${path.replace(/[0-9a-f-]{36}/g, '{id}').split('?')[0]}`, 1);
  return res.ok && res.status !== 204 ? res.json() : null;
}
/** As many pages of a list as somebody would press "Show more" for. */
async function pages(path: string, user: string, most = 8) {
  let cursor: string | null = null;
  for (let i = 0; i < most; i++) {
    const page = await ask(`${path}${path.includes('?') ? '&' : '?'}limit=100${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`, user);
    cursor = page?.nextCursor ?? null;
    if (cursor === null) return;
  }
}

async function somebody(n: number) {
  const user = id(9, n);
  // The first of everything has the most, and the last next to nothing.
  const [artist, genre, track] = [n === 0 ? 0 : some(10_000), n === 0 ? 0 : some(1000), some(100_000)];
  await pages('/tracks', user, 3);
  await pages(`/tracks?genre=${id(4, genre)}`, user, 3);
  await pages(`/tracks?genre=${id(4, 900 + some(100))}`, user, 2);
  await pages(`/artists/${id(1, artist)}/tracks`, user, 3);
  for (const path of [
    '/genres', '/me', '/queue', '/playback/state', '/me/recently-played?limit=100',
    `/artists/${id(1, artist)}`, `/artists/${id(1, artist)}/albums`, `/albums/${id(2, n === 0 ? 1 : some(8000))}`,
    `/tracks/${id(3, track)}`, `/tracks/${id(3, track)}/playback`, `/playlists/${id(6, n === 0 ? 0 : 3 * some(50_000))}`,
  ]) await ask(path, user);
  for (const path of ['/me/likes', '/me/following', '/me/playlists', '/me/uploads'])
    await pages(path, user, n === 0 ? 40 : 2);

  // What is done while listening, and what is done to a whole list.
  await ask(`/tracks/${id(3, track)}/like`, user, 'PUT');
  await ask(`/artists/${id(1, artist)}/follow`, user, 'PUT');
  const own = (await ask('/me/playlists?limit=1', user))?.items[0]?.id;
  const added = await ask(`/playlists/${own}/items`, user, 'POST', { trackId: id(3, track) });
  if (added !== null) await ask(`/playlists/${own}/items/${added.id}`, user, 'DELETE');
  const trackIds = Array.from({ length: n === 0 ? 500 : 20 }, () => id(3, some(100_000)));
  const queue = await ask('/queue', user, 'PUT', { trackIds });
  await ask('/queue', user, 'PATCH', { shuffled: true });
  const at = { itemId: queue?.items[0]?.id, deviceId: id(12, n), isPlaying: true };
  await ask('/playback/state', user, 'PUT', { ...at, positionMs: 0, take: true });
  await ask('/playback/state', user, 'PUT', { ...at, positionMs: 10_000 });
}

for (let i = 0; i < ROUNDS; i++) await somebody(i === 0 ? 0 : 1 + some(49_999));

// Where moderators review, which is a page and not behind the BFF.
if (process.env.REVIEW_URL !== undefined) {
  const { origin, username, password } = new URL(process.env.REVIEW_URL);
  const res = await fetch(origin, { headers: { authorization: `Basic ${btoa(`${username}:${password}`)}` } });
  if (!res.ok) wrong.set(`${res.status} the page for reviewing`, 1);
}

const { rows } = await db.query(
  `select calls::int, round(mean_exec_time::numeric, 1)::float as mean, round(max_exec_time::numeric, 1)::float as max,
          (shared_blks_hit + shared_blks_read) / calls as blocks, left(regexp_replace(query, '\\s+', ' ', 'g'), 150) as query
     from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = current_database() and query !~* 'pg_stat_statements|outbox' order by max_exec_time desc limit 18`
);
console.table(rows);
if (wrong.size > 0) console.log('not answered:', [...wrong.keys()]);
await db.end();
