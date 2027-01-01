-- How the queue is played. It is the queue's and not a device's: what comes
-- next has to be the same wherever somebody carries on.
alter table playback.queues
  add column if not exists shuffled boolean not null default false,
  add column if not exists repeat text not null default 'off' check (repeat in ('off', 'all', 'one'));

-- The shuffled order, beside the one the tracks were lined up in and not over
-- it: turning shuffle off is then forgetting this, and nothing has to be put
-- back. Every item has one while the queue is shuffled, and none otherwise.
alter table playback.queue_items
  add column if not exists play_key text collate "C" check (length(play_key) between 1 and 100);

-- Partial, which also keeps it from being a key that a foreign key could point
-- at: changing one of those waits for every report of what is being played.
create unique index if not exists queue_items_play_order_uq
  on playback.queue_items (queue_id, play_key) where play_key is not null;
