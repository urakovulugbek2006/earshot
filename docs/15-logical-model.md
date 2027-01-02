# Logical model

Layer two of three ([`13-data-modelling.md`](13-data-modelling.md)). The
entities from [`14-conceptual-model.md`](14-conceptual-model.md), now with
fields, types, what may be empty, and what the database refuses.

Still no `CREATE TABLE` — that is layer three, one migration per service.

---

## Part 1 — conventions that apply everywhere

Decided once here so that no table has to argue about them again.

| Convention | Why |
|---|---|
| **`uuid` primary keys**, `gen_random_uuid()` | Five services mint ids independently, so a counter would collide. A sequential id also leaks how many rows you have, which is business information in a URL |
| **`timestamptz`, never `timestamp`** | `timestamp` has no time zone, so it means a different instant depending on who reads it. There is no case in this system where that is wanted |
| **No hard deletes of content** | A playlist in `social` can point at a track in `catalog`, and the database cannot enforce that across schemas (Part 3). `withdrawn_at` instead, so a dangling reference is impossible by construction |
| **`sort_key text`, not `position int`** | Moving one item writes one row. See fractional indexing in [`05`](05-patterns-and-algorithms.md) |
| **An `outbox_events` table per schema** | [ADR-0007](adr/0007-transactional-outbox.md). Same shape everywhere |
| **Checks live in the database** | A rule enforced only in code is enforced only on the paths that remembered it |

The outbox, identical in every schema:

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `aggregate_type` | text | no | `track`, `room`, `playlist` |
| `aggregate_id` | uuid | no | |
| `event_type` | text | no | `TrackPublished`, `TrackWithdrawn` |
| `payload` | jsonb | no | |
| `occurred_at` | timestamptz | no | |
| `published_at` | timestamptz | **yes** | null = not yet relayed to Kafka |

Index: `(occurred_at) where published_at is null` — a partial index, so the
relay's "what is unsent" query never scans the history.

---

## Part 2 — the schemas

### `identity` — already built and migrated

`users`, `sessions`, `refresh_tokens` exist in
`services/identity/migrations/0001_identity.sql`, with a functional unique
index on `lower(email)`, revocation on the session rather than the token, and
a partial index on live sessions. `0003_display_name.sql` adds
`users.display_name`: nullable, 1 to 40 characters, not unique.
`0004_answers_that_got_lost.sql` adds `refresh_tokens.succeeds`, the token this one
was the answer to ([ADR-0037](adr/0037-a-lost-answer-is-not-a-thief.md)). Two tables are still missing from scope:

**`oauth_identities`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `user_id` | uuid | no | → `identity.users` |
| `provider` | text | no | check: `google` only, for now |
| `provider_user_id` | text | no | |
| `created_at` | timestamptz | no | |

Unique `(provider, provider_user_id)`. **Not** unique on `user_id` — one
account may later link several providers.

**`action_tokens`** — email verification and password reset in one table

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `user_id` | uuid | no | → `identity.users` |
| `purpose` | text | no | check: `verify_email`, `reset_password` |
| `token_hash` | text | no | unique. The value is never stored — same reasoning as refresh tokens |
| `expires_at` | timestamptz | no | 24 h for verification, 1 h for reset |
| `used_at` | timestamptz | yes | single use |

### `catalog`

**`artists`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `name` | text | no | check length 1–200 |
| `bio` | text | yes | |
| `image_key` | text | yes | object-storage key, not a URL — the URL is signed at read time ([ADR-0017](adr/0017-signed-playlists.md)) |
| `source` | text | no | check: `jamendo`, `upload` |
| `external_id` | text | yes | Jamendo's id |
| `created_at` | timestamptz | no | |

Unique `(source, external_id) where external_id is not null` — re-running the
seed must not duplicate artists.

**`albums`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `artist_id` | uuid | no | → `artists` |
| `title` | text | no | |
| `kind` | text | no | check: `album`, `ep`, `single` |
| `released_on` | date | yes | often unknown for CC uploads |
| `artwork_key` | text | yes | |
| `created_at` | timestamptz | no | |

`kind = 'single'` is how Q2 is implemented: a single is an album of one track,
so `tracks.album_id` is never null and no screen carries a special case.

