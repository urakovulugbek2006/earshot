-- What the owner of a room can take back: a message, or a person.

-- ── messages ─────────────────────────────────────────────────────────────
-- The row stays and the words go. The row has to stay because the id is what
-- recognises a resend: deleted outright, a message could be said again by a
-- client that never heard it had arrived.
alter table social.chat_messages add column if not exists removed_at timestamptz;

alter table social.chat_messages drop constraint if exists chat_messages_body_check;
alter table social.chat_messages add constraint chat_messages_body_check
  check (case when removed_at is null
              then length(body) between 1 and 2000
              else body = '' end);

-- ── people ───────────────────────────────────────────────────────────────
-- Still no membership table: the invite code decides who may come in, and this
-- is the list of exceptions.
create table if not exists social.room_removals (
  room_id    uuid        not null references social.rooms (id) on delete cascade,
  user_id    uuid        not null,
  removed_at timestamptz not null default now(),
  primary key (room_id, user_id)
);
