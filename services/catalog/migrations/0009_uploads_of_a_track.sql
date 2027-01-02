-- Which uploads a track is from. A moderator's page asks it of everything else by
-- the same artist, and read all uploads to answer: 670 ms with 100,000 of them.
create index if not exists uploads_track_idx on catalog.uploads (track_id);
