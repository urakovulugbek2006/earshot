-- Which token a token was the answer to.
--
-- A page that is reloaded while it trades its token never sees the answer, and
-- comes back with the one it has. Without this that looks like a thief, and
-- whoever reloaded was signed out. What tells them apart is whether anybody has
-- come with the answer, or with a later one (ADR-0037).
alter table identity.refresh_tokens
  add column if not exists succeeds uuid
  references identity.refresh_tokens (id) on delete cascade;

create index if not exists refresh_tokens_succeeds_idx
  on identity.refresh_tokens (succeeds);
