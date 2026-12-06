-- social-svc owns this schema and nothing else owns any of it (ADR-0005).
--
-- It holds two different kinds of thing: the real-time side (rooms, chat) and
-- the library (playlists, likes, follows) assigned here by ADR-0018. They
-- share NO foreign keys with each other, and that is deliberate — it is what
-- keeps "move the library to its own service" a deployment change rather than
-- a data migration. The day a playlist references a room, that exit closes.

create schema if not exists social;

-- ── rooms ────────────────────────────────────────────────────────────────
create table if not exists social.rooms (
  id               uuid primary key default gen_random_uuid(),
  host_user_id     uuid        not null,
  name             text        not null check (length(name) between 1 and 80),
  -- The only thing between a stranger and the room, so it carries real
  -- entropy. It does not expire; it can be regenerated, which breaks nothing
  -- for people already inside.
  invite_code      text        not null check (length(invite_code) between 16 and 64),
  queue_permission text        not null default 'host_only'
                   check (queue_permission in ('host_only', 'open')),
  created_at       timestamptz not null default now(),
  closed_at        timestamptz
);

create unique index if not exists rooms_invite_code_uq on social.rooms (invite_code);
create index if not exists rooms_host_idx on social.rooms (host_user_id);
create index if not exists rooms_open_idx on social.rooms (created_at desc) where closed_at is null;

-- ── chat ─────────────────────────────────────────────────────────────────
-- There is no membership table. Access is by invite code, presence lives in
-- Redis, and the author id here is the one thing that has to outlive the
-- session — which it does.
create table if not exists social.chat_messages (
  id             uuid primary key default gen_random_uuid(),
  room_id        uuid        not null references social.rooms (id) on delete cascade,
  author_user_id uuid        not null,
  body           text        not null check (length(body) between 1 and 2000),
  created_at     timestamptz not null default now()
);

create index if not exists chat_room_recent_idx
  on social.chat_messages (room_id, created_at desc);

-- ── the library (ADR-0018) ───────────────────────────────────────────────
create table if not exists social.playlists (
  id            uuid primary key default gen_random_uuid(),
  owner_user_id uuid        not null,
  title         text        not null check (length(title) between 1 and 200),
  description   text        check (length(description) <= 2000),
  visibility    text        not null default 'private'
                check (visibility in ('private', 'unlisted', 'public')),
  created_at    timestamptz not null default now(),
  updated_at    timestamptz not null default now()
);

create index if not exists playlists_owner_idx on social.playlists (owner_user_id, updated_at desc);

create table if not exists social.playlist_items (
  id          uuid primary key default gen_random_uuid(),
  playlist_id uuid        not null references social.playlists (id) on delete cascade,
  track_id    uuid        not null,
  sort_key    text        not null check (length(sort_key) between 1 and 100),
  added_at    timestamptz not null default now()
);

create unique index if not exists playlist_items_order_uq
  on social.playlist_items (playlist_id, sort_key);

create index if not exists playlist_items_track_idx on social.playlist_items (track_id);

-- A composite primary key is what makes liking twice a no-op rather than a bug.
create table if not exists social.track_likes (
  user_id    uuid        not null,
  track_id   uuid        not null,
  created_at timestamptz not null default now(),
  primary key (user_id, track_id)
);

create index if not exists track_likes_recent_idx on social.track_likes (user_id, created_at desc);

create table if not exists social.artist_follows (
  user_id    uuid        not null,
  artist_id  uuid        not null,
  created_at timestamptz not null default now(),
  primary key (user_id, artist_id)
);

create index if not exists artist_follows_artist_idx on social.artist_follows (artist_id);

-- ── outbox (ADR-0007) ────────────────────────────────────────────────────
create table if not exists social.outbox_events (
  id             uuid primary key default gen_random_uuid(),
  aggregate_type text        not null,
  aggregate_id   uuid        not null,
  event_type     text        not null,
  payload        jsonb       not null,
  occurred_at    timestamptz not null default now(),
  published_at   timestamptz
);

create index if not exists social_outbox_unsent_idx
  on social.outbox_events (occurred_at)
  where published_at is null;
