# The media pipeline

What happens between a file somebody uploads and a track somebody hears.

**Status, 2026-12-12:** uploading, transcoding, storage and serving are
written and verified. Publishing — the step that turns a finished transcode
into a playable track row — is not, and neither is the S3 adapter, for the
reason in Part 4.

---

## Part 1 — the shape

```
upload  →  probe  →  reject or transcode  →  store  →  publish
            │              │                  │
            │              │                  └─ 3 renditions × 4 s segments
            │              └─ ffmpeg, never the uploaded bytes
            └─ is this audio? how long? is it a video file wearing a hat?
```

`services/media-worker`, in Go ([ADR-0002](adr/0002-backend-stack.md)):
ffmpeg orchestration with bounded concurrency is what Go's context
cancellation and `errgroup` are for.

It has **no external dependencies** — standard library and ffmpeg. That is
not a goal in itself, but it is worth noticing when it happens: there is no
`go.sum`, nothing to audit, and nothing that can be yanked.

## Part 2 — why everything is re-encoded

The threat model asks for it, and this is where it is paid. **The bytes a
user uploaded are never served.** What listeners get is output ffmpeg wrote
from scratch, so a polyglot file, a malformed container or a crafted header
never reaches a browser. The security property is a side effect of a thing
we wanted anyway, which is the best kind.

Probing happens first, because the cheapest way to survive a hostile upload
is to spend as little as possible deciding to reject it:

| Refused | Why |
|---|---|
| No audio stream | Not a song |
| A video stream that is not cover art | A music service that quietly accepts video is a video service with extra steps |
| Shorter than 1 s, longer than 30 min | A duration cap is a disk-space cap |
| Unreadable duration | If ffprobe cannot say how long it is, nothing downstream can size anything |

ffprobe's own error text is **not** handed to the user: it can quote parts of
the file.

## Part 3 — the ladder and the key layout

Three qualities, four-second segments ([ADR-0016](adr/0016-segment-length-remeasured.md)).

```
tracks/7f/7f3a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90/128/index.m3u8
tracks/7f/7f3a9c1e-.../128/s0000.ts
```

The first two characters of the id come before the id itself. ADR-0006 asked
for this and here is where it is paid: a flat prefix holding a million
objects lists slowly, and on real S3 it lands on one partition.

Measured on a two-minute track:

| Quality | Segments | Stored |
|---|---|---|
| 64k | 31 | 1.0 MiB |
| 128k | 31 | 2.0 MiB |
| 256k | 31 | 3.8 MiB |

Thirty-one, not thirty: 120 s at 4 s leaves a remainder, and the last segment
is short. A test asserts the count rather than assuming it, and another
asserts the sizes grow with bitrate — without that, ffmpeg ignoring `-b:a`
would produce three identical ladders and every other assertion would still
pass.

## Part 4 — storage is behind a port, and only one side of it is real

`Store` has four methods: `Put`, `Get`, `Exists`, `Delete`. Narrow on
purpose — an interface wide enough to express everything S3 can do is an
interface nothing else can implement.

**The filesystem adapter is written and tested.** It is not a stub: writes go
to a temporary file and are renamed into place, so a reader never sees half a
segment — the guarantee a bucket gives for free and `os.Create` does not. Its
tests include the path-traversal cases, because a storage key is
attacker-shaped data the moment uploads exist.

**There is no S3 adapter, and after 2026-12-12 there is no MinIO either.**
The open-source MinIO server was archived upstream — the download now returns
410 with a notice saying it receives no security updates — so the filesystem
store is the store, by decision rather than by circumstance
([ADR-0020](adr/0020-object-storage.md)). Rented S3 becomes a real option at
week 8, when there is a server and a bucket to write the adapter against.

Worth noticing what the port bought. It was written for an ordinary reason —
a bucket is awkward in development — and the payoff arrived from a direction
nobody was watching: the store it was abstracting over ceased to exist, and
nothing above it had to change.

## Part 5 — what is verified, and how

