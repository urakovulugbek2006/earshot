-- Somebody listens before everybody can (ADR-0035).
--
-- A track that waits for it is there, with published_at null: no public query has
-- ever shown one. One that is refused is deleted, or its place on the album would
-- stay taken. One that was heard and is taken down is not: playlists hold it.

alter table catalog.uploads drop constraint if exists uploads_status_check;
alter table catalog.uploads add constraint uploads_status_check
  check (status in ('uploading', 'received', 'transcoding', 'reviewing', 'published', 'failed', 'rejected', 'taken_down'));

alter table catalog.uploads drop constraint if exists uploads_failure_has_reason;
alter table catalog.uploads add constraint uploads_failure_has_reason
  check (status not in ('failed', 'rejected', 'taken_down') or failure_reason is not null);

-- Not the same as the status. What is changed after it was accepted goes on being
-- heard, and somebody has to look at it all the same.
alter table catalog.uploads add column if not exists to_review boolean not null default false;
create index if not exists uploads_to_review_idx on catalog.uploads (updated_at) where to_review;

-- Who decided what, about what, and why. Only ever added to.
create table if not exists catalog.reviews (
  id        uuid primary key default gen_random_uuid(),
  upload_id uuid        not null references catalog.uploads (id) on delete cascade,
  -- A name from catalogd's settings. Moderators are not users (ADR-0035).
  moderator text        not null,
  accepted  boolean     not null,
  reason    text        check (accepted or reason is not null),
  -- What it was called and on what terms it was here when they decided.
  about     jsonb       not null,
  at        timestamptz not null default now()
);
create index if not exists reviews_upload_idx on catalog.reviews (upload_id, at);
