# Conceptual model

Layer one of three ([`13-data-modelling.md`](13-data-modelling.md)). No types,
no tables — just what exists and how it is connected, in language a listener
can check.

**Status: reviewed and settled, 2026-12-01.** All six questions in Part 4 are
answered. Q3 changed the architecture as well as the model —
[ADR-0018](adr/0018-social-owns-the-library.md).

---

## Part 1 — the entities, by owning service

Entities are grouped by the service that owns their tables. One service owns
each table, and no service reads another's ([ADR-0005](adr/0005-service-decomposition.md)).

### `identity`

| Entity | Is | Note |
|---|---|---|
| **User** | A person with an account | Built |
| **Session** | One sign-in on one device | Built |
| **RefreshToken** | One link in a rotating chain | Built, with reuse detection |
| **OAuthIdentity** | A Google account linked to a User | Not built — scope says one provider |
| **ActionToken** | A single-use token for email verification or password reset | One table, a `purpose` column, not two tables |

### `catalog`

| Entity | Is | Note |
|---|---|---|
| **Artist** | A performer | Seeded from Jamendo, or created by an uploader |
| **Album** | A release by an artist | A single is an album of one track — see Q2 |
| **Track** | One piece of music | The centre of the model |
| **TrackArtist** | That a given artist performs on a given track | Exists only because of Q1 |
| **Rendition** | One track at one quality | Exactly three: 64, 128, 256 kbps |
| **Tag** | A genre or mood | Flat, not a hierarchy |
| **TrackTag** | That a track carries a tag | Many-to-many, uncontested |
| **Upload** | A file a user sent, and what became of it | Has a status: received → transcoding → published / failed |

### `playback`

| Entity | Is | Note |
|---|---|---|
| **Queue** | An ordered list of what plays next | Owned by a user *or* a room — see Q5 |
| **QueueItem** | One place in a queue | An entity, not a number — see Q3 in doc 13 |
| **PlayState** | Where a listener is, right now | One row per user. This is what makes cross-device resume work |

### `social`

| Entity | Is | Note |
|---|---|---|
| **Room** | A shared listening session | Has an invite code, a host, and a queue permission mode |
| **ChatMessage** | One line of room chat | Carries its author, so it outlives presence |
| **Playlist** | A user's own ordered collection | See Q3 — ownership is unresolved |
| **PlaylistItem** | One track's place in a playlist | Same sort-key trick as QueueItem |
| **TrackLike** | That a user likes a track | See Q3 |
| **ArtistFollow** | That a user follows an artist | See Q3 |

### `analytics`

| Entity | Is | Note |
|---|---|---|
| **PlayEvent** | That someone played something | **Lives in ClickHouse, not Postgres.** The `analytics` Postgres schema holds almost nothing |

### Not entities at all

| Thing | Where it lives | Why not a table |
|---|---|---|
| Who is in a room right now | Redis | Changes every few seconds, worthless by morning |
| The room's playback clock | Redis | Same |
| HLS segments | Object storage | 900k objects need no rows; the playlist is generated from the rendition's duration |
| Rate-limit buckets, token denylist | Redis | Expire by design |

---

## Part 2 — the picture

```mermaid
erDiagram
    USER ||--o{ SESSION : "signs in"
    USER ||--o{ PLAYLIST : owns
    USER ||--o{ ROOM : hosts
    USER ||--o{ TRACKLIKE : likes
    USER ||--o{ ARTISTFOLLOW : follows
    USER ||--|| PLAYSTATE : "is somewhere in"

    ARTIST ||--o{ ALBUM : releases
    ALBUM ||--o{ TRACK : contains
    ARTIST ||--o{ TRACKARTIST : "performs on"
    TRACK ||--o{ TRACKARTIST : "is performed by"
    TRACK ||--o{ RENDITION : "encoded as"
    TRACK ||--o{ TRACKTAG : "is tagged"
    TAG ||--o{ TRACKTAG : "applies to"
    UPLOAD ||--o| TRACK : becomes

    PLAYLIST ||--o{ PLAYLISTITEM : "ordered by"
    TRACK ||--o{ PLAYLISTITEM : "appears in"
    ROOM ||--|| QUEUE : "plays through"
    QUEUE ||--o{ QUEUEITEM : "ordered by"
    TRACK ||--o{ QUEUEITEM : "appears in"
    ROOM ||--o{ CHATMESSAGE : carries
    USER ||--o{ CHATMESSAGE : writes
    TRACKLIKE }o--|| TRACK : "points at"
    ARTISTFOLLOW }o--|| ARTIST : "points at"
```

