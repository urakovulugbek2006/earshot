-- Which album a file is for, as its uploader says it. Without these an upload
-- is a single, and until now every one of them was.
--
-- A name and not an album's id, as with the artist: the album does not exist
-- until the first of its tracks is published, and nobody knows which that is.
alter table catalog.uploads
  add column if not exists album_title text check (length(album_title) between 1 and 300),
  -- Said and not counted. Tracks are published in the order workers finish
  -- them, which is shortest first as often as not.
  add column if not exists album_position integer check (album_position between 1 and 100);

alter table catalog.uploads drop constraint if exists uploads_album_whole;
alter table catalog.uploads add constraint uploads_album_whole
  check (num_nonnulls(album_title, album_position) in (0, 2));

-- "This artist's albums, newest first", a page at a time.
drop index if exists catalog.albums_artist_idx;
create index albums_artist_idx on catalog.albums (artist_id, created_at desc, id desc);
