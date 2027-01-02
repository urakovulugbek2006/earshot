-- On what terms a track is here (ADR-0034). With an upload until there is a
-- track, and then with the track, like its title.
--
-- Nullable, since what is already here was never asked about. Nobody but its
-- uploader can say, and the endpoint takes nothing new without it.
do $$
declare t text;
begin
  foreach t in array array['uploads', 'tracks'] loop
    execute format('alter table catalog.%I
      add column if not exists licence    text,
      -- Where it was taken from. None means that it is the uploader''s own: that
      -- is what they said by not giving one.
      add column if not exists source_url text,
      -- How its maker asks to be named, if not by the artist''s name.
      add column if not exists credit     text', t);
    execute format('alter table catalog.%I drop constraint if exists %I', t, t || '_rights');
    execute format('alter table catalog.%I add constraint %I check (
      (licence is null or licence ~ ''^(all-rights-reserved|CC0-1\.0|CC-BY(-NC)?(-SA|-ND)?-[34]\.0)$'')
      -- It becomes a link on other people''s screens.
      and (source_url is null or (licence is not null and source_url ~ ''^https?://''))
      and (source_url is null or licence <> ''all-rights-reserved'')
      and (credit is null or source_url is not null))', t, t || '_rights');
  end loop;
end $$;
