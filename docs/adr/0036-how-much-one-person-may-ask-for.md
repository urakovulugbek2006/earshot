# ADR-0036: How much one person may ask for, and what a page may run

**Status:** Proposed · **Date:** 2027-01-02 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows:** [docs/09](../09-threat-model.md), S3 and boundary 1

## Context

Anybody could try passwords as fast as argon2id answers, open rooms and accounts
without end, and copy the catalogue a ticket at a time. And a page ran whatever
script found its way into it: React escapes, and nothing stood behind React.

## Options considered

**Where it is counted**

| | | Why not |
|---|---|---|
| A. At the proxy | Cheapest to turn away | It does not know who is signed in, and so can only count addresses |
| **B. In the BFF, in Redis** ⭐ | Knows the account. Two BFFs count together | A round trip to Redis for each request |
| C. In each service | Closest to what costs | Five of them, and a password is checked in one that never sees an address |

**When Redis is away**

| | | Why not |
|---|---|---|
| A. Turn everybody away | Nobody gets past the limit | Music stops because a counter did |
| B. Let everybody through | Simple | Whoever can upset Redis can then try passwords |
| **C. Each BFF counts on its own** ⭐ | Never more than as many times the limit as there are BFFs | Two counters to test, which the same tests do |

**How a script of ours is told from another**

| | | Why not |
|---|---|---|
| A. `'unsafe-inline'` | Pages stay as they were built | It allows what it is there to forbid |
| **B. A number, new for every page** ⭐ | What Next supports | Every page is written when it is asked for. Ours had nothing in them but a shell |
| C. Hashes of the scripts | Pages stay as they were built | In Next only experimental |

## Decision

**B, C and B.** `services/bff/src/limits.ts`, `apps/web/middleware.ts` and
`apps/web/app/lib/policy.ts`.

| What | At once | Then | Counted by |
|---|---|---|---|
| Anything, signed in | 300 | 5 a second | account |
| Anything, not signed in | 600 | 20 a second | address |
| Wrong passwords | 10 | 1 a minute | address and email |
| | 30 | 1 in 10 s | address |
| | 100 | 1 in 36 s | email |
| New accounts | 30 | 1 a minute | address |
| Searches | 60 | 1 a second | account, or address |
| Playing a track | 100 | 1 in 6 s | account |
| Uploads begun | 30 | 1 in 2 min | account |
| Rooms opened | 20 | 1 a minute | account |

- **A right password is given back**, so an office behind one address does not use up
  its guesses by coming to work.
- **The limit on one email from everywhere gives back more in an hour than one address
  may use.** Otherwise anybody could keep somebody else out, from home and for ever.
- **An IPv6 address counts as its /64**, since whoever has one has all of them.
- **`X-Forwarded-For` is believed only from `TRUST_PROXY`.** From anybody else it is a
  way to be a new address every time. If the header comes and nothing is trusted, the
  BFF says so once in its log, because then everybody is counted as the proxy.
- **Emails are hashed in Redis.** It should not have a list of who signs in here.
- **Guests in a room's socket are not counted here.** sociald has its own limits on
  what it is sent, and a room has its own on how many are in it.
- **A page that the policy stops in the browser suites fails them.** Nothing else
  notices: the browser writes it to a console that nobody reads.
- **`style` attributes stay allowed**, for how full a bar is. One cannot read a page.

## Consequences

- An address that many share can be told to wait because of one of them. 600 at once is
  more than a school asks for, and it is a guess: nobody has used this yet.
- **Two addresses together can keep an email from signing in**, by guessing wrong at it
  all day. Whoever is signed in stays so. What would end it is letting an address that
  has signed in to that account before go first.
- **Next writes each page when it is asked for**, somewhere between 100 and 200 a second
  from one process, where 400 that were built beforehand were no trouble
  ([docs/17](../17-load-test.md)). So a flood of pages is now the cheapest one, and it
  passes by the BFF: a limit at the proxy is for week 8.
- HSTS waits for TLS (week 8), and so does the limit on connections, which is the
  proxy's.

## What would change this decision

- **Somebody is turned away who should not be.** The numbers are in one file.
- **Guessing from many addresses at many accounts**, a few each. No count here sees that;
  a list of leaked passwords at registration, or a second factor, would.
- **Redis as a cluster.** The buckets of one request would have to be on one node.
