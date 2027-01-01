# ADR-0032: A file goes in through the BFF, and is its uploader's to change

**Status:** Proposed · **Date:** 2027-01-01 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows from:** [ADR-0003](0003-catalog-source.md), which lets only invited
people upload, and [ADR-0020](0020-object-storage-dev.md), which took away the
bucket that files were to be sent to

## Context

Music could only be put in with `curl` against a port that is not public, and
once in, nothing about it could be put right: not a title, not a genre, and it
could not be taken down. docs/00 and docs/02 have the browser sending the file
straight to object storage with a presigned address, and docs/02 makes a rule of
it: media never passes through the application. There is no object storage.

## Options considered

| How the file gets in | | Why not |
|---|---|---|
| **A. Through the BFF, which passes it on as it comes** ⭐ | One public door, one session, nothing new to run | Every byte goes through two processes of ours on its way |
| B. Straight to storage, with a presigned address | No byte goes through us, and S3 takes a file in parts, so it can be resumed | There is a directory and no bucket. This is where A goes when there is one |
| C. Straight to catalog-svc, with a ticket, as with a room's socket | One process fewer | A second public port for something that nobody waits on by the millisecond |

| Who may | | Why not |
|---|---|---|
| **A. A list in catalogd's settings** ⭐ | The service that refuses is the one that knows. Nothing to build | Adding somebody is a restart |
| B. A flag on the account | Could have a screen | Somebody has to be an administrator first, and nobody is |
| C. Anybody with an account | Nothing to say | ADR-0003: that makes a review queue a must, and there is none |

## Decision

**A, both times.**

- **`UPLOADERS` is user ids, or `*`.** catalogd does not start without it. Left
  out, it would have to mean everybody or nobody, and either is a surprise to
  whoever forgot. `.env.example` says `*`, for development. `GET /me` has the id.
- **Refused before it is sent.** The BFF asks catalog with `Expect: 100-continue`
  and sends nothing until told to. The page knows from `mayUpload` whether there
  is any point in showing the form.
- **Never half a file.** If whoever is sending goes away, the BFF breaks its
  connection to catalog instead of ending it, and catalog keeps nothing. An
  ending there would be published as a shorter song.
- **The uploader changes the track, and nobody else.** The title, the genres, and
  whether it is there at all. The question that finds the upload has the user in
  it, so somebody else's is not found.
- **Not the artist, and not the album.** Another artist is another page, with
  followers, and another album is another order of tracks. Hide it and send it
  again.
- **Hiding is `withdrawn_at`**, which the lists already looked at. Now so does the
  playback ticket, which did not: whoever had the track in a playlist could go on
  playing it. It comes back where it was and not at the top.
- **What failed is said to its uploader** only as far as it is about the file. The
  rest is in the worker's log, since what ffmpeg says can have our paths in it.
- **Only four kinds of file are opened.** ffmpeg left to guess follows playlists,
  and an uploaded playlist is a list of files on the worker's disk to publish. The
  6.1 that this was tried with turns them away by itself; older ones followed them.
- **A worker that stops halfway** is found out after fifteen minutes, and another
  one starts over. Until then the page would have said "Processing" for ever.

## What was measured

A 200 MB file at 5 MB/s, through Next, the BFF and catalogd on one machine: 40 s,
and the BFF took 16 MB more memory than when it was idle. That the whole way
outlasts catalogd's 30 s for answering had to be seen to: before, such a file was
taken and its sender got no answer.

## Consequences

- **A dropped connection starts the file again.** docs/08 has resumable uploads as
  a must, and they are not built. They come with B.
- Nobody confirms that the music is theirs, and no track says its licence.
  ADR-0003 calls both non-negotiable before this is open to people we do not know.
- Hiding a track does not stop whoever is listening to it: a ticket lives for up
  to seven hours and is not asked about again. Nor does it delete the file.
- **A file has five minutes to get here.** `next start` passes `/api` on to the
  BFF, and Node's server under it ends any request at 300 s: measured, a 408 after
  303 s. That is 40 MB at 1.1 Mbit/s, which a bad phone connection does not have.
  Next has no setting for it. In production `/api` should go to the BFF without
  passing through Next; what is left then is catalogd's ten minutes.

**What would change this decision:** object storage, for how the file gets in. An
administrator, for who may.
