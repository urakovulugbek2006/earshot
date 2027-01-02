-- What a person is called where other people can see them.
--
-- Nullable, because accounts exist that never gave one, and the only thing to
-- guess it from is the email address -- which would publish half of it to
-- everybody in a room. No unique index: two people called Nazira are both
-- right, and telling them apart is the page's job.
alter table identity.users
  add column if not exists display_name text
  check (char_length(display_name) between 1 and 40);
