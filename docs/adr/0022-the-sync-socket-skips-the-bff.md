# ADR-0022: the sync socket does not go through the BFF

**Status:** Accepted · **Date:** 2026-12-12 · **Decided by:** Ulugbek
**Qualifies:** [ADR-0005](0005-service-decomposition.md), where the BFF is
"the single public door", and `docs/11-networking.md` Part 2.

## Context

A listening room keeps a WebSocket open for as long as people are
listening. Over it go the clock handshake, every playback command, presence
and, later, chat. The browser has to reach *something*; the question is
what.

Everything else in Earshot goes through the BFF. It holds the session
cookie, verifies the access token and forwards an identity inward. Doing
the same for the socket means the BFF proxies every frame of the one path
in the system where milliseconds are the product.

## Options considered

| | How | Why not |
|---|---|---|
| **A. Direct to social-svc, with a ticket** ⭐ | `POST /rooms/join` through the BFF returns a short-lived signed ticket; the browser opens the socket straight to social-svc and presents it | — |
| B. The BFF proxies the socket | Keeps one public door | Every frame takes an extra hop on the latency-critical path, and the BFF -- a stateless shaper -- grows a connection per listener and a fanout problem of its own. It would have to be scaled for socket count rather than request rate |
| C. social-svc public, no ticket, access token on the socket | One less concept | The access token is a 15-minute credential for everything; handing it to a service that did not need it widens its blast radius. A room ticket can do one thing |

## Decision

**Option A.** The browser opens `wss://…/rooms/{id}/socket?ticket=…`
directly against social-svc. The ticket is minted by social-svc itself when
the BFF forwards an authenticated join, and signed with a secret only
social-svc holds.

That keeps the rule the BFF exists for: **it forwards an identity and never
a permission.** The BFF says "this is user 7"; social-svc decides whether
user 7 may open that room, and says so by minting a ticket.

The ticket signs three facts — this room, this person, until this moment —
and nothing else (`pkg/ticket`). It lives 60 seconds, because it is spent
within a second of being issued.

## Consequences

- **Two public surfaces instead of one.** That is the real cost, and it is
  paid in the threat model: social-svc's socket endpoint is now internet-
  facing and has to be treated as such — origin checks, read deadlines, and
  a ticket verified before the upgrade, so a bad connection is a `401`
  rather than a socket that opens and closes.
- **The ticket is checked against the room in the path.** A valid ticket
  for room A opens nothing in room B. There is a test for exactly that.
- **A reconnect needs a new ticket**, which costs one HTTP call through the
  BFF. With the client's backoff (500 ms doubling to 10 s, ±25% jitter) that
  is cheap, and it means a revoked member cannot reconnect on an old ticket.
  The cap is 10 s rather than the 30 s first written here because the audio
  keeps playing while the socket is gone: a long wait is a long stretch with
  nobody correcting drift.
- **In production both sit behind one ingress hostname**, so the browser
  still talks to one origin. This is a routing rule, not a second public
  address to publish.
- If the socket ever needs to know something only the BFF knows, that is
  the signal this decision was wrong. It does not today: the socket needs a
  room and a person, and the ticket carries both.
