# Data modelling

A data model answers three questions: **what things exist in this application,
what do we know about each, and how are they connected.**

That is all it is. The difficulty is never the definition — it is that the
answers are load-bearing. Every screen, every endpoint and every service
boundary is built on top of them, so an answer that turns out wrong in week 6
is not a small edit.

---

## Part 1 — the three layers

The same model gets written three times, at three distances from the machine.
People skip the first two and go straight to `CREATE TABLE`, which is how you
end up with a database that works and an application that cannot ask the
questions its screens need.

### 1. Conceptual — nouns and lines, in human words

No types, no keys, no database. Just: what exists, and what is attached to
what.

```mermaid
erDiagram
    ARTIST  ||--o{ ALBUM   : releases
    ALBUM   ||--o{ TRACK   : contains
    ARTIST  }o--o{ TRACK   : "performs on"
    USER    ||--o{ PLAYLIST : owns
    PLAYLIST }o--o{ TRACK  : "collects"
    USER    ||--o{ ROOM    : hosts
    ROOM    ||--o{ QUEUEITEM : "plays through"
    TRACK   ||--o{ QUEUEITEM : "appears as"
```

You can read that aloud to someone who has never programmed, and they can tell
you it is wrong. **That is the entire point of this layer** — it is the only
version a non-programmer can check, and most modelling mistakes are mistakes
about the world, not about SQL.

Note the line between ARTIST and TRACK is many-to-many, not one-to-many. That
single choice is discussed in Part 5; it is the most expensive line on the
diagram.

### 2. Logical — fields, types, keys, cardinality

Still no particular database. Now we say what we know about each thing.

```
TRACK
  id            uuid          identity
  album_id      uuid          -> ALBUM.id        required
  title         text                             required
  duration_ms   integer                          required
  isrc          text          unique, nullable   (the industry's track id)
  created_at    timestamptz                      required
```

This is where the questions get sharp, and they are all questions about the
real world:

- Can a track exist without an album? (A single — so is a single an album of
  one track, or is `album_id` nullable? Both are defensible; they are
  different models.)
- Is `duration_ms` known before the file is transcoded? If not, it is nullable
  for a while, and every screen must handle the gap.
- Two tracks with the same title on the same album — allowed? If yes, no
  unique constraint. If no, the database should refuse it rather than the code.

### 3. Physical — the actual tables

Now it is PostgreSQL: column types, indexes, constraints, which schema it
lives in.

```sql
create table catalog.tracks (
  id          uuid primary key default gen_random_uuid(),
  album_id    uuid not null references catalog.albums(id) on delete cascade,
  title       text not null check (length(title) between 1 and 300),
  duration_ms integer check (duration_ms > 0),
  isrc        text unique,
  created_at  timestamptz not null default now()
);

create index on catalog.tracks (album_id);
```

The index is not decoration. Without it, "show me this album's tracks" scans
every track in the catalogue. **An index is a modelling decision too** — it
says "this is a question we expect to be asked often."

---

## Part 2 — the vocabulary

| Term | Meaning | In Earshot |
|---|---|---|
| **Entity** | A thing with its own identity, that you want to point at and that survives changes to its own contents | A track is still that track after you fix a typo in its title |
| **Attribute** | Something you know about an entity | `title`, `duration_ms` |
| **Relationship** | A line between two entities | An album contains tracks |
| **Cardinality** | How many on each end: one-to-one, one-to-many, many-to-many | Album → Track is one-to-many. Artist ↔ Track is many-to-many |
| **Primary key** | How you point at exactly one row | `id uuid` |
| **Foreign key** | A column holding another row's key, which the database enforces | `tracks.album_id` |
| **Value object** | Something with **no identity of its own** — two with the same contents *are* the same thing | `Email` and `Password` in `services/identity/src/domain/` — already in the code |
| **Aggregate** | A cluster of entities with one entry point, saved and loaded as a unit | A room and its queue items: you never load a queue item on its own |

The entity/value-object line is the one worth being able to draw. Two
different people can hold the same email address string and it is the same
address — it carries no identity. Two tracks with the same title are two
different tracks. That is why `Email` is a small class with no `id` and
`Track` is a row with one.

---

## Part 3 — where the model lives when there are five services