| Claim | How it was checked |
|---|---|
| Probing accepts audio and refuses text, video and 0.3 s files | Go tests, real ffprobe |
| The ladder produces three renditions, 4 s segments, correct counts | Go tests, real ffmpeg |
| Higher bitrate means more bytes | Go test comparing the three |
| Every segment the playlist names is actually stored | Go test reading the playlist back |
| Keys cannot escape the storage root | Go test with `../`, absolute and empty keys |
| **The output plays** | A real two-minute track through the worker, then `hls.js` in Chromium: 120.02 s reported, playback advanced, a seek to 95.5 s landed and kept going |

The last row is the one that matters. Files on a disk are not music.

## Part 6 — serving it

`cmd/mediad` is the media origin. It serves nothing without a valid
signature ([ADR-0017](adr/0017-signed-playlists.md)).

A playlist is **rewritten on the way out**: the stored manifest holds bare
names (`s0000.ts`), and each one leaves with its own signature and the same
expiry as the playlist that named it. Segments that outlived their manifest
would be a quieter version of no expiry at all.

Three things the implementation gets right, each because getting it wrong is
silent:

**The signature is checked before the object is looked up.** Checking
existence first would make this a way for a stranger to ask which tracks
exist. A missing key and a present one answer identically without a valid
signature.

**Expiries are rounded to the hour.** A signature covers the expiry, so
signing `now + 6h` on every request gives every listener a different URL for
the same segment — and a CDN keyed on the URL then caches nothing. The
capacity model assumes 80–90% of segment requests never reach us; with
per-request expiries that number is zero, and the first anyone hears of it is
the bill. Links now live six to seven hours instead of exactly six, and
everyone asking within the same hour gets byte-identical URLs.

**`Access-Control-Allow-Origin: *`, not the requesting origin.** Media sit on
their own host, so every fetch from the app is cross-origin. Reflecting the
origin would mean `Vary: Origin`, which splits one cached segment into one
copy per site — the same cache problem by another route. Narrowing it would
protect nothing anyway: the signed URL *is* the capability, and anyone
holding one can fetch it with curl.

That last one was found by trying it. The unit tests passed, the playlist
was correct, and hls.js reported `manifestLoadError` — a network error that
was really a policy one.

| Verified | How |
|---|---|
| An unsigned request is refused | Go test, and `curl` against the running server: 403 |
| A signature for one key does not open another | Go test |
| A rewritten expiry is refused | Go test |
| Every segment of a real transcoded track is fetchable | Go test: transcode, serve, fetch each line of the manifest |
| **A signed playlist plays in a browser** | Chromium with `hls.js`, cross-origin: 120.02 s, seek to 70 s landed, 19 requests, all 200 |

## Part 7 — accepting the upload

`POST /uploads` on `catalog-svc`. It is internal: the BFF authenticates and
forwards the user's id in a header, because the BFF forwards an identity and
never a permission.

**The order of the two writes is chosen, not incidental.** The bytes are
stored first and the row second. Storing first can leave an object nobody
references, which a sweep collects. Recording first can leave a row pointing
at nothing, which is a worker that fails forever on a file that was never
there. If the row fails, the object is deleted on the way out.

The row and its outbox event go in **one transaction** — the point of
[ADR-0007](adr/0007-transactional-outbox.md). There is no instant where the
upload exists and nothing has been told about it, and none where an event
names a row that rolled back.

**Nothing is taken without a licence**, and what somebody else made needs the page
it was taken from as well. Both go with the upload to its track, and from there to
wherever it is played ([ADR-0034](adr/0034-every-track-says-on-what-terms-it-is-here.md)).

The size cap is applied **while reading**, not after. `Content-Length` is a
claim; the reader stops at the limit either way.

That is a file in one request, which is how a terminal sends one. **From outside
it comes in parts**: `POST /api/v1/uploads` on the BFF says what it is and how big,
and `PUT /api/v1/uploads/{id}/parts/{n}` brings five megabytes of it at a time. A
connection that breaks costs the part that was on its way. The server says which
parts it has and what their checksums are, and the page `/upload` sends the rest,
by itself or after somebody has chosen the file again. Why it goes this way is
[ADR-0032](adr/0032-a-file-goes-through-the-bff.md) and
[ADR-0033](adr/0033-a-file-comes-in-parts.md). Who may is `UPLOADERS`.

