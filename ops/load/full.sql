-- The catalogue and the people of docs/03's "design headroom", invented, for
-- looking at queries: what is quick over a hundred rows says nothing.
--
-- Into a database of its own, with the schema in it and nothing else:
--   createdb full && DATABASE_URL=.../full pnpm migrate all
--   psql .../full -v ON_ERROR_STOP=1 -f ops/load/full.sql
--
-- A few have most of it, as with music: random() to a power. And the first of
-- each kind has as much as anybody may, since a limit is where a query is slow.

set session_replication_role = replica; -- the references are right as written
set synchronous_commit = off;
select setseed(0.5);

-- The same id for the same number everywhere, without reading it back.
create function pg_temp.id(kind int, n bigint) returns uuid language sql immutable as
  $$ select (lpad(to_hex(kind), 8, '0') || '-0000-4000-8000-' || lpad(to_hex(n), 12, '0'))::uuid $$;

insert into catalog.artists (id, name, source)
  select pg_temp.id(1, n), 'Artist ' || n, 'upload' from generate_series(0, 9999) n;

-- Eight thousand of ten tracks, and twenty thousand singles.
insert into catalog.albums (id, artist_id, title, kind, created_at)
  select pg_temp.id(2, n), pg_temp.id(1, floor(10000 * random() ^ 2)::int), 'Album ' || n,
         case when n < 8000 then 'album' else 'single' end, now() - random() * interval '3 years'
    from generate_series(0, 27999) n;

insert into catalog.tracks (id, album_id, title, position, duration_ms, published_at, withdrawn_at, licence)
  select pg_temp.id(3, n), pg_temp.id(2, case when n < 80000 then n / 10 else n - 72000 end),
         'Track ' || n, case when n < 80000 then n % 10 + 1 else 1 end, 180000 + n % 120000,
         now() - random() * interval '3 years', case when n % 50 = 0 then now() end, 'CC-BY-4.0'
    from generate_series(0, 99999) n;

insert into catalog.track_artists (track_id, artist_id, role)
  select t.id, al.artist_id, 'primary' from catalog.tracks t join catalog.albums al on al.id = t.album_id;
insert into catalog.track_artists (track_id, artist_id, role)
  select pg_temp.id(3, n), pg_temp.id(1, floor(10000 * random() ^ 2)::int), 'featured'
    from generate_series(0, 99999, 5) n on conflict do nothing;

insert into catalog.tags (id, kind, name) select pg_temp.id(4, n), 'genre', 'Genre ' || n from generate_series(0, 999) n;
insert into catalog.track_tags (track_id, tag_id)
  select pg_temp.id(3, n), pg_temp.id(4, floor(1000 * random() ^ 3)::int)
    from generate_series(0, 99999) n, generate_series(1, 2) on conflict do nothing;

insert into catalog.renditions (track_id, bitrate_kbps, playlist_key, duration_ms)
  select pg_temp.id(3, n), kbps, 'x/' || n || '/' || kbps, 180000
    from generate_series(0, 99999) n, unnest(array[64, 128, 256]) kbps;

-- One of them uploaded five thousand.
insert into catalog.uploads (id, uploaded_by, original_key, status, track_id, title, artist_name, created_at, updated_at, licence, to_review)
  select pg_temp.id(5, n), pg_temp.id(9, case when n < 5000 then 0 else n % 2000 end), 'o/' || n, 'published',
         pg_temp.id(3, n), 'Track ' || n, 'Artist', now() - random() * interval '3 years', now() - random() * interval '3 years',
         'CC-BY-4.0', n % 1000 = 0
    from generate_series(0, 99999) n;

insert into catalog.reviews (upload_id, moderator, accepted, reason, about)
  select pg_temp.id(5, n), 'dev', n % 10 > 0, case when n % 10 = 0 then 'No' end, '{}' from generate_series(0, 99999) n;

insert into identity.users (id, email, password_hash, display_name)
  select pg_temp.id(9, n), 'full-' || n || '@example.com', 'none', 'Listener ' || n from generate_series(0, 49999) n;
insert into identity.sessions (id, user_id, created_at)
  select pg_temp.id(10, n), pg_temp.id(9, n % 50000), now() - random() * interval '30 days' from generate_series(0, 149999) n;
insert into identity.refresh_tokens (id, session_id, token_hash, issued_at, expires_at, used_at)
  select pg_temp.id(11, n), pg_temp.id(10, n % 150000), md5(n::text), now() - random() * interval '30 days',
         now() + random() * interval '30 days', case when n >= 150000 then now() end
    from generate_series(0, 1499999) n;

-- How many each has: the first as many as there is room for, the rest a few.
insert into social.track_likes (user_id, track_id, created_at)
  select pg_temp.id(9, u), pg_temp.id(3, floor(100000 * random() ^ 2)::int), now() - random() * interval '2 years'
    from generate_series(0, 49999) u, generate_series(1, case when u = 0 then 20000 else 40 end) on conflict do nothing;
insert into social.artist_follows (user_id, artist_id, created_at)
  select pg_temp.id(9, u), pg_temp.id(1, floor(10000 * random() ^ 2)::int), now() - random() * interval '2 years'
    from generate_series(0, 49999) u, generate_series(1, case when u = 0 then 5000 else 10 end) on conflict do nothing;

insert into social.playlists (id, owner_user_id, title, visibility, updated_at)
  select pg_temp.id(6, n), pg_temp.id(9, case when n < 1000 then 0 else n % 50000 end), 'Playlist ' || n,
         case n % 3 when 0 then 'public' when 1 then 'unlisted' else 'private' end, now() - random() * interval '2 years'
    from generate_series(0, 149999) n;
insert into social.playlist_items (id, playlist_id, track_id, sort_key)
  select gen_random_uuid(), pg_temp.id(6, p), pg_temp.id(3, floor(100000 * random() ^ 2)::int), 'a' || lpad(i::text, 6, '0')
    from generate_series(0, 149999) p, generate_series(1, case when p = 0 then 500 else 20 end) i;

insert into social.rooms (id, host_user_id, name, invite_code, created_at)
  select pg_temp.id(7, n), pg_temp.id(9, n % 50000), 'Room ' || n, 'code-of-a-room-' || n, now() - random() * interval '1 year'
    from generate_series(0, 49999) n;
insert into social.chat_messages (room_id, author_user_id, body, created_at)
  select pg_temp.id(7, r), pg_temp.id(9, i), 'Something ' || i, now() - random() * interval '1 year'
    from generate_series(0, 49999) r, generate_series(1, case when r = 0 then 50000 else 20 end) i;

insert into playback.queues (id, user_id) select pg_temp.id(8, n), pg_temp.id(9, n) from generate_series(0, 49999) n;
insert into playback.queue_items (queue_id, track_id, sort_key, added_by)
  select pg_temp.id(8, q), pg_temp.id(3, floor(100000 * random() ^ 2)::int), 'a' || lpad(i::text, 6, '0'), pg_temp.id(9, q)
    from generate_series(0, 49999) q, generate_series(1, case when q = 0 then 500 else 20 end) i;
insert into playback.play_states (user_id, queue_item_id, device_id, track_id)
  select q.user_id, i.id, gen_random_uuid(), i.track_id
    from playback.queues q join playback.queue_items i on i.queue_id = q.id and i.sort_key = 'a000001';
insert into playback.recently_played (user_id, track_id, played_at)
  select pg_temp.id(9, u), pg_temp.id(3, (u * 7 + i * 131) % 100000), now() - random() * interval '90 days'
    from generate_series(0, 49999) u, generate_series(1, 50) i;

analyze;
