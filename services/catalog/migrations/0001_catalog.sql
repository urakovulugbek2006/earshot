-- catalog-svc owns this schema and nothing else owns any of it (ADR-0005).
-- Fields and constraints follow docs/15-logical-model.md.

create schema if not exists catalog;

-- ── artists ──────────────────────────────────────────────────────────────
create table if not exists catalog.artists (
  id          uuid primary key default gen_random_uuid(),
  name        text        not null check (length(name) between 1 and 200),
  bio         text,
  -- A storage key, never a URL: the URL is signed at read time (ADR-0017),
  -- so a stored URL would be stale within hours.
  image_key   text,
  source      text        not null check (source in ('jamendo', 'upload')),
  external_id text,
  created_at  timestamptz not null default now(),
  updated_at  timestamptz not null default now()
);

-- Re-running the Jamendo seed must not duplicate artists. Partial, because
-- uploaded artists have no external id and must not collide with each other.
create unique index if not exists artists_source_external_uq
  on catalog.artists (source, external_id)
  where external_id is not null;

-- ── albums ───────────────────────────────────────────────────────────────
create table if not exists catalog.albums (
  id          uuid primary key default gen_random_uuid(),
  artist_id   uuid        not null references catalog.artists (id) on delete cascade,
  title       text        not null check (length(title) between 1 and 300),
  -- 'single' is how a single is modelled: an album of one track. That keeps
  -- tracks.album_id NOT NULL, so no screen carries a special case.
  kind        text        not null default 'album' check (kind in ('album', 'ep', 'single')),
  released_on date,
  artwork_key text,
  created_at  timestamptz not null default now()
);

create index if not exists albums_artist_idx on catalog.albums (artist_id);

-- ── tracks ───────────────────────────────────────────────────────────────
create table if not exists catalog.tracks (
  id           uuid primary key default gen_random_uuid(),
  album_id     uuid        not null references catalog.albums (id) on delete cascade,
  title        text        not null check (length(title) between 1 and 300),
  position     integer     not null check (position > 0),
  -- Nullable on purpose: between upload and transcode the duration genuinely
  -- is not known. What stops that leaking into every screen is published_at
  -- below, not a lie told here.
  duration_ms  integer     check (duration_ms > 0),
  isrc         text,
  -- Null until the worker has published renditions. No public query returns
  -- a track with this null, so by the time a client sees one, duration is set.
  published_at timestamptz,
  -- Not-null means hidden. Tracks are never deleted: a playlist in another
  -- schema points here with no foreign key to protect it (logical model, part 3).
  withdrawn_at timestamptz,
  created_at   timestamptz not null default now()
);

-- Deliberately NOT unique on title. Real albums contain two tracks called
-- "Intro", and a database that forbids it is wrong about music.
create unique index if not exists tracks_album_position_uq
  on catalog.tracks (album_id, position);

create unique index if not exists tracks_isrc_uq
  on catalog.tracks (isrc) where isrc is not null;

-- The public read path: an album's playable tracks, in order.
create index if not exists tracks_playable_idx
  on catalog.tracks (album_id, position)
  where published_at is not null and withdrawn_at is null;

-- ── who performs on what ─────────────────────────────────────────────────
create table if not exists catalog.track_artists (
  track_id  uuid not null references catalog.tracks (id) on delete cascade,
  artist_id uuid not null references catalog.artists (id) on delete cascade,
  role      text not null check (role in ('primary', 'featured')),
  primary key (track_id, artist_id)
);

-- "Exactly one primary artist per track" is not a plain constraint. A partial
-- unique index is how it is actually expressed.
create unique index if not exists track_one_primary_artist_uq
  on catalog.track_artists (track_id)
  where role = 'primary';

create index if not exists track_artists_artist_idx
  on catalog.track_artists (artist_id);

-- ── tags ─────────────────────────────────────────────────────────────────
create table if not exists catalog.tags (
  id   uuid primary key default gen_random_uuid(),
  name text not null check (length(name) between 1 and 60),
  kind text not null check (kind in ('genre', 'mood'))
);

create unique index if not exists tags_kind_name_uq on catalog.tags (kind, lower(name));

create table if not exists catalog.track_tags (
  track_id uuid not null references catalog.tracks (id) on delete cascade,
  tag_id   uuid not null references catalog.tags (id) on delete cascade,
  primary key (track_id, tag_id)
);

create index if not exists track_tags_tag_idx on catalog.track_tags (tag_id);

-- ── renditions ───────────────────────────────────────────────────────────
create table if not exists catalog.renditions (
  id              uuid primary key default gen_random_uuid(),
  track_id        uuid        not null references catalog.tracks (id) on delete cascade,
  bitrate_kbps    integer     not null check (bitrate_kbps in (64, 128, 256)),
  -- Four seconds (ADR-0016). Stored rather than assumed, because the playlist
  -- is generated from this number and a track encoded under the old ladder
  -- must keep playing.
  segment_seconds integer     not null default 4 check (segment_seconds between 1 and 10),
  playlist_key    text        not null,
  -- Not nullable here: a rendition only exists after transcoding, so unlike
  -- the track, its duration is always known.
  duration_ms     integer     not null check (duration_ms > 0),
  created_at      timestamptz not null default now()
);

create unique index if not exists renditions_track_bitrate_uq
  on catalog.renditions (track_id, bitrate_kbps);

-- Segments are NOT rows. 900k objects need no rows describing them: the
-- playlist is computed from duration_ms and segment_seconds.

-- ── uploads ──────────────────────────────────────────────────────────────
create table if not exists catalog.uploads (
  id             uuid primary key default gen_random_uuid(),
  -- A user id with NO foreign key: identity is another service's schema.
  uploaded_by    uuid        not null,
  original_key   text        not null,
  status         text        not null default 'received'
                 check (status in ('received', 'transcoding', 'published', 'failed')),
  failure_reason text,
  track_id       uuid        references catalog.tracks (id) on delete set null,
  created_at     timestamptz not null default now(),
  updated_at     timestamptz not null default now(),
  -- A failure with no reason is a dead end for whoever has to debug it.
  constraint uploads_failure_has_reason
    check (status <> 'failed' or failure_reason is not null)
);

create index if not exists uploads_uploader_idx on catalog.uploads (uploaded_by, created_at desc);
create index if not exists uploads_pending_idx on catalog.uploads (created_at)
  where status in ('received', 'transcoding');

-- ── outbox (ADR-0007) ────────────────────────────────────────────────────
create table if not exists catalog.outbox_events (
  id             uuid primary key default gen_random_uuid(),
  aggregate_type text        not null,
  aggregate_id   uuid        not null,
  event_type     text        not null,
  payload        jsonb       not null,
  occurred_at    timestamptz not null default now(),
  published_at   timestamptz
);

create index if not exists catalog_outbox_unsent_idx
  on catalog.outbox_events (occurred_at)
  where published_at is null;
