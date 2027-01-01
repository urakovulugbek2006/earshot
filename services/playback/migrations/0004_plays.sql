-- How long the current listen has been heard for. It is counted as a play when
-- that reaches thirty seconds, once (ADR-0030).
--
-- The track beside the item, because a queue that is replaced while it plays
-- takes the item with it, and what was heard was heard.
alter table playback.play_states add column track_id uuid;
alter table playback.play_states add column heard_ms integer not null default 0 check (heard_ms >= 0);
