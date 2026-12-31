-- Compared byte by byte where it is made, so it has to be here too: see
-- social/0004_library_order.sql for what happens otherwise.
alter table playback.queue_items alter column sort_key type text collate "C";

-- What was played lately, not every time it was: a track on repeat all evening
-- is one line on the list, at the top. Counting plays is for analytics, which
-- keeps them all.
delete from playback.recently_played a
 using playback.recently_played b
 where a.user_id = b.user_id and a.track_id = b.track_id
   and (a.played_at, a.id) < (b.played_at, b.id);
alter table playback.recently_played drop column id;
alter table playback.recently_played add primary key (user_id, track_id);
