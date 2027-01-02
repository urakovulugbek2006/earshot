# Load test

Week 7 of [the plan](00-project-plan.md) asks for 500 concurrent streams, 50 rooms of
10 and a burst of searches. [docs/12](12-testing-and-qa.md) asks for the number that
matters more: how many people one room holds before it comes apart.

**Measured on 2027-01-02, on one machine of four cores** (Xeon, 2.3 GHz) with every
service, every store and the program that makes the load on it. There is no network in
it. So these are about what our code does under many people, and say nothing about what
a server's line carries. They are to be taken again on the real one (week 8).

## How

```bash
NODE_NO_WARNINGS=1 node --experimental-strip-types ops/load/run.mts streams rooms ladder search pages catalogue
```

The whole stack has to be up, with `TRUST_PROXY=loopback` for the BFF, and a published
track of 200 s or more. It leaves its accounts (`load-…@example.com`) and rooms behind.

Not k6. Whether a room is together can only be told by whoever works out where they
should be, and that is the page's `RoomSync`: the same file runs here, with an audio
element that is a stopwatch and never late by itself. Whatever is left is ours.

## What it found

Three faults that nothing else had, each of them fixed, each with a test.

**1. Whoever was listening when the host moved the track ran 1.3 s ahead.** The server
puts a start 1.5 s in the future so that everybody can load. A page that was paused
waited for it. One that was playing was moved and played on, through the wait. It put
itself right with one leap, and only one in five seconds is allowed: moved twice, and
the room was apart until that time was over.

| The two furthest apart, 50 rooms of 10 | p50 | p95 | p99 |
|---|---|---|---|
| Before | 4 ms | 1299 ms | 1332 ms |
| After | 1 ms | 2 ms | 3 ms |

The browser suite measured one start and two quiet minutes, and was content. It now
starts a track over twice in two seconds: 1300 ms apart before, 22 ms after.

**2. A hundred people coming in at once threw each other out.** Each arrival was a list
of everybody, for everybody. That overran the buffer of connections that had only just
opened, so they were dropped, came back, and were announced again. A room is now told at
once and then not again for a moment that grows with the room
(`services/social/internal/api/presence.go`).

| One room of | Connections that broke, before | After | Furthest apart, after | Host to everybody, p99 |
|---|---|---|---|---|
| 10 | 0 | 0 | 1 ms | 3 ms |
| 40 | 0 | 0 | 0 ms | 4 ms |
| 100 | 16 | 0 | 1 ms | 7 ms |
| 250 | 476 | 0 | 2 ms | 11 ms |
| 500 | 5378, and it never played | 0 | 2 ms | 15 ms |

**So 500 in a room is not where it breaks, and where that is has not been found.** No cap
is set. What a page does with 500 names in a list has not been looked at either.

**3. Trading refresh tokens lost some of them.** Found on the way here and not by this
program: `begin … commit` was sent to a connection pool
([ADR-0037](adr/0037-a-lost-answer-is-not-a-thief.md)).

## The numbers

**500 people listening**, who all pressed play within ten seconds: first segment after
5 ms (p50) and 11 ms (p99), a segment in 1 ms and 4 ms, **none of 4900 too late to be
heard**, 82 Mbit/s. The media origin used 0.06 of a core. A server with a line of
1 Gbit/s is out of line long before it is out of processor.

**Requests**, as many a second as it says and not as many as were answered. Time is from
when one was due, so a server that stops answering does not look fast.

| A second | Search, p50 / p99 | Catalogue, p50 / p99 | The page itself, p50 / p99 |
|---|---|---|---|
| 50 | 6 / 12 ms | 4 / 9 ms | 9 / 19 ms |
| 100 | 5 / 16 ms | 3 / 10 ms | 7 / 94 ms |
| 200 | 4 / 15 ms | 3 / 9 ms | **291 / 1024 ms** |
| 400 | 4 / 22 ms | 2 / 13 ms | **1940 / 10903 ms, 15 failed** |

**The page is the narrowest place, and the policy made it so.** A number that is new for
every page means that every page is written when it is asked for
([ADR-0036](adr/0036-how-much-one-person-may-ask-for.md)), and one process of Next writes
somewhere between 100 and 200 a second. Written once at build time, the same page was
15 ms (p99) at 400.

It is left that way. Somebody asks for a page once and then stays on it, so 100 a second
is thousands of people arriving every minute, and a second process is a second core. What
it does need is a limit at the proxy, which the BFF's do not cover: week 8.

## A big database

Everything above is over four tracks. So the queries were looked at by themselves, over
what [docs/03](03-capacity-and-cost.md) calls headroom: 100,000 tracks, 50,000 people,
3 million tracks in playlists, 1 million messages. 2.4 GB, all made up, in two minutes:

```bash
psql "$DATABASE_URL" -f ops/load/full.sql        # an empty database of its own, migrated
NODE_NO_WARNINGS=1 node --experimental-strip-types ops/load/queries.mts
```

The second asks the BFF for everything as the one who has the most of it and as 39
others, and then asks Postgres what took long (`pg_stat_statements`). Leave `MEILI_URL`
out for the services, or the made-up tracks are put in the index.

| | Before | After | What it was |
|---|---|---|---|
| Replacing a queue of 500 | 1800 ms | 80 ms | Postgres asks who is playing each item that goes, and there was no index to ask |
| The page moderators review on | 670 ms, 910 with a history | 55 ms | The same for the uploads of a track. And how an uploader has done was counted for each of their 50 uploads |
| Further pages of a genre | 31 ms | 4 to 10 ms | After five requests Postgres keeps one plan for all genres, which for a small one reads the whole catalogue. 200,000 blocks for 53 tracks |
| The list of genres | 60 to 85 ms, for everybody who opens the catalogue | The same, once in 10 s | It counts all of them |

Everything else was under 40 ms at its slowest, where docs/03 allows 300.

**The first two were one mistake**, and there were two more of it that nothing had run
into. Postgres makes an index for what is referred to and none for what refers to it. A
test now looks at every foreign key (`packages/migrate/test/all-migrations.test.ts`).

**A new genre is up to 10 s late in the list.** Each pod counts for itself, so for that
long two can also disagree.

## Not measured

- **A real network**, and with it the 1.5 s that everybody gets to load.
- **Hours.** Nothing here ran for longer than a minute, so a leak would not show.
- **Searching a big catalogue.** The one below was not put into Meilisearch.
- **Audio in 500 browsers.** The stopwatch is better at its job than an audio element:
  two real Chromes were 17 ms apart on the same machine.
