-- What the uploader said the file is.
--
-- It lives on the upload rather than travelling with the worker, because the
-- worker's job is technical: probe, transcode, report durations. Handing it
-- a title to carry around and hand back would make it a courier for data it
-- never reads, and a second place that could be wrong about the name.

alter table catalog.uploads
  add column if not exists title text,
  add column if not exists artist_name text;

-- Both are required to publish and neither is known before the upload
-- arrives, so they are nullable in the column and checked at the endpoint.
-- A NOT NULL here would mean inventing a placeholder, and a placeholder that
-- reaches production is a track called "Untitled" nobody can explain.
