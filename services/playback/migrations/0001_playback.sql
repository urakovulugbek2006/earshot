-- playback-svc owns this schema and nothing else owns any of it (ADR-0005).
-- Every id pointing at a user, a room or a track is a plain uuid: those live
-- in other services' schemas, so the database cannot check them.

create schema if not exists playback;

-- ── queues ───────────────────────────────────────────────────────────────
create table if not exists playback.queues (
  id         uuid primary key default gen_random_uuid(),
  user_id    uuid,
  room_id    uuid,
  created_at timestamptz not null default now(),
  -- You listen alone and you listen in rooms, so a queue belongs to exactly
  -- one of them. Written as a constraint rather than a convention, because a
  -- convention is only enforced on the code paths that remembered it.
  constraint queue_has_one_owner check (num_nonnulls(user_id, room_id) = 1)
);

create unique index if not exists queues_user_uq
  on playback.queues (user_id) where user_id is not null;

create unique index if not exists queues_room_uq
  on playback.queues (room_id) where room_id is not null;

-- ── queue items ──────────────────────────────────────────────────────────
create table if not exists playback.queue_items (
  id       uuid primary key default gen_random_uuid(),
  queue_id uuid not null references playback.queues (id) on delete cascade,
  track_id uuid not null,
  -- A fractional index, not a position number. Dragging one item to the top
  -- writes ONE row instead of renumbering the queue.
  sort_key text not null check (length(sort_key) between 1 and 100),
  -- Who put it there, for "added by" in a room. No foreign key: identity.
  added_by uuid not null,
  added_at timestamptz not null default now()
);

create unique index if not exists queue_items_order_uq
  on playback.queue_items (queue_id, sort_key);

-- The same track twice in one queue is allowed. That is a feature.
create index if not exists queue_items_track_idx on playback.queue_items (track_id);

-- ── play state: one row per person, which is what cross-device resume is ─
create table if not exists playback.play_states (
  user_id       uuid primary key,
  queue_item_id uuid        references playback.queue_items (id) on delete set null,
  position_ms   integer     not null default 0 check (position_ms >= 0),
  is_playing    boolean     not null default false,
  -- Which device wrote last, so another one can say "playing elsewhere"
  -- instead of fighting over the position.
  device_id     text,
  updated_at    timestamptz not null default now()
);

-- ── recently played ──────────────────────────────────────────────────────
-- Its own table rather than a query against ClickHouse: ClickHouse is fed
-- through Kafka and is seconds behind, and this list must show the track you
-- just finished.
create table if not exists playback.recently_played (
  id        uuid primary key default gen_random_uuid(),
  user_id   uuid        not null,
  track_id  uuid        not null,
  played_at timestamptz not null default now()
);

create index if not exists recently_played_idx
  on playback.recently_played (user_id, played_at desc);

-- ── outbox (ADR-0007) ────────────────────────────────────────────────────
create table if not exists playback.outbox_events (
  id             uuid primary key default gen_random_uuid(),
  aggregate_type text        not null,
  aggregate_id   uuid        not null,
  event_type     text        not null,
  payload        jsonb       not null,
  occurred_at    timestamptz not null default now(),
  published_at   timestamptz
);

create index if not exists playback_outbox_unsent_idx
  on playback.outbox_events (occurred_at)
  where published_at is null;
