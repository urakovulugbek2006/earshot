# ADR-0020: Media on the filesystem, behind the storage port

**Status:** Accepted · **Date:** 2026-12-12 · **Decided by:** Ulugbek
**Supersedes:** MinIO as the object store, named in
[ADR-0006](0006-audio-delivery.md) and in `docker-compose.yml`. HLS, AAC-LC
and three renditions are unchanged.

## Context

MinIO was the object store from week 0. On 2026-12-12, fetching the server
binary returned:

> **410 Gone.** The open-source MinIO Server, MinIO Client (mc) and MinIO KES
> projects are archived and no longer maintained. MinIO does not provide
> product support, security updates, or security advisories for them, and
> does not accept or process vulnerability reports concerning them.

This is not a network problem and no amount of unblocking fixes it. The
compose file was pointing `minio/minio:latest` — unpinned — at a project that
has stopped receiving security updates. An unpinned tag on an unmaintained
image is the worst combination available: it can change under you, and
nothing behind it is being fixed.

## Options considered

| | For | Against |
|---|---|---|
| **Filesystem, behind the existing port** ⭐ | Already written and tested, including the atomic-write and path-traversal cases. Costs nothing. Works today | Media live on the server's disk and are backed up as files, not replicated |
| Rented S3 (Hetzner Object Storage, R2, B2) | Media outlive the server; the adapter could be written *and verified* against a real bucket | A few euros a month, an account, and a credential — none of which exist yet |
| Garage or SeaweedFS | Self-hosted and maintained, one machine | Their builds come from GitHub Releases, unreachable from this environment: the adapter could be written and never run, which is the thing this project keeps refusing to do |

## Decision

**The filesystem store is the store, for now.** Media are written through
`storage.Store` to a directory, and served from it.

**Rented S3 is the week-8 decision, not a deferred obligation.** It happens
if and when there is a server and a bucket, and the adapter gets written then
— against a real endpoint, not from documentation.

## Rationale

The thing that makes this cheap is a decision already taken: storage sits
behind a four-method port, and nothing above it knows what is underneath. The
pipeline, the tests and the playlists are identical either way. Moving to S3
is one new file and a line of configuration.

It is worth noticing what that port bought. It was written before MinIO
turned out to be dead, for ordinary reasons — a bucket is awkward in
development. The payoff arrived from a direction nobody was looking in, which
is the usual way an interface pays.

## Consequences

- `docker-compose.yml` loses the MinIO service, its volume and its two
  environment variables. One fewer container, and one fewer unpinned tag.
- ClickHouse can have port 9000 back. It was remapped to 9009 only because
  MinIO held 9000, and `docs/10-local-setup.md` called that out as an easy
  hour to lose.
- Media must be served by something. In development that is a route on the
  BFF reading through the port; in production, Caddy with
  [ADR-0017](0017-signed-playlists.md)'s signature check in front.
- **Backups change shape.** Object storage would have been replicated by
  someone else; a directory is backed up by us. That belongs in the week-8
  backup-and-restore work, and it is now load-bearing rather than optional.
- The capacity model is unaffected: the bytes are the same bytes. What
  changes is which disk they sit on.

## What would reopen this

A second server. The moment media must be reachable from more than one
machine, a directory stops being an option and this becomes the rented-S3
decision with no alternatives worth listing.
