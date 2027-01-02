/**
 * Every migration in the repository, applied to one empty database, with the
 * constraints then poked to see whether they actually bite.
 *
 * "It applied" is not the interesting claim — `create table` almost always
 * succeeds. The interesting claim is that the rules in
 * docs/15-logical-model.md are enforced by the database rather than hoped for
 * in the code, and the only way to know that is to try to break each one.
 *
 * Runs on PGlite by default (no server, ~2 s). Point DATABASE_URL at a real
 * server and the identical suite runs there — which is what makes the fast
 * path trustworthy.
 */
import { PGlite } from '@electric-sql/pglite';
import assert from 'node:assert/strict';
import { readdirSync, existsSync } from 'node:fs';
import { after, before, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { join } from 'node:path';
import pg from 'pg';

import { migrate } from '../src/migrate.ts';
import type { Sql } from '../src/sql.ts';

const ROOT = fileURLToPath(new URL('../../..', import.meta.url));
const SERVICES = join(ROOT, 'services');
const url = process.env['DATABASE_URL'];

let sql: Sql;
let close: () => Promise<void>;

before(async () => {
  if (url) {
    const client = new pg.Client({ connectionString: url });
    await client.connect();
    sql = client as unknown as Sql;
    close = () => client.end();
  } else {
    const db = new PGlite();
    sql = db as unknown as Sql;
    close = () => db.close();
  }

  const services = readdirSync(SERVICES)
    .filter((s) => existsSync(join(SERVICES, s, 'migrations')))
    .sort();
  assert.ok(services.length >= 4, 'expected migrations for at least four services');

  for (const service of services) {
    await migrate(sql, join(SERVICES, service, 'migrations'), () => {}, service);
  }

  // Everything after the migrations happens inside one transaction that is
  // rolled back at the end. Against a real server this suite shares a
  // database with development, and a test suite that leaves rows behind is a
  // test suite people stop running.
  await sql.query('begin');
});

after(async () => {
  await sql.query('rollback');
  await close();
});

/**
 * Asserts the statement is refused, and refused for the right reason.
 *
 * The savepoint is not decoration. In Postgres a failed statement poisons the
 * whole transaction -- every later one returns "current transaction is
 * aborted" -- so a suite that expects failures inside a transaction has to
 * roll each one back to a savepoint or it only ever gets one assertion deep.
 */
let sp = 0;
async function refuses(stmt: string, params: unknown[], why: RegExp) {
  const name = `sp_${++sp}`;
  await sql.query(`savepoint ${name}`);
  await assert.rejects(
    () => sql.query(stmt, params),
    (err: Error) => {
      assert.match(err.message, why, `refused, but not for the expected reason: ${err.message}`);
      return true;
    },
    `expected the database to refuse: ${stmt.trim().split('\n')[0]}`
  );
  await sql.query(`rollback to savepoint ${name}`);
}

const id = () => crypto.randomUUID();

/* ── catalog ──────────────────────────────────────────────────────────── */

describe('catalog schema', () => {
  let artist: string, album: string;

  before(async () => {
    const a = await sql.query<{ id: string }>(
      `insert into catalog.artists (name, source) values ('Nazira', 'upload') returning id`
    );
    artist = a.rows[0]!.id;
    const b = await sql.query<{ id: string }>(
      `insert into catalog.albums (artist_id, title) values ($1, 'Qurultoy') returning id`,
      [artist]
    );
    album = b.rows[0]!.id;
  });

  it('allows two tracks with the same title on one album', async () => {
    // Real albums contain two tracks called "Intro". This is the positive
    // test that proves we did not over-constrain while adding the others.
    await sql.query(
      `insert into catalog.tracks (album_id, title, position) values ($1, 'Intro', 1), ($1, 'Intro', 2)`,
      [album]
    );
    const { rows } = await sql.query<{ n: number }>(
      `select count(*)::int as n from catalog.tracks where album_id = $1 and title = 'Intro'`,
      [album]
    );
    assert.equal(rows[0]!.n, 2);
  });

  it('refuses two tracks at the same position on one album', async () => {
    await refuses(
      `insert into catalog.tracks (album_id, title, position) values ($1, 'Clash', 1)`,
      [album],
      /tracks_album_position_uq|duplicate key/i
    );
  });

  it('refuses a zero-length track', async () => {
    await refuses(
      `insert into catalog.tracks (album_id, title, position, duration_ms) values ($1, 'Empty', 90, 0)`,
      [album],
      /duration_ms|check constraint/i
    );
  });

  it('allows exactly one primary artist per track, and any number of features', async () => {
    const { rows } = await sql.query<{ id: string }>(
      `insert into catalog.tracks (album_id, title, position) values ($1, 'Duet', 10) returning id`,
      [album]
    );
    const track = rows[0]!.id;
    const other = (
      await sql.query<{ id: string }>(
        `insert into catalog.artists (name, source) values ('Sardor', 'upload') returning id`
      )
    ).rows[0]!.id;

    await sql.query(
      `insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'primary')`,
      [track, artist]
    );
    await sql.query(
      `insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'featured')`,
      [track, other]
    );

    const third = (
      await sql.query<{ id: string }>(
        `insert into catalog.artists (name, source) values ('Dilnoza', 'upload') returning id`
      )
    ).rows[0]!.id;
    await refuses(
      `insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'primary')`,
      [track, third],
      /track_one_primary_artist_uq|duplicate key/i
    );
  });

  it('refuses a rendition at a bitrate the ladder does not have', async () => {
    const track = (
      await sql.query<{ id: string }>(
        `insert into catalog.tracks (album_id, title, position) values ($1, 'Ladder', 20) returning id`,
        [album]
      )
    ).rows[0]!.id;
    await refuses(
      `insert into catalog.renditions (track_id, bitrate_kbps, playlist_key, duration_ms)
         values ($1, 192, 'k', 1000)`,
      [track],
      /bitrate_kbps|check constraint/i
    );
  });

  it('defaults renditions to four-second segments (ADR-0016)', async () => {
    const track = (
      await sql.query<{ id: string }>(
        `insert into catalog.tracks (album_id, title, position) values ($1, 'Segmented', 21) returning id`,
        [album]
      )
    ).rows[0]!.id;
    const { rows } = await sql.query<{ segment_seconds: number }>(
      `insert into catalog.renditions (track_id, bitrate_kbps, playlist_key, duration_ms)
         values ($1, 128, 'k', 240000) returning segment_seconds`,
      [track]
    );
    assert.equal(Number(rows[0]!.segment_seconds), 4);
  });

  it('refuses a failed upload with no reason given', async () => {
    await refuses(
      `insert into catalog.uploads (uploaded_by, original_key, status) values ($1, 'k', 'failed')`,
      [id()],
      /uploads_failure_has_reason|check constraint/i
    );
  });
});

/* ── playback ─────────────────────────────────────────────────────────── */

describe('playback schema', () => {
  it('accepts a queue owned by a user, and one owned by a room', async () => {
    await sql.query(`insert into playback.queues (user_id) values ($1)`, [id()]);
    await sql.query(`insert into playback.queues (room_id) values ($1)`, [id()]);
  });

  it('refuses a queue owned by both a user and a room', async () => {
    await refuses(
      `insert into playback.queues (user_id, room_id) values ($1, $2)`,
      [id(), id()],
      /queue_has_one_owner|check constraint/i
    );
  });

  it('refuses a queue owned by nobody', async () => {
    await refuses(
      `insert into playback.queues (user_id) values (null)`,
      [],
      /queue_has_one_owner|check constraint/i
    );
  });

  it('refuses two items at the same sort key in one queue', async () => {
    const q = (
      await sql.query<{ id: string }>(
        `insert into playback.queues (user_id) values ($1) returning id`,
        [id()]
      )
    ).rows[0]!.id;
    await sql.query(
      `insert into playback.queue_items (queue_id, track_id, sort_key, added_by) values ($1, $2, 'a0', $3)`,
      [q, id(), id()]
    );
    await refuses(
      `insert into playback.queue_items (queue_id, track_id, sort_key, added_by) values ($1, $2, 'a0', $3)`,
      [q, id(), id()],
      /queue_items_order_uq|duplicate key/i
    );
  });

  it('allows the same track twice in one queue', async () => {
    const q = (
      await sql.query<{ id: string }>(
        `insert into playback.queues (user_id) values ($1) returning id`,
        [id()]
      )
    ).rows[0]!.id;
    const track = id();
    await sql.query(
      `insert into playback.queue_items (queue_id, track_id, sort_key, added_by)
         values ($1, $2, 'a0', $3), ($1, $2, 'a1', $3)`,
      [q, track, id()]
    );
    const { rows } = await sql.query<{ n: number }>(
      `select count(*)::int as n from playback.queue_items where queue_id = $1`,
      [q]
    );
    assert.equal(rows[0]!.n, 2);
  });
});

/* ── social ───────────────────────────────────────────────────────────── */

describe('social schema', () => {
  it('refuses a second room with the same invite code', async () => {
    const code = 'abcdefghijklmnop';
    await sql.query(`insert into social.rooms (host_user_id, name, invite_code) values ($1, 'A', $2)`,
      [id(), code]);
    await refuses(
      `insert into social.rooms (host_user_id, name, invite_code) values ($1, 'B', $2)`,
      [id(), code],
      /rooms_invite_code_uq|duplicate key/i
    );
  });

  it('refuses a guessable short invite code', async () => {
    await refuses(
      `insert into social.rooms (host_user_id, name, invite_code) values ($1, 'C', 'abc')`,
      [id()],
      /invite_code|check constraint/i
    );
  });

  it('refuses an empty chat message', async () => {
    const room = (
      await sql.query<{ id: string }>(
        `insert into social.rooms (host_user_id, name, invite_code) values ($1, 'D', $2) returning id`,
        [id(), 'c'.repeat(20)]
      )
    ).rows[0]!.id;
    await refuses(
      `insert into social.chat_messages (room_id, author_user_id, body) values ($1, $2, '')`,
      [room, id()],
      /body|check constraint/i
    );
  });

  it('makes a second like on the same track a key collision, not a duplicate row', async () => {
    // Which is why the use case will write ON CONFLICT DO NOTHING rather than
    // check-then-insert: the index decides, so two taps cannot both land.
    const user = id(), track = id();
    await sql.query(`insert into social.track_likes (user_id, track_id) values ($1, $2)`, [user, track]);
    await refuses(
      `insert into social.track_likes (user_id, track_id) values ($1, $2)`,
      [user, track],
      /track_likes_pkey|duplicate key/i
    );
  });

  it('keeps the library free of foreign keys into the room tables (ADR-0018)', async () => {
    // The exit clause from ADR-0018 is only real while this holds. If someone
    // adds playlist.room_id with a reference, moving the library out stops
    // being a deployment change and becomes a data migration.
    const { rows } = await sql.query<{ n: number }>(
      `select count(*)::int as n
         from pg_constraint c
         join pg_class child  on child.oid  = c.conrelid
         join pg_class parent on parent.oid = c.confrelid
        where c.contype = 'f'
          and child.relname  in ('playlists', 'playlist_items', 'track_likes', 'artist_follows')
          and parent.relname in ('rooms', 'chat_messages')`
    );
    assert.equal(rows[0]!.n, 0, 'the library must not reference the room tables');
  });
});

/* ── identity ─────────────────────────────────────────────────────────── */

describe('identity schema, second migration', () => {
  let user: string;

  before(async () => {
    const { rows } = await sql.query<{ id: string }>(
      `insert into identity.users (email, password_hash) values ($1, 'x') returning id`,
      [`schema-${Date.now()}@example.com`]
    );
    user = rows[0]!.id;
  });

  it('refuses linking one provider account to two users', async () => {
    const subject = `google-${Date.now()}`;
    await sql.query(
      `insert into identity.oauth_identities (user_id, provider, provider_user_id)
         values ($1, 'google', $2)`,
      [user, subject]
    );
    const other = (
      await sql.query<{ id: string }>(
        `insert into identity.users (email, password_hash) values ($1, 'x') returning id`,
        [`other-${Date.now()}@example.com`]
      )
    ).rows[0]!.id;
    await refuses(
      `insert into identity.oauth_identities (user_id, provider, provider_user_id)
         values ($1, 'google', $2)`,
      [other, subject],
      /oauth_provider_subject_uq|duplicate key/i
    );
  });

  it('refuses an action token with a purpose nobody implemented', async () => {
    await refuses(
      `insert into identity.action_tokens (user_id, purpose, token_hash, expires_at)
         values ($1, 'delete_everything', 'h', now())`,
      [user],
      /purpose|check constraint/i
    );
  });
});

/* ── the rule the whole decomposition rests on ────────────────────────── */

describe('every foreign key', () => {
  // Postgres makes an index for what is referred to and none for what refers to
  // it. Nothing is wrong with a few rows. With many, each one deleted is looked
  // for in the whole of the other table: 1.3 s to replace a long queue (docs/17).
  it('can be followed back without reading the whole table', async () => {
    const { rows } = await sql.query<{ found: string }>(`
      select c.conrelid::regclass || '.' || a.attname as found
        from pg_constraint c
        join pg_attribute a on a.attrelid = c.conrelid and a.attnum = c.conkey[1]
       where c.contype = 'f'
         and not exists (select 1 from pg_index i
                          where i.indrelid = c.conrelid and i.indkey[0] = c.conkey[1] and i.indpred is null)`);
    assert.deepEqual(rows.map((r) => r.found), []);
  });
});

describe('ADR-0005', () => {
  it('has no foreign key crossing a schema boundary', async () => {
    const { rows } = await sql.query<{ child: string; parent: string }>(
      `select cn.nspname || '.' || child.relname  as child,
              pn.nspname || '.' || parent.relname as parent
         from pg_constraint c
         join pg_class child      on child.oid  = c.conrelid
         join pg_class parent     on parent.oid = c.confrelid
         join pg_namespace cn     on cn.oid     = child.relnamespace
         join pg_namespace pn     on pn.oid     = parent.relnamespace
        where c.contype = 'f'
          and cn.nspname in ('identity', 'catalog', 'playback', 'social')
          and cn.nspname <> pn.nspname`
    );
    assert.deepEqual(
      rows,
      [],
      'a foreign key crosses a service boundary, which ADR-0005 forbids and ' +
        'the database cannot enforce once the schemas are in separate databases'
    );
  });
});