**`tracks`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `album_id` | uuid | no | → `albums` |
| `title` | text | no | check length 1–300 |
| `position` | integer | no | track number on the album |
| `duration_ms` | integer | **yes** | unknown until the worker has probed the file |
| `isrc` | text | yes | unique when present |
| `published_at` | timestamptz | yes | null = not playable yet |
| `withdrawn_at` | timestamptz | yes | not null = hidden, never deleted |
| `licence` | text | yes | an SPDX name or `all-rights-reserved`, by check. Null for what was here before it was asked ([ADR-0034](adr/0034-every-track-says-on-what-terms-it-is-here.md)) |
| `source_url` | text | yes | where it was taken from. Null is the uploader's own music |
| `credit` | text | yes | how its maker asks to be named, if not as the artist. Only with a source, by check |
| `created_at` | timestamptz | no | |

Unique `(album_id, position)`. **Not** unique on title: real albums contain
two tracks called "Intro", and a database that forbids it is wrong about
music.

`duration_ms` nullable is the uncomfortable one, and it is honest: between
upload and transcode the duration genuinely is not known. The rule that keeps
it from leaking into every screen: **a track with `published_at is null` is
not returned by any public query**, so by the time a client can see a track,
the duration is there.

**`track_artists`** — Q1's answer

| Column | Type | Null | Note |
|---|---|---|---|
| `track_id` | uuid | no | → `tracks` |
| `artist_id` | uuid | no | → `artists` |
| `role` | text | no | check: `primary`, `featured` |

Primary key `(track_id, artist_id)`. Exactly one `primary` per track is **not**
expressible as a simple constraint; it needs a partial unique index on
`(track_id) where role = 'primary'`.

**`renditions`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `track_id` | uuid | no | → `tracks` |
| `bitrate_kbps` | integer | no | check: 64, 128, 256 |
| `segment_seconds` | integer | no | default 4 ([ADR-0016](adr/0016-segment-length-remeasured.md)) |
| `playlist_key` | text | no | object-storage key of the `.m3u8` |
| `duration_ms` | integer | no | here it is **not** nullable: a rendition exists only after transcoding |
| `created_at` | timestamptz | no | |

Unique `(track_id, bitrate_kbps)`. Segments are not rows — the playlist is
generated from `duration_ms` and `segment_seconds`.

**`tags`** and **`track_tags`** — `tags(id, name, kind)` with
`kind` checked against `genre`, `mood`; unique `(kind, name)`.
`track_tags(track_id, tag_id)` with both as the primary key. A genre is made by
the first track published as one ([ADR-0031](adr/0031-a-genre-is-in-the-uploaders-words.md));
nothing makes a mood yet. An uploader can change a track's title, genres
and licence afterwards, and set or clear `withdrawn_at`
([ADR-0032](adr/0032-a-file-goes-through-the-bff.md)).

**`uploads`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `uploaded_by` | uuid | no | a user id **with no foreign key** — Part 3 |
| `original_key` | text | yes | where the file is, if it came in one piece. By check, this or the next two |
| `size_bytes`, `part_bytes` | bigint, integer | yes | of the file, and of each of its parts but the last |
| `title`, `artist_name` | text | yes | as the uploader said them with the file, checked at the endpoint. Once there is a track, what it is called is the track's |
| `album_title`, `album_position` | text, integer | yes | both or neither, by check. Neither is a single |
| `genres` | text[] | no | as the uploader said them, up to five, by check. Empty by default |
| `licence`, `source_url`, `credit` | text | yes | as on a track, which has them once there is one |
| `status` | text | no | check: `uploading`, `received`, `transcoding`, `reviewing`, `published`, `failed`, `rejected`, `taken_down`. The first only in parts |
| `failure_reason` | text | yes | required when `status` is `failed`, `rejected` or `taken_down`, by check |
| `to_review` | boolean | no | a moderator has to look at it. Also when it is being heard, and was changed |
| `track_id` | uuid | yes | set when there is a track, and gone with it when that is refused |
| `created_at`, `updated_at` | timestamptz | no | |

**`upload_parts`** (`upload_id`, `number`, `storage_key`, `sha256`), with the first
two as the primary key, and gone with their upload. One that is sent again is
another object, and the row says which counts
([ADR-0033](adr/0033-a-file-comes-in-parts.md)).

**`reviews`** (`id`, `upload_id`, `moderator`, `accepted`, `reason`, `about`, `at`):
what moderators decided, one row each time and never changed. `reason` is required
unless it was accepted, by check. `about` is jsonb: what the track was called and on
what terms it was here when they decided
([ADR-0035](adr/0035-a-moderator-listens-first.md)).

### `playback`

