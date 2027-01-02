-- Who is playing an item. Postgres asks it of every item that is taken out, and
-- read everybody's state to answer: replacing a queue of 500 took 1.3 s with
-- 50,000 listeners.
create index if not exists play_states_item_idx on playback.play_states (queue_item_id);