**What is transcoded is not heard yet.** Unless its uploader is one of
`TRUSTED_UPLOADERS`, the track waits for a moderator
([ADR-0035](adr/0035-a-moderator-listens-first.md)).

One thing worth copying elsewhere: **the storage key contains the row's id.**
The first version generated a uuid for the key and let Postgres generate
another for the row, which worked perfectly and meant a stray object could
not be traced back to its upload by name. That is an hour lost at three in
the morning, so there is now one id and a test that says so.

| Verified | How |
|---|---|
| A 21 MB upload arrives byte-identical | `curl` against the running service, compared with `stat` |
| Row and outbox event appear together | Go test against real Postgres, counting both |
| The response never says where the bytes live | Go test grepping the body for the key |
| An unknown or malformed uploader is refused | Go test, three shapes including `' or 1=1 --` |
| A body over the cap is refused and nothing is kept | Go test asserting zero rows afterwards |
| A failed upload cannot be recorded without a reason | Go test: the check constraint refuses it |
| A file that takes longer than the server's patience is still answered | Go test with a slow body, and 200 MB in 40 s through Next, the BFF and catalogd |
| Parts in any order, one of them wrong at first, are the file that was sent | Go test: cut up, sent backwards, and published by the real worker |
| The last two parts at once make it work once | Go test, twenty rounds, counting the events |
| A line that breaks costs one part, and a page that is closed no more | Chromium, taken offline and reloaded in the third part of three |
| A sender who goes away in the middle leaves nothing behind | TypeScript test over real sockets: the connection onwards breaks and does not end |

## Part 8 — publishing

An upload is bytes with a title. A track is a row somebody can play. Part 8
is the step between them, and it is the first piece of Earshot where two
services have to agree about something.

### Who does what

```
catalog-svc                         media-worker
-----------                         ------------
POST /uploads
  store bytes + row + outbox event
                    <-- POST /internal/work/claim
  claim one row, mark the event sent
                        --> probe, transcode, store 3 ladders
                    <-- POST /internal/uploads/{id}/published
  artist + album + track + performer
  + renditions + upload status + event
  (one transaction)
                        --> or /failed, with a reason
```

**There is no queue yet.** The worker asks for work; catalog hands out one
row. That is a deliberate stand-in for the broker, not a design: when
Redpanda is reachable, the three `/internal` endpoints go away and the
worker's processing stays exactly as it is. The seam is the HTTP call, so
only the seam has to change.

### Claiming is the interesting part

Two workers asking at the same moment must not get the same upload. The
claim is one statement:

```sql
update catalog.uploads set status = 'transcoding'
 where id = (select id from catalog.uploads
              where status = 'received'
              order by created_at
              limit 1
              for update skip locked)
```

`for update skip locked` is the whole trick: a worker whose candidate row is
already locked by another transaction *skips it* and takes the next one
instead of waiting behind it. Without `skip locked` the workers queue up and
the second one gets the same row the moment the first commits; with it, each
row goes to exactly one worker and nobody blocks. The outbox event is marked
sent in the same transaction, so a claim and its delivery cannot disagree.

### One id, not two

The worker has to lay out `tracks/<id>/128/index.m3u8` **before any track row
exists** — the files are written first, and only a finished transcode is
worth a row. So the id is minted in the worker and carried to catalog in the
`published` call, which inserts the track with that exact id.

The first version let the worker mint one id for the storage layout and
Postgres generate another for the row. Everything passed. The track was
simply unplayable: the row said `810c05e…` and the audio sat under
`3a5160c…`. The end-to-end test caught it by checking that the playlist key
contains the track id — the one assertion that compares the two halves. The
endpoint now refuses a `published` report with no id, because without it the
rows describe a track whose audio is somewhere else.

This is the same mistake as the one at the end of Part 7, made a second time
in a different place. **Any time a thing is written in two systems, one of
them mints the id and the other is told.**

### Publishing is one transaction

Artist (looked up or created), album (`kind = 'single'`, because a single is
an album of one track and no screen then carries a special case), track,
performer link, every rendition row, the upload's new status and the
`TrackPublished` event — all in one transaction. A half-created track is
worse than none: nothing reports it, and the catalogue holds rows no query
can make sense of.

