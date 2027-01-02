-- What kind of music a file is, as its uploader says it. Names and not ids of
-- catalog.tags, as with the artist and the album: a genre is made by the first
-- track that is published as one.
alter table catalog.uploads
  add column if not exists genres text[] not null default '{}'
    check (cardinality(genres) <= 5);
