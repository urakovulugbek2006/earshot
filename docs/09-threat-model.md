# Threat model

Security was week 7 in the original plan. That was a mistake, and it is worth
saying why out loud: a threat model written in week 7 finds the holes you built
in during week 2, when they are expensive to close. The model belongs here, at
the front, where it still changes decisions.

This document is not a checklist. It is a **method** applied to the C4 Level 2
drawing in [`02-architecture-c4.md`](02-architecture-c4.md), and the method is
the transferable part.

---

## Part 1 — the vocabulary

| Term | Plain meaning |
|---|---|
| **Asset** | Something worth stealing or breaking. Not a server — a *thing of value*: a password, an audio master, a play count |
| **Attack surface** | Every place input from outside reaches your code. Each endpoint, each queue consumer, each file upload |
| **Trust boundary** | A line where data crosses from somewhere you do not control into somewhere you do. **Every security bug lives on one of these lines** |
| **Threat** | A sentence of the form *"an attacker who can X achieves Y."* If you cannot write that sentence, you do not have a threat, you have a worry |
| **Control** | The specific thing that stops it. A control you cannot test is a wish |
| **Defence in depth** | Assume one control fails. What is behind it? |
| **Least privilege** | Every component gets the narrowest access that lets it work. The analytics service has no business reading `identity.users` |
| **Confused deputy** | A trusted component is tricked into using its privileges on an attacker's behalf. Our BFF is a deputy: it holds the session and calls everything |
| **STRIDE** | Six prompts to run over a boundary so you stop guessing: **S**poofing, **T**ampering, **R**epudiation, **I**nformation disclosure, **D**enial of service, **E**levation of privilege |

**The method**: take your L2 diagram, draw a dashed line at every trust
boundary, and run STRIDE at each line. Six questions × seven lines = 42
prompts. Most will be "not applicable here". The three that make you
uncomfortable are the document.

---

## Part 2 — what is actually worth protecting

Ranked by what hurts most, which is not the same as what is most likely.

| # | Asset | Loss if it goes | Who wants it |
|---|---|---|---|
| 1 | **Audio masters** (uploaded originals in object storage) | This is the one that ends a music app. Serving someone's unlicensed master is a legal event, not an incident | Content scrapers, bulk downloaders |
| 2 | **Credentials and sessions** | Account takeover. Compounding: a stolen session becomes a stolen upload permission | Credential stuffers, phishers |
| 3 | **Signed media URLs** | Leeching — someone embeds our bandwidth in their site. Cheap to exploit, directly costs money | Anyone with a link |
| 4 | **Room state** | Griefing. One person hijacks the queue of a room of 40 people. Not a breach; still the reason people leave | Trolls |
| 5 | **Play events** | Inflated counts. They are shown publicly now, so it matters: a play is thirty seconds of the server's time and not the player's word ([ADR-0030](adr/0030-a-play-is-thirty-seconds-heard.md)), and matters enormously if royalties are ever attached | Artists gaming the chart |

Note what is *not* on the list: there is no payment data, no PII beyond an email
address, no private messages. That is a scope decision from
[`01-scope.md`](01-scope.md) paying a security dividend — **the cheapest way to
protect data is not to hold it.**

---

## Part 3 — the boundaries, and STRIDE on each

```
   [browser] ══1══> [ Caddy ] ══2══> [ BFF ] ══3══> [ 5 services ]
                       │                                 │
                       ╚══4══> [ object storage ]        ╚══5══> [ Postgres / Redis ]
                                       ▲
   [uploader] ══6══> [ media-worker ] ══╝
```

### Boundary 1 — browser → edge (the only public door)

| | Threat | Control | Status |
|---|---|---|---|
| **S** | Credential stuffing with a leaked password list | Rate limit per IP *and* per email ([ADR-0036](adr/0036-how-much-one-person-may-ask-for.md)); argon2id makes each guess expensive | ✅ |
| **T** | Attacker modifies a request in flight | TLS, HSTS, no mixed content | ⬜ week 8 |
| **R** | "I never skipped that track" / "I never uploaded that" | Append-only event log with actor + timestamp (the outbox from ADR-0007 gives this for free) | ✅ designed |
| **I** | XSS steals the session | Refresh token in an **httpOnly** cookie so JavaScript cannot read it; strict CSP ([ADR-0036](adr/0036-how-much-one-person-may-ask-for.md)); React escapes by default | ✅ |
| **D** | Request flood | Token bucket in Redis at the BFF; connection cap at Caddy | ✅ bucket; ⬜ cap, and a limit on pages, which do not come by the BFF, week 8 |
| **E** | A normal user reaches an admin action | Every endpoint checks authorisation *in the use case*, never only in the controller. Reviewing uploads is not behind this door at all: catalogd serves it on an address of its own, inside WireGuard, with a password per moderator ([ADR-0035](adr/0035-a-moderator-listens-first.md)) | ✅ pattern set; ⬜ WireGuard, week 8 |

### Boundary 2 — edge → BFF

The edge terminates TLS, so the BFF never sees the real client IP unless the
proxy forwards it. **Rate limiting on the wrong IP limits the proxy, i.e.
everybody.** Trust `X-Forwarded-For` only from the proxy's own address, and
strip it from anything arriving from elsewhere.

### Boundary 3 — BFF → services (the confused deputy)