**`queues`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `user_id` | uuid | yes | no FK — different schema |
| `room_id` | uuid | yes | no FK — different schema |
| `shuffled` | boolean | no | default false |
| `repeat` | text | no | check: `off`, `all`, `one`. Kept here, acted on by whoever is playing |
| `created_at` | timestamptz | no | |

Check `num_nonnulls(user_id, room_id) = 1` — Q5's answer, enforced rather than
remembered. Unique on `user_id where user_id is not null`: one personal queue
per person.

**`queue_items`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `queue_id` | uuid | no | → `queues` |
| `track_id` | uuid | no | no FK |
| `sort_key` | text | no | fractional index: the order things were lined up in |
| `play_key` | text | yes | the same for the order they play in, while the queue is shuffled and only then ([ADR-0029](adr/0029-shuffle-is-a-second-order.md)) |
| `added_by` | uuid | no | no FK. Needed for "who queued this" in rooms |
| `added_at` | timestamptz | no | |

Unique `(queue_id, sort_key)` and `(queue_id, play_key)`. The same track twice
in one queue is allowed — that is a feature, not a mistake.

**`play_states`** — one row per user, which is what cross-device resume is

| Column | Type | Null | Note |
|---|---|---|---|
| `user_id` | uuid | no | primary key, no FK |
| `queue_item_id` | uuid | yes | → `queue_items`, null when nothing is loaded |
| `position_ms` | integer | no | default 0 |
| `is_playing` | boolean | no | default false |
| `device_id` | text | yes | which device last wrote, so another can show "playing elsewhere" |
| `updated_at` | timestamptz | no | |

**`recently_played`** — Q4's answer

| Column | Type | Null | Note |
|---|---|---|---|
| `user_id` | uuid | no | no FK |
| `track_id` | uuid | no | no FK |
| `played_at` | timestamptz | no | the last time, since each track is on the list once |

Primary key `(user_id, track_id)`, index `(user_id, played_at desc)`. Capped at
200 rows per user when a new one goes in
([ADR-0028](adr/0028-one-device-plays-at-a-time.md)).

### `social`

**`rooms`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `host_user_id` | uuid | no | no FK |
| `name` | text | no | check length 1–80 |
| `invite_code` | text | no | unique. 128 bits of entropy, base32 — it is the only thing between a stranger and the room |
| `queue_permission` | text | no | check: `host_only`, `open` |
| `created_at` | timestamptz | no | |
| `closed_at` | timestamptz | yes | |

The invite code does not expire, but it can be **regenerated**, which is the
same control with a better failure mode: an expiry breaks a room that is still
in use, a regeneration is a deliberate act.

**`chat_messages`**

| Column | Type | Null | Note |
|---|---|---|---|
| `id` | uuid | no | |
| `room_id` | uuid | no | → `rooms` |
| `author_user_id` | uuid | no | no FK. This is why Q6 needs no membership table — the one thing that must outlive the session already does |
| `body` | text | no | check length 1–2000, and empty once removed |
| `created_at` | timestamptz | no | |
| `removed_at` | timestamptz | yes | taken back; the row stays so that a resend cannot revive it |

Index `(room_id, created_at desc)`.

**`room_removals`** — who the owner has put out of a room

| Column | Type | Null | Note |
|---|---|---|---|
| `room_id` | uuid | no | → `rooms` |
| `user_id` | uuid | no | no FK |
| `removed_at` | timestamptz | no | |

Primary key `(room_id, user_id)`. Still not a membership table: the invite code
decides who may come in, and this lists the exceptions.

**`room_admissions`** — who was inside when the invite code last changed, and so
may come back without the new one

| Column | Type | Null | Note |
|---|---|---|---|
| `room_id` | uuid | no | → `rooms` |
| `user_id` | uuid | no | no FK |

Primary key `(room_id, user_id)`. Replaced on every change; empty for a room
whose code never did.

**`playlists`**, **`playlist_items`**, **`track_likes`**, **`artist_follows`**
— the library, per [ADR-0018](adr/0018-social-owns-the-library.md).

`playlists(id, owner_user_id, title, description?, visibility, created_at, updated_at)`,
visibility checked against `private`, `unlisted`, `public`.

`playlist_items(id, playlist_id → playlists, track_id, sort_key, added_at)`,
unique `(playlist_id, sort_key)`. The key is compared byte by byte
(`collate "C"`, `0004_library_order.sql`): the code that makes keys orders them
that way, and `en_US` does not.

`track_likes(user_id, track_id, created_at)` and
`artist_follows(user_id, artist_id, created_at)`, each with a composite
primary key — which is also what makes liking twice a no-op rather than a bug.

