# Architecture Decision Records

One record per significant decision. Never edit a decided ADR — supersede it with
a new one. The value is in the trail, not the current state.

Format: Context → Options → Decision → Consequences.

| # | Title | Status |
|---|---|---|
| [0001](0001-product-thesis.md) | Synchronized social listening as the product thesis | Accepted |
| [0002](0002-backend-stack.md) | Go for core services, TypeScript for BFF and identity | Accepted |
| [0003](0003-catalog-source.md) | Creative Commons seed catalog plus user uploads | Accepted |
| [0004](0004-infrastructure.md) | Docker Compose for development, k3s for production | Accepted |
| [0005](0005-service-decomposition.md) | Five services, shared Postgres with schema-per-service | Accepted |
| [0006](0006-audio-delivery.md) | HLS with AAC, three renditions, two-second segments | Rationale falsified by measurement (0016); MinIO superseded by 0020 |
| [0007](0007-transactional-outbox.md) | Transactional outbox for all event publishing | Accepted |
| [0008](0008-design-direction.md) | Direction C ("Signal") as the design system, light and dark | Superseded: palette by 0010, visual language by 0012 |
| [0009](0009-timurid-palette.md) | Timurid turquoise as the brand colour | Superseded by 0010 |
| [0010](0010-magenta-palette.md) | Magenta as the brand colour | Superseded by 0013 |
| [0011](0011-rooms-first-ia.md) | Rooms-first information architecture | Accepted |
| [0012](0012-instrument-visual-language.md) | Instrument visual language, dark primary | Accepted |
| [0013](0013-direction-a-night-palette.md) | Direction A's night palette, cyan accent | Superseded by 0014 |
| [0014](0014-violet-tinted-grounds.md) | Violet accent on accent-tinted grounds | Accepted; grounds superseded by 0015 |
| [0015](0015-violet-grounds.md) | Violet grounds, and no white in the system | Accepted |
| [0016](0016-segment-length-remeasured.md) | Segment length re-decided after measurement — four seconds | Accepted |
| [0017](0017-signed-playlists.md) | Signed playlists with pre-signed segments, six-hour expiry | Accepted |
| [0018](0018-social-owns-the-library.md) | `social-svc` owns the library: playlists, likes, follows | Accepted |
| [0019](0019-fastify-not-nest.md) | Fastify for the TypeScript HTTP layer, not NestJS | Accepted |
| [0020](0020-object-storage.md) | Media on the filesystem behind the storage port — MinIO was archived upstream | Accepted |
| [0021](0021-who-mints-the-playback-ticket.md) | catalog-svc mints the playback ticket, because it owns the rendition keys | Accepted |
| [0022](0022-the-sync-socket-skips-the-bff.md) | The room socket goes straight to social-svc, carrying a short-lived ticket | Accepted |
| [0023](0023-the-room-outlives-its-last-listener.md) | An empty room is kept for a minute, so a dropped socket is not a lost room | Accepted |
| [0024](0024-the-owner-and-the-controls-are-different-people.md) | The owner of a room and whoever holds its controls are different things, so the controls can migrate | Proposed |
| [0025](0025-rooms-live-in-redis-so-a-second-pod-can-serve-them.md) | A room lives in Redis, so that a second pod can serve it | Proposed |
| [0026](0026-the-bff-joins-the-library-to-the-catalogue.md) | The BFF joins the library to the catalogue, because neither may read the other | Proposed |
| [0027](0027-each-service-indexes-its-own-things.md) | Each service puts its own things in the search index, from its own outbox | Proposed |
| [0028](0028-one-device-plays-at-a-time.md) | One device plays at a time, and `playback-svc` says which | Proposed |
| [0029](0029-shuffle-is-a-second-order.md) | Shuffle is a second order beside the first, and `playback-svc` makes it | Proposed |
| [0030](0030-a-play-is-thirty-seconds-heard.md) | A play is thirty seconds heard, and it is counted from events | Proposed |
| [0031](0031-a-genre-is-in-the-uploaders-words.md) | A genre is in the uploader's words | Proposed |
| [0032](0032-a-file-goes-through-the-bff.md) | A file goes in through the BFF, and is its uploader's to change | Proposed |
| [0033](0033-a-file-comes-in-parts.md) | A file comes in parts, and the server says which are there | Proposed |
| [0034](0034-every-track-says-on-what-terms-it-is-here.md) | Every track says on what terms it is here, and its uploader says whose it is | Proposed |
| [0035](0035-a-moderator-listens-first.md) | A moderator listens before anybody else can, on a page that is not on the internet | Proposed |
| [0036](0036-how-much-one-person-may-ask-for.md) | How much one person may ask for, and what a page may run | Proposed |
| [0037](0037-a-lost-answer-is-not-a-thief.md) | A lost answer is not a thief: a spent refresh token is answered again for 30 seconds | Proposed |
