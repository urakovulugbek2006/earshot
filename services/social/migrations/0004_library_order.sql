-- A sort key is compared byte by byte where it is made, so it has to be
-- compared that way here too. Left to the database's own collation, 'aa' comes
-- before 'aV' in en_US (what the postgres image defaults to) and after it in C
-- (what a bare initdb often gives): the same playlist in two orders, depending
-- on whose machine it is.
alter table social.playlist_items alter column sort_key type text collate "C";