The BFF is the only component that holds a user session and can call every
service. That makes it the most interesting target in the system.

The rule, and it is the important one: **the BFF forwards an identity, never a
permission.** It passes "this is user 7". It never passes "this user may delete
playlist 3" — the service decides that itself, because the service owns the
data. A BFF that decides permissions can be talked into deciding wrongly.

### Boundary 4/6 — media

| Threat | Control |
|---|---|
| Upload of a crafted file that exploits the decoder | **Re-encode everything.** The worker already transcodes to HLS/AAC — so the original is never served, and a polyglot or malformed container dies in ffmpeg instead of in a user's browser. The security property is free |
| `Content-Type: audio/mpeg` on a file that is not audio | Nobody looks at the declared type. ffmpeg goes by the content, and is allowed four formats |
| A playlist uploaded as a song, naming files on the worker or addresses inside the network for ffmpeg to open and publish | The same list of formats, and no protocol but `file` |
| Half a file, from a connection that broke, published as a whole one | The BFF breaks the connection onwards instead of ending it ([ADR-0032](adr/0032-a-file-goes-through-the-bff.md)) |
| Upload bomb (10 GB "song") | Hard size cap before the body is read, plus a duration cap after probe |
| Segment leeching | See decision S1 below |

### Boundary 5 — services → stores

One Postgres, one schema per service, **no cross-schema reads**
([ADR-0005](adr/0005-service-decomposition.md)). Today that is enforced by
discipline. It should be enforced by the database: one Postgres **role** per
service, with `grant usage` only on its own schema. Then "no cross-schema
reads" stops being a rule people remember and becomes an error message.

---

## Part 4 — decisions you need to make

### S1 — how media URLs are protected  *(decided: option A — [ADR-0017](adr/0017-signed-playlists.md))*

| Option | How it works | Cost |
|---|---|---|
| **A. Signed playlist, pre-signed segments** ⭐ | Playlist request is authenticated; the generated `.m3u8` contains segment URLs each signed with the same short expiry | One signing pass per playlist. Works with any CDN. Standard practice |
| B. Signed cookie | Cookie scoped to the media path; CDN validates it | Needs media served from the same site; fiddly across subdomains |
| C. No protection | Obscure URLs only | Free, and wrong — a shared link is permanent |

**Chosen: A**, six-hour expiry — [ADR-0017](adr/0017-signed-playlists.md). A
playlist is ~30 lines of text we generate anyway, so signing the segments while
we write it costs nothing. The deciding factor against B was that a cookie ties
media to the app's own domain, and the capacity plan expects media to move to a
CDN domain later.

### S2 — service-to-service authentication  *(blocks week 7)*

| Option | What it buys | Cost |
|---|---|---|
| **A. Network isolation only** ⭐ | Services are unreachable from outside the cluster; only the BFF is exposed | A k3s NetworkPolicy. Hours |
| B. Signed internal JWT | A stolen service pod still cannot impersonate another service | A day, plus key rotation forever |
| C. mTLS / service mesh | Encryption and identity on every hop | A week, and a mesh to operate |

**Recommendation: A.** Honestly: with five services on one node, B and C defend
against an attacker who already has code execution inside the cluster — at
which point they can read the database directly. The threat they stop is not
the threat we have. Revisit when there is a second node or a second team.
*Write that reasoning in the ADR*, because "we chose the weak option" is only
defensible when the reasoning is on record.

### S3 — where rate limiting lives

**Recommendation: BFF, in Redis, token bucket** (the algorithm is already on
the week-2 list in [`05`](05-patterns-and-algorithms.md)). It is the only
public door, it already talks to Redis, and it knows the authenticated user —
so the limit can be per-account rather than per-IP, which is the limit that
actually works against a botnet.

Separate, stricter bucket on `/auth/*`. Login is where guessing happens.

### S4 — second factor

**Recommendation: not now, TOTP as a stretch in week 7.** An app with no
payment data and no DMs does not need it, and refresh-token rotation with reuse
detection already turns a stolen token into a *detectable* event — which is
most of the value for a tenth of the work.

---

## Part 5 — what we deliberately do not do

| Not doing | Why |
|---|---|
| WAF | Pattern matching in front of code you control, when you could fix the code |
| DRM | Creative Commons catalogue. Nothing to protect, and DRM is a vendor relationship |
| Secrets manager (Vault) | k3s Secrets and a gitignored `.env`. Vault is a service to run, back up and unseal |
| Pen test / bug bounty | No users to protect yet |
| SOC 2 | No customer asking for it. The day one does, this document is the start of the answer |

---

## Part 6 — the three that will actually bite

1. **The `.env` file in a screenshot.** Not an attack — an accident. Every
   credential in this project is `*_dev_only` for exactly this reason. The
   production ones must never exist on a laptop.
2. **A dependency, not our code.** 900 lines of ours, tens of thousands of
   theirs. `pnpm audit` and `govulncheck` in CI, on every change and once a
   week, and Dependabot. It was written here in week 2 and done in week 7, and
   by then there were 80 known holes in the packages, 5 of them critical.
3. **The forgotten open port.** `docker-compose.yml` exposes Postgres on 5432
   because that is convenient in development. The day that compose file is
   copied to a server, the database is on the internet with a password that is
   literally called `earshot_dev_only`. **The production manifest must be a
   different file**, not this one with edits — see
   [`11-networking.md`](11-networking.md).
