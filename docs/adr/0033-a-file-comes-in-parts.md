# ADR-0033: A file comes in parts, and the server says which are there

**Status:** Proposed · **Date:** 2027-01-02 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Changes:** [ADR-0032](0032-a-file-goes-through-the-bff.md), under which a file
was one request

## Context

docs/08 has it as a must that a dropped connection does not restart a 40 MB file.
It did, and there was worse: `next start` ends any request after five minutes, so
at less than 1.1 Mbit/s such a file could not be sent at all, however good the
connection.

## Options considered

| | | Why not |
|---|---|---|
| **A. Parts of one size, each its own request and its own object** ⭐ | What is there is a list. Any pod takes any part. A bucket has the same under the name of multipart upload | A hundred small objects for a big file |
| B. One file that grows, sent on from an offset (the tus protocol) | A standard, with clients for it | Needs a file that can be added to, by one writer at a time. A bucket has none, and two pods would need a lock |
| C. Wait for the bucket, and let S3 do it | Nothing to build | There is no bucket, and this is a must |

## Decision

**A.**

- **`POST /uploads` says what it is and how big, and has no file in it.** Then
  `PUT /uploads/{id}/parts/{n}`, in any order, as often as it takes. The last one
  that was missing makes it work for the worker, in the same transaction.
- **Five megabytes each.** That is what a break can cost: 42 s on a megabit. Each
  part has Next's five minutes to itself, so 140 kbit/s is enough. And it is the
  least that S3 takes as a part.
- **A part is there whole or not at all.** Its length is known beforehand and it
  is counted. What to do about a connection that broke is always the same: send
  that part again.
- **The server keeps a checksum of each, and the sender compares.** A browser
  cannot keep hold of a file when its page is closed, so somebody has to choose it
  again, and a song exported a second time has the same name and the same length.
  Whatever differs is sent again. Two songs cannot become one.
- **Sent again is another object.** The row says which one counts, and the other is
  deleted. A late copy of a part cannot change a file that a worker is reading.
- **Nobody puts the parts together.** The worker copies the file to its own disk
  anyway, and reads them one after the other as it does.
- **The browser goes on by itself**: after a second, then two, up to thirty, or as
  soon as there is a network. Thirty seconds without progress is a break as well.
  It sends one part at a time, since two would share the same line.
- **What nobody comes back to is deleted after a week**, by catalogd, and its
  uploader can discard it before.
- In one piece is still possible on catalogd's own port, for a terminal.

## What was measured

10 MB at 30 kB/s through Next, in two parts: all there after 342 s. As one request
it was cut off at 303 s.

In Chrome, a file of three parts: the line cut during the third and restored, and
then the page reloaded during it. The first two were sent once each.

## Consequences

- An access token can run out while a part is on its way. The BFF lets it come to
  its end before it says so, or the browser would see a broken line and try for
  ever with the same token. That part is sent twice.
- A page that came over plain http, other than from localhost, has no way to work
  out a checksum, and sends everything again after a reload.
- Nothing limits how many uploads one person begins, or how much they leave lying
  for a week. They are people who were invited.
- The worker and catalogd have to be updated together: what a worker is given is
  now a list of keys.

**What would change this decision:** object storage with presigned addresses. The
parts and the checksums stay, and the bytes stop coming through us.