Publishing twice is refused by the claim itself: only an upload in
`transcoding` can be published, so a retried report gets `409` instead of
making a second track from one set of bytes.

**An upload can say which album it is on, and its number there** (`album` and
`position`, both or neither). The album is made by whichever of its tracks is
published first and found by the rest, by name among its artist's, under the
same lock that keeps an artist from being made twice. The number is said and not
counted: workers finish in any order, short files before long ones, so "the next
free place" would be whoever won. Two tracks with one number is a failed upload
with that as its reason. Moving the second one to the end would leave an album
out of order where nobody looks.

**A worker that is stopped halfway says nothing**, so an upload that has been
worked on for fifteen minutes is given to the next one that asks. A worker gives
up on a file after ten, so two are never at the same one.

### Failure has to be recorded

A worker that fails and says nothing leaves an upload that will never finish
and never fail — the worst outcome available, because nothing is wrong and
nothing happens. `/failed` requires a reason; the check constraint refuses a
row without one.

The reason is shown to whoever sent the file, so it is about the file: not one of
the four formats, too short, a number on the album that is taken. Anything else is
"Something went wrong", and the details are in the worker's log.

| Verified | How |
|---|---|
| Five uploads, eight workers, each claimed exactly once | Go test against real Postgres, counting claims |
| A claim marks its outbox event delivered | Go test reading the event row |
| Publishing builds artist, album, track, performer and 3 renditions | Go test asserting every row |
| The row takes the id the media is stored under | Go test comparing the echoed id with the one sent |
| A report without that id is refused | Go test, three shapes (absent, empty, malformed) |
| An upload cannot be published twice | Go test: second report is 409, one track exists |
| Six tracks finished at once by somebody new make one artist and one album | Go test, ten rounds |
| An album is in its own order, whatever order it arrived in | Go test, and a browser playing one |
| A failure cannot be recorded without a reason | Go test at the endpoint and at the constraint |
| **The whole path, nothing stubbed** | Go test: real wav, real ffmpeg, real catalog over HTTP, real Postgres — upload in, published track with 3 playable ladders out |
| A published track plays in a browser | Chromium + hls.js against the signed playlist: 12.03 s duration, 4 s played, seek to 10 s resumed at 11.4 s |

### Running it

```bash
export DATABASE_URL=postgres://earshot:earshot_dev_only@127.0.0.1:5432/earshot
export MEDIA_ROOT=./media MEDIA_SIGNING_SECRET=$(openssl rand -hex 32)

go run ./services/catalog/cmd/catalogd          # :4003
go run ./services/media-worker/cmd/mediad       # :4002
go run ./services/media-worker/cmd/worker -loop # takes work until stopped

curl -X POST "http://127.0.0.1:4003/uploads?title=Qurultoy&artist=Nazira&licence=CC-BY-4.0" \
     -H "X-Earshot-User: $(uuidgen)" --data-binary @song.wav

go run ./services/media-worker/cmd/worker -link tracks/xx/<track-id>/128/index.m3u8
```

## Part 9 — reading it back, and playing it

A published track nobody can find is not a feature. Part 9 is the read path:
the listing, the track, and the ticket that turns a row into sound.

### Three endpoints

```
GET /tracks            newest first, keyset pagination
GET /tracks/{id}       one track, with its album and performers
GET /tracks/{id}/playback   a signed playlist URL and when it dies
```

All three live on catalog-svc and all three are reached through the BFF,
which authenticates and shapes but owns no rule of its own.

**Browsing is open; playing is not.** Anyone may see what is in the
catalogue — that is a shop window, and an app that demands an account before
showing one gets no users. A ticket is different: it is bandwidth, and
bandwidth is a bill. The contract said this before the code did (`401` on
the ticket, not on the listing).

### Why `/tracks` exists when `/search` is in the contract

`/search` reads the search projection, which is built from the event log and
is therefore a moment behind the catalogue. Handing that to somebody who has
just uploaded a file and wants to hear it is the wrong answer. `/tracks`
reads the catalogue directly, so a track appears the moment it is published.
They are different questions and they deserve different endpoints.

