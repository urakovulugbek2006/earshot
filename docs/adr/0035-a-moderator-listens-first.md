# ADR-0035: A moderator listens before anybody else can, on a page that is not on the internet

**Status:** Proposed · **Date:** 2027-01-02 · **Decided by:** written by Claude
while continuing the project with Ulugbek, who has not reviewed it — argue
with it before building on it
**Follows:** [ADR-0003](0003-catalog-source.md), which makes a review queue a must
once uploads are open to the public, and
[ADR-0034](0034-every-track-says-on-what-terms-it-is-here.md), where an uploader
says whose a track is and nobody checks

## Context

Whatever somebody sent was heard as soon as it was transcoded. There was no way to
take a track down but by SQL, and its uploader could show it again with a button.

[docs/08](../08-capabilities.md) has a review queue and taking down as musts, and a
third: none of it on the public internet.

## Options considered

**Where a moderator sits**

| | | Why not |
|---|---|---|
| A. A page of the web app | Looks like the rest | The web app and the BFF are the public internet. A mistake in one check there, or one stolen session, and a stranger takes tracks down |
| **B. A page that catalogd serves, on an address of its own** ⭐ | The public door does not know that it exists. The service that owns the tracks decides | HTML in a Go service, and a second look to keep |
| C. A command line | The least to write | Nobody listens to music in one |

**Who a moderator is**

| | | Why not |
|---|---|---|
| A. An account with a role | Who did what is an account | identity-svc has no roles, and somebody has to be given the first. An account's password is a public one: whoever steals it is a moderator |
| **B. Names and passwords in catalogd's settings** ⭐ | Nothing to steal from outside. Works before there is anybody | Adding one is a restart. No second factor but the network |

## Decision

**B and B.**

- **`REVIEW_ADDR` is where, `MODERATORS` is who.** On a server that address is one
  inside WireGuard. The password is there because being on that network is not being
  a moderator, and because a verdict needs a name on it.
- **`TRUSTED_UPLOADERS` skip it**: user ids, or `*`. Left out it is nobody.
  catalogd does not start if somebody would be reviewed and there is nowhere to do
  it, since their tracks would wait for ever and nothing would say so.
- **A track that waits exists, and has no `published_at`.** No public query has ever
  shown one of those, so there is no new condition for one of them to forget.
- **Refused, the track is deleted**, or its number on the album would stay taken.
  **Taken down, it is kept**: it is in playlists, which then say that it is not
  available. Both need a reason, and its uploader reads it.
- **Taken down is not hidden.** Hiding is the uploader's and so is showing. Once a
  moderator has taken a track down its uploader can neither show nor change it.
- **Changing the title, the genres or the licence brings it back to the queue, and it
  is heard meanwhile.** Otherwise anything could be accepted under one name and
  played under another. Hiding it until somebody has looked would punish everybody
  who corrects a letter.
- **A verdict is on what was seen.** The form carries the time of the last change, and
  one on something that has changed since is turned down. That also settles two
  moderators at once.
- **Every verdict is written down**, with who, why, and what the track was called and
  on what terms it was here. Nothing deletes those.
- **The page says what an uploader does not**: how many of theirs were accepted and
  refused, and whether other uploaders have tracks under the same artist's name.
  An artist is found by name, so that is how somebody gets onto another's page.
- **Plain HTML, no script**, and a policy that forbids any. What is on it was written
  by strangers.

## When somebody complains

There is no form for it, and no address yet. This is what to do with a letter:

1. Find the track on the page by its title or artist, and look at where its uploader
   said it is from.
2. If the complaint names the track and who owns it, **take it down first** and find
   out afterwards. Putting it back is one button and keeps its plays and likes.
3. The reason is what its uploader reads. Do not put the name of whoever complained
   into it.
4. If the uploader answers that it is theirs, a person decides. Nothing here does.

Before strangers can upload, there has to be a public address to write to, and a
lawyer has to say what the law asks for where this is run.

## Consequences

- **Somebody has to do it.** A queue that nobody looks at is an upload page that does
  not work. Nothing tells a moderator that something waits but the page.
- **A link already given out works on** for up to seven hours after a track is taken
  down, as with one that is hidden ([ADR-0017](0017-signed-playlists.md)).
- **The files stay** in both cases. Nothing deletes what was transcoded or sent.
  Whoever has to have them gone does it by hand.
- **The page plays HLS in an `<audio>` with no script**, so it needs a browser that
  can: Safari, or Chrome from 142. Firefox shows the page and plays nothing.
- **An account cannot be stopped** but by taking it out of `UPLOADERS`, and with `*`
  not even so.

**What would change this decision:** more moderators than can share a settings file,
or one who is not trusted with the network. Then it is roles in identity-svc, with a
second factor, and still not on the public door.