---

## Part 3 — what schema-per-service costs here

Six of those lines cross a service boundary: `Playlist → User`,
`ChatMessage → User`, `Room → User`, `QueueItem → Track`,
`PlaylistItem → Track`, `ArtistFollow → Artist`.

**A crossing line cannot be a foreign key.** Postgres will enforce
`playlist_items.track_id → catalog.tracks.id` only if one service owns both,
and none does. So those columns are UUIDs the database does not check.

That is a real loss, and it is the price of ADR-0005 rather than a mistake:

- A playlist can point at a track that was deleted. Nothing stops it.
- So deletion has to become a decision: catalog publishes a `TrackDeleted`
  event through the outbox ([ADR-0007](adr/0007-transactional-outbox.md)), and
  social reacts — or tracks are never hard-deleted, only hidden.

**Recommendation: never hard-delete a track.** A `withdrawn_at` column, and
the catalog stops serving it. Dangling references stop being possible, a
withdrawn track can come back, and listening history stays readable. The cost
is that every catalog query must filter on it — which is exactly the kind of
thing to make the repository layer do once rather than every caller.

---

## Part 4 — six questions

All six are answered. Q1–Q3 were Ulugbek's calls; Q4–Q6 stood as recommended.

### Q1 — can one track have several artists? → **yes**

Decided **yes**, via `TrackArtist` with a role (primary / featured). It
costs one table now; the alternative costs a backfill and every query
rewritten later, on a running service.

### Q2 — can a track exist without an album? → **no, a single is an album of one**

A single. Two shapes: `album_id` is nullable, or a single is modelled as an
album containing one track.

Decided: **an album of one track**, so every track has exactly one parent
and no screen has a special case. The cost is a slightly odd-looking row for
every single.

### Q3 — who owns playlists, likes and follows? → **`social-svc`**

**This was a gap in the architecture, not just the model.** The scope lists
like/unlike, follow artists, playlist CRUD and recently-played as Must-have.
`02-architecture-c4.md` assigns no service any of them, and ADR-0005 says five
services and no more.

| Option | Against |
|---|---|
| `catalog-svc` | Catalog is read-heavy reference data; these are per-user writes |
| **`social-svc`** ⭐ | Mixes a real-time WebSocket service with ordinary CRUD |
| A sixth service | Breaks ADR-0005's hard limit |

Decided: **`social-svc`** — [ADR-0018](adr/0018-social-owns-the-library.md).
Likes, follows and playlists are all "a user's
relationship to content", the same shape as following and room membership.
The mixing concern is real, so the exit is stated now — these tables share no
foreign keys with the room tables, so if the room hot path ever suffers,
moving them out is a deployment change, not a data migration.

### Q4 — is "recently played" a table, or a query against ClickHouse? → **a table**

Decided: **its own small capped table in `playback`**. ClickHouse is a
projection fed through Kafka, so it is seconds behind — and "recently played"
must show the track you just finished, immediately.

### Q5 — does a user have their own queue, separate from a room's? → **yes**

Yes: you listen alone and you listen in rooms. So `Queue` has an owner that is
either a user or a room, which is a polymorphic reference and a mild smell.

Decided: **two columns, `user_id` and `room_id`, with a check constraint
that exactly one is set.** Uglier to read than a generic `owner_id`, and the
database enforces it.

### Q6 — does a room remember who was in it? → **no**

Decided: **no membership table.** Access is by invite code, presence is
Redis, and chat messages carry their author — so the one thing that must
outlive the session already does.

---

## Part 5 — what happens after review

1. ~~You answer Q1–Q3.~~ Done, 2026-12-01.
2. Logical model: fields, types, nullability, keys — one section per schema.
3. Migrations per service, in the runner that already exists and is tested.
4. OpenAPI contracts, which are a projection of this model rather than a
   second invention of it.
