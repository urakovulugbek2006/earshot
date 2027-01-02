-- A file that comes in parts, so that a connection that breaks costs the part
-- that was on its way and not the file (ADR-0033).

alter table catalog.uploads drop constraint if exists uploads_status_check;
alter table catalog.uploads add constraint uploads_status_check
  check (status in ('uploading', 'received', 'transcoding', 'published', 'failed'));

-- How big the parts are is kept with the upload. They are counted by it, and one
-- begun before the size was changed would otherwise never have all of them.
alter table catalog.uploads
  add column if not exists size_bytes bigint  check (size_bytes > 0),
  add column if not exists part_bytes integer check (part_bytes > 0);

alter table catalog.uploads alter column original_key drop not null;
alter table catalog.uploads drop constraint if exists uploads_whole_or_in_parts;
alter table catalog.uploads add constraint uploads_whole_or_in_parts
  check ((original_key is null) = (size_bytes is not null)
     and (size_bytes is null) = (part_bytes is null)
     and (status <> 'uploading' or size_bytes is not null));

-- The key is the part's own and not made from its number: one that is sent again
-- is another object, and this row says which of them counts.
create table if not exists catalog.upload_parts (
  upload_id   uuid     not null references catalog.uploads (id) on delete cascade,
  number      smallint not null check (number > 0),
  storage_key text     not null,
  sha256      bytea    not null check (length(sha256) = 32),
  primary key (upload_id, number)
);

create index if not exists uploads_unfinished_idx on catalog.uploads (updated_at)
  where status = 'uploading';