[ADR-0005](adr/0005-service-decomposition.md) gives each service its own
schema, and **no service reads another's**. So there is no single big diagram.
There are five small ones, and a rule about the gaps between them.

| Schema | Owns | Does **not** own |
|---|---|---|
| `identity` | users, sessions, refresh tokens | anything about music |
| `catalog` | artists, albums, tracks, renditions | who played what |
| `playback` | queues, play state, history | the tracks themselves |
| `social` | rooms, memberships, follows | tracks, users' passwords |
| `analytics` | play events, aggregates | anything authoritative |

This forces a question that does not exist in a single-database application:
**when the room screen must show a track's title, where does it come from?**

Three answers, each a real trade-off:

1. **The BFF asks catalog, then asks social, and joins the results.** Simple,
   honest, one extra call.
2. **social stores a copy of the title** when the track is queued. Fast, and
   it goes stale when the title is corrected.
3. **social stores only `track_id`** and the client fetches titles separately.
   Cheapest write, chattiest read.

Earshot takes (1) for now and (2) only where measurement shows it is needed.
Copying data between services is a decision to make deliberately and write
down, never a thing that happens by accident.

---

## Part 4 — what goes wrong without this step

Three failures, all of them cheap to prevent and expensive to fix.

1. **The screen asks a question the data cannot answer.** The room design
   shows "4 people listening". If nothing records room membership, that number
   does not exist and the screen is a lie. Found in week 6, it is a new table,
   a new endpoint and a migration.

2. **The same thing gets two names.** `track.name` in one service,
   `song.title` in another. Nothing breaks — which is why it survives — and
   every boundary quietly grows a translation layer nobody chose to write.

3. **A relationship turns out to be the wrong shape.** This is the expensive
   one, and Part 5 is about it.

---

## Part 5 — the four decisions Earshot's model actually has to make

These are real, open, and they are the work itself — not preamble to it.

### D1 — Artist ↔ Track: one-to-many, or many-to-many?

One-to-many is simpler: `tracks.artist_id`. It is also wrong the first time
someone uploads a collaboration.

**The costs are not symmetric.** Starting many-to-many costs one join table
and slightly wordier queries, today. Migrating to it later costs a new table,
a backfill, every query rewritten, and every API response changed — while the
service is running.

### D2 — is a queue item an entity?

A naive queue is `position: 1, 2, 3`. Then someone drags item 7 to the top and
you renumber every row.

A queue item needs its own identity and its own **sort key**, so that moving
one item writes one row. That is where **fractional indexing** from
[`05-patterns-and-algorithms.md`](05-patterns-and-algorithms.md) comes in: the
item between `a` and `b` gets a key between them, and nothing else moves.

So yes — an entity, and this decision is what makes the algorithm necessary
rather than clever.

### D3 — what is *not* stored in Postgres

**Not everything that exists is data you keep.** Who is in a room right now
changes every few seconds, matters for minutes, and nobody will ever ask about
it next year. That is Redis state, not a Postgres table.

The test: *would anyone ever ask about this a year from now?* Play events, yes
— they become play counts. Presence, no.

Getting this backwards is a common and quiet mistake: a `room_members` table
updated on every join and leave becomes the most-written table in the
database, for data that is worthless by morning.

### D4 — one track, three renditions, many segments

[ADR-0016](adr/0016-segment-length-remeasured.md) gives each track three
qualities, each cut into four-second segments. Are segments rows in the
database?

**No.** 900,000 objects in storage do not need 900,000 rows describing them.
The playlist is generated from the rendition's duration and the segment
length. The model holds the rendition; the segments are derived.

Knowing what *not* to store is as much a part of modelling as knowing what to.

---

## Part 6 — how we will actually do it

1. Conceptual diagram for all five schemas — the version you can check by
   reading it aloud.
2. You read it and say which lines are wrong. **This is the step that needs
   you**, because the wrong lines are wrong about music and listening, not
   about SQL.
3. Logical model: fields, types, nullability, keys.
4. Physical: migrations per service, in the runner that already exists.
5. Only then: OpenAPI contracts, which are a projection of this model, not a
   separate invention.

Step 2 is not a formality. A conceptual model is the only artefact in this
whole project that a non-programmer can audit, and nearly every expensive
modelling mistake is a mistake about the world rather than about the database.