### `analytics`

One table, and it is **in ClickHouse, not Postgres**:
`play_events(event_id, track_id, user_id, room_id?, heard_at)`, ordered by
`(track_id, event_id)`, because a track is what is asked about and an event that
arrives twice has to be found ([ADR-0030](adr/0030-a-play-is-thirty-seconds-heard.md)).
`analyticsd` makes it when it starts. There is no `analytics` schema in Postgres:
what has not been sent yet is in the outbox of whoever saw it.

---

## Part 3 — the columns with no foreign key

Every one of these is a uuid the database does **not** check, because the
other side lives in another service's schema ([ADR-0005](adr/0005-service-decomposition.md)).
Collected in one place so the list is a thing you can look at rather than a
surprise:

| Table | Column | Points at |
|---|---|---|
| `catalog.uploads` | `uploaded_by` | `identity.users` |
| `playback.queues` | `user_id`, `room_id` | `identity.users`, `social.rooms` |
| `playback.queue_items` | `track_id`, `added_by` | `catalog.tracks`, `identity.users` |
| `playback.play_states` | `user_id` | `identity.users` |
| `playback.recently_played` | `user_id`, `track_id` | `identity.users`, `catalog.tracks` |
| `social.rooms` | `host_user_id` | `identity.users` |
| `social.chat_messages` | `author_user_id` | `identity.users` |
| `social.room_removals` | `user_id` | `identity.users` |
| `social.room_admissions` | `user_id` | `identity.users` |
| `social.playlists` | `owner_user_id` | `identity.users` |
| `social.playlist_items` | `track_id` | `catalog.tracks` |
| `social.track_likes` | `user_id`, `track_id` | both |
| `social.artist_follows` | `user_id`, `artist_id` | both |

Fifteen columns. **This is the bill for schema-per-service**, and it is paid
in two ways: content is withdrawn rather than deleted, and a user deletion
becomes an event every service handles rather than a cascade the database
performs.

---

## Part 4 — applied

Written and applied on 2026-12-06, against PostgreSQL 16 and against PGlite:

| Migration | Adds |
|---|---|
| `services/identity/migrations/0002_oauth_and_action_tokens.sql` | OAuth identities, single-use action tokens, `email_verified_at`, the outbox |
| `services/catalog/migrations/0001_catalog.sql` | artists, albums, tracks, track_artists, tags, renditions, uploads, the outbox |
| `services/catalog/migrations/0004_albums_from_uploads.sql` | which album an upload is for, and where on it |
| `services/catalog/migrations/0005_genres_from_uploads.sql` | what genres an upload is |
| `services/catalog/migrations/0006_uploads_in_parts.sql` | a file that comes in parts |
| `services/catalog/migrations/0007_rights.sql` | on what terms a track is here |
| `services/catalog/migrations/0008_review.sql` | what waits for a moderator, and what they decided |
| `services/playback/migrations/0001_playback.sql` | queues, queue_items, play_states, recently_played, the outbox |
| `services/playback/migrations/0002_playback_order_and_history.sql` | sort keys compared by bytes, one row per track in the history |
| `services/playback/migrations/0003_shuffle_and_repeat.sql` | how a queue is played, and the shuffled order |
| `services/playback/migrations/0004_plays.sql` | how much of the current listen has been heard |
| `services/social/migrations/0001_social.sql` | rooms, chat, playlists, likes, follows, the outbox |

The runner moved to `packages/migrate`, because four services cannot each own
a copy of it. `pnpm migrate all` applies every service's; order between them
is free, since no schema holds a foreign key into another.

**Applying them proves almost nothing** — `create table` nearly always
succeeds. `packages/migrate/test/all-migrations.test.ts` therefore tries to
break each rule: a zero-length track, two tracks at one position, a second
primary artist, a 192 kbps rendition, a queue owned by both a user and a room,
a failed upload with no reason, a duplicate invite code. It also asserts the
two structural rules that no single table can enforce — that no foreign key
crosses a schema boundary (ADR-0005), and that the library tables hold no
reference into the room tables, which is the only thing keeping ADR-0018's
exit clause real.

Then OpenAPI contracts, written on 2026-12-12 and living in
`packages/contracts/openapi/bff.yaml` — a projection of this model rather than
a second invention of it. Where the two deliberately differ, the contract says
why: `Track.durationMs` is nullable in the table and required in the API,
because no unpublished track is ever returned.
