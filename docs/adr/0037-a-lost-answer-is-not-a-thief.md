# ADR-0037: A lost answer is not a thief

**Status:** Proposed · **Date:** 2027-01-02 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it. It loosens a
security rule, so argue with this one first
**Follows:** [docs/09](../09-threat-model.md), where a refresh token that comes back
after it was spent ends the session

## Context

A refresh token is good once. If it comes back, somebody has a copy, and since there is
no telling who, both are signed out.

A page that is reloaded while it trades its token never sees the answer. The server has
spent the token, the browser still has it, and comes back with it. **Whoever reloaded at
the wrong moment was signed out.** The browser suites found it: the sessions they lost had
been ended 50 to 200 ms after a trade. So would anybody going into a tunnel.

## Options considered

| | | Why not |
|---|---|---|
| A. Leave it | The strictest | People are signed out for reloading, and a detector that mostly reports reloads is not read |
| B. The old token is good for 30 seconds more | The usual one. Simple | Two live tokens in one family. A thief with the old one gets a session beside its owner's, and nothing ever shows it |
| **C. The old token is answered again, while nobody has come with the answer** ⭐ | One live token, always. A thief is still found | A column that says which token a token was the answer to |
| D. Answer a repeated request with the same token again | Nothing is spent twice | The token would have to be kept where it can be read, and today only its hash is |

## Decision

**C, for 30 seconds.**

- The answer that got lost is **spent** when another is given. If it was not lost but in
  somebody's hands, they come with it when their 15 minutes are over, and that ends the
  session for both. So a thief who is quick is found as before, by the owner coming back.
- Once anybody has come with the answer, the old token is a replay at once, whatever the
  time.
- **Tabs take turns** (`navigator.locks`), since they share the cookie. Two requests at
  the same moment are otherwise the same case: both are answered, one answer is good.
- **The trade is one SQL statement.** It was `begin … commit` sent to a connection pool,
  which sends each of them to whichever connection is free. With 220 trades at once, up
  to 94 that had been answered were not in the database afterwards, and their owners
  would have been signed out. The tests ran on a single connection and could not see it;
  now they run on a pool, as the service does.

## Consequences

- Within those 30 seconds a thief with the old token gets in, where before both were
  signed out at once. They stay until the owner next trades a token: 15 minutes with the
  page open, and until they come back otherwise.
- Over plain http from another machine there is no `navigator.locks`, and two tabs can
  keep the answer that is not good. That is development only.

## What would change this decision

- **Tokens bound to the browser that has them** (DPoP, device-bound sessions). A copy is
  then worth nothing, and the whole question goes away.
