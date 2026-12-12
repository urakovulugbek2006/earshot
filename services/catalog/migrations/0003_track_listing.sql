-- The newest-first listing (`GET /tracks`).
--
-- The existing tracks_playable_idx is on (album_id, position): exactly right
-- for "this album's tracks in order", useless for "the newest published
-- tracks", which has no album in the predicate at all. Keyset pagination
-- walks (published_at desc, id desc), so that is what the index has to be.
create index if not exists tracks_newest_idx
  on catalog.tracks (published_at desc, id desc)
  where published_at is not null and withdrawn_at is null;