### Keyset pagination, not OFFSET

```sql
where (t.published_at, t.id) < ($2, $3)
order by t.published_at desc, t.id desc
limit $1
```

`OFFSET 1000` makes the database walk and discard a thousand rows, so page
50 costs fifty times page 1. Worse, it is *wrong* on a moving list: publish
a track while somebody is paging and every later page shifts by one — they
see a row twice and never see another.

A cursor says "everything after this exact row". Same cost at any depth, and
nothing is skipped or repeated.

**The id in the cursor is not decoration.** Two tracks published in the same
transaction share `published_at` to the microsecond, and a cursor on the
timestamp alone cannot tell them apart: the next page starts in an arbitrary
place. There is a test that publishes four tracks in one statement and pages
through them one at a time; with the id removed from the comparison it finds
one of four.

The cursor is base64 of a private format. It is opaque by contract, so the
format can change and only cursors in flight break.

### The ticket

catalog-svc signs it, because catalog owns the rendition keys — the
reasoning, and the one thing that would move the job elsewhere, is in
[ADR-0021](adr/0021-who-mints-the-playback-ticket.md).

```json
{
  "trackId": "810c05ef-…",
  "playlistUrl": "http://127.0.0.1:4002/media/tracks/81/810c05ef-…/128/index.m3u8?exp=1797116400&sig=Tas8…",
  "expiresAt": "2026-12-12T23:00:00Z",
  "renditions": [{"bitrateKbps": 64, "segmentSeconds": 4}, …]
}
```

128k is what a cold start gets: good enough to keep, cheap enough to
abandon. The expiry is **on the hour**, never six hours from this instant,
so two listeners starting the same track in the same hour get byte-identical
URLs and a CDN can cache them. A per-request expiry would hand every
listener their own cache key and defeat the cache entirely.

### No key ever reaches a browser

The wire shapes are written out by hand rather than tagged onto the database
structs. That is the whole defence: adding a column cannot leak it, because
nothing serialises the row. A `playlist_key` in a response is a permanent URL
in waiting, and the point of ADR-0017 is that clients get signed URLs that
expire.

### The page

`/listen` lists what is published and plays it with hls.js, loaded on demand
— about 120 KiB that a visitor who only browses should never pay for. Safari
plays HLS natively and hls.js refuses to run there, so the native path is
not a fallback: it is the only path on iOS, which is half the phones a music
app meets.

| Verified | How |
|---|---|
| The listing shows a published track whole, and hides an unfinished one | Go test against real Postgres |
| No storage key in any response | Go test grepping the body |
| Five tracks, two per page, each seen exactly once | Go test paging to the end |
| Four tracks published in the same instant all appear | Go test; fails with 1 of 4 if the cursor drops the id |
| A mangled cursor or an absurd limit is 422, not 500 | Go test, five shapes |
| An unknown id and a malformed one both 404 | Go test — telling them apart tells a stranger which ids exist |
| The ticket's URL is one mediad accepts | Go test signing here and verifying with mediad's own verifier |
| The signature is bound to its key | Go test: another key with the same signature is refused |
| The expiry is on the hour, and six-ish hours away | Go test reading the clock |
| An unconfigured server refuses to mint rather than hand out a URL nothing can verify | Go test |
| The BFF forwards cursor and limit, and refuses a limit nobody meant | Node test, 422 on 0, 101 and "lots" |
| Playing without a session is refused, and catalog is never even asked | Node test asserting the fake was not called |
| **A stranger sees the catalogue, is refused playback in words, signs up, and hears audio** | Chromium against the whole stack: `currentTime` passes 1 s on audio ffmpeg encoded |

## Part 10 — next

1. **The outbox relay**, once there is a broker to publish to. The three
   `/internal` endpoints are what it replaces.
2. **Serving media in dev through one origin** (Caddy or the BFF), so the
   web app does not talk to `:4002` directly.
3. **An S3 adapter** behind the storage port, and backups (week 8).
4. **The room player**, where position is shared and a 403 on an expired
   signature becomes `expired → refetch → resume` rather than a message.
