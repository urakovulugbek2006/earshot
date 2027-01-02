# Testing and QA

The one discipline where this project already has evidence instead of
intentions: 30 tests, two database engines, and one real bug caught that a
single-engine suite would have shipped. That bug is the worked example this
whole document is built around.

---

## Part 1 — the vocabulary

### The test double taxonomy

People say "mock" for all five of these. The distinction is the difference
between a suite that protects you and a suite that lies to you.

| Double | What it is | Example here |
|---|---|---|
| **Dummy** | Passed to satisfy a signature, never used | A `Clock` in a test that never reads time |
| **Stub** | Returns canned answers | A `PasswordHasher` that returns `"hash:"+pw` |
| **Spy** | A stub that records how it was called | Asserting the hasher *was* called for an unknown email |
| **Mock** | A spy with expectations baked in; fails if called wrongly | — |
| **Fake** | A **real working implementation**, simplified | **PGlite.** Real SQL, real constraints, real transactions, no server |

**The rule that matters: prefer fakes.** A mocked repository asserts that your
code called `rotate()`. A fake proves that `rotate()` is *atomic* — that two
requests presenting the same refresh token leave one live token behind. Only one of
those is the property anyone cares about.

### Shapes

| Term | Meaning |
|---|---|
| **Test pyramid** | Many unit, fewer integration, very few e2e. Classic, and it under-weights integration for service-shaped code |
| **Testing trophy** | Few unit, **many integration**, few e2e, static types underneath. ⭐ **This is Earshot's shape** |
| **Flaky test** | Passes and fails on identical code. Worse than no test: it teaches the team to ignore red |
| **Golden / snapshot test** | Compares output to a stored copy. Great for the token CSS, dangerous for UI — people update snapshots without reading them |
| **Property-based test** | Assert an invariant over hundreds of generated inputs instead of 3 chosen ones |
| **Contract test** | Proves a consumer and provider still agree on a wire format |
| **Smoke test** | Does it come up at all? First thing after a deploy |
| **Load test** | Does it still work at N? |
| **Coverage** | Percentage of lines a test touched. **A diagnostic, never a target** — 100% coverage of code with no assertions is 100% |

### Testing vs QA

**Testing** asks "does the code do what the code was written to do?" — it is
automated and it is a developer activity. **QA** asks "does the product do what
a person needs?" — accessibility, error copy, what happens on a 3G train, what
happens when a room host closes the laptop. Automation cannot ask the second
question. Week 7 has a half-day of deliberate manual QA for exactly that.

---

## Part 2 — what we already know, from evidence

```
PGlite  query()  → extended protocol  → one statement only
pg      query()  → simple protocol    → several statements, by accident
```

A migration is a multi-statement script. It worked against `pg` and failed
against PGlite with `cannot insert multiple commands into a prepared
statement`. The fix was `exec?()` on the `Sql` port.

**Three lessons, and they are the policy for the rest of the project:**

1. **Two engines or one lie.** PGlite is a different major version from the one
   production pins. A suite that only ever saw one engine cannot tell you the
   SQL is portable — it can only tell you it works *here*.
2. **The fast suite is only trustworthy because a slow one checks it.** PGlite
   runs in ~2 s on every save. The identical suite against real Postgres runs
   in CI. Remove the second job and the first becomes decoration.
3. **A mock would have passed.** A mocked `Sql` would have accepted that
   multi-statement string without complaint, and the bug would have appeared
   during the first production migration.

---

## Part 3 — which test for which layer

The layering from [`07-layers-and-ddd.md`](07-layers-and-ddd.md) maps onto test
types almost exactly. That is not a coincidence; it is the payoff.

| Layer | Test type | Dependencies | Speed | Example |
|---|---|---|---|---|
| **Domain** | pure unit | none | µs | `decideRotation()` — 8 cases, no DB, no clock, no I/O |
| **Application** | use-case test | fakes/stubs for ports | ms | `signIn` hashes even for an unknown email |
| **Infrastructure** | integration | **PGlite + real PG** | ms / s | `rotate()` is atomic under concurrency |
| **HTTP** | integration | in-process app, fake adapters | ms | 401 shape, cookie flags, validation errors |
| **Cross-service** | contract | OpenAPI schema | ms | BFF's view of catalog matches catalog's spec |
| **Browser** | e2e | Playwright, real stack | s | Log in, play a track, join a room |

**Where the effort goes: the Infrastructure and HTTP rows.** That is the
trophy shape — the bugs in a system of five services are at the seams, and the
seams are exactly what unit tests cannot see.

---

## Part 4 — the hard one: how do you test *synchronization*?

"Two browsers are within 250 ms" is not a unit test, and this is the most
interesting testing problem in the project. Three layers, each catching
something the others cannot.

### Layer 1 — the decision table, as a pure function

The drift policy in [`04`](04-listening-rooms-design.md) — dead zone below 50
ms, `playbackRate` nudge from 50–250 ms, hard seek beyond — is a **pure
function of (drift) → action**. So it gets a table-driven unit test, including
the boundaries, in microseconds:

| drift | expected |
|---|---|
| 0, 49 ms | `none` |
| 50, 249 ms | `nudge` |
| 250 ms, 5 s | `seek` |
| −120 ms | `nudge` (symmetric) |

Then one property-based test for the invariant that actually matters:
**applying the action always reduces |drift|.** A sign error that a table test
would miss dies here.

### Layer 2 — the sync algorithm against a simulated clock

Inject RTT and offset instead of measuring them. Now "min-RTT selection picks
the least distorted sample" is deterministically testable: feed it 10 samples
where 9 are inflated by queueing, assert it chose the 10th. Feed it samples
where the server clock jumps backward; assert it does not panic.

This is where **hysteresis** gets proven: feed a drift oscillating around the
50 ms threshold and assert the output does **not** oscillate. A control loop
that corrects on every sample is the classic version of this bug, and it is
only visible over a sequence.

### Layer 3 — two real browsers, once

One Playwright test, two browser contexts, both in one room, reading
`audio.currentTime` from each at the same wall-clock moment and asserting
`max − min < 250 ms`.

**Honestly about this test:** it is slow, it will be the flakiest thing in the
repo, and it is the only one that tests the real question. So it is one test,
not a suite, it runs in CI on `main` rather than on every push, and **if it
goes flaky it gets fixed, never retried.** It is also the test that would catch
a wrong answer in [ADR-0006](adr/0006-audio-delivery.md) — see Part 7.

---

## Part 5 — decisions for you to make

### T1 — e2e framework

**Recommendation: Playwright.** Already installed in this container with a
matching Chromium. More than preference: Playwright gives multiple independent
**browser contexts in one process**, which is precisely the shape of the sync
test. Cypress runs inside the page and makes two-participant tests awkward.

### T2 — contract testing

| Option | Mechanism | Cost |
|---|---|---|
| **A. OpenAPI schema validation in tests** ⭐ | Spec is source of truth; both sides validate against generated types | Hours. Already implied by `packages/contracts` |
| B. Pact (consumer-driven contracts) | Consumer records expectations, provider verifies against a broker | A broker to run, and real value only across teams |

**Recommendation: A.** Pact solves "another team changed their API without
telling us." There is no other team. One person owning both sides of every
contract makes a shared schema sufficient — and when the generated types stop
compiling, that *is* the contract test.

### T3 — load testing  *(week 7)*

**Recommendation: k6.** Scripts are JavaScript, it runs as one binary, output
is readable. The scenario that matters is not "N requests per second" — it is
**"N listeners in one room, measuring drift at each"**, because that is the
thing whose failure mode is unknown. Ladder: 10 → 40 → 100 → 250 in one room,
and record where sync breaks. *That number is a product fact*, not a
performance metric: it decides the room size cap.

**Done, without k6**, and why is in [docs/17](17-load-test.md): one room came apart at
100 and, mended, holds 500.

### T4 — CI strictness

**Recommendation: everything blocks, nothing is advisory.** Current gates —
tokens, lint, typecheck, PGlite suite, real-Postgres suite, generated-files-
current, compose-valid — all red-blocks. An advisory check is a check nobody
reads. The one exception is the two-browser sync test: `main` only, because a
10-second flaky test on every push is how people learn to force-merge.

---

## Part 6 — what we deliberately do not do

| Not doing | Why |
|---|---|
| A coverage threshold | Gameable, and it rewards testing getters. Review the *diff*, not the percentage |
| Cross-browser matrix (BrowserStack) | One Chromium plus one real Safari check by hand in week 7. Safari matters for audio and `playbackRate`; a grid of 14 browsers does not |
| Mocking the database | The reason Part 2 exists |
| Snapshot tests of components | They pass for the wrong reasons and get blind-updated. Test behaviour and accessible roles |
| A manual QA script | For one person it becomes a document nobody runs. Half a day of deliberate exploratory QA instead, with findings written down |
| Mutation testing | Genuinely good, genuinely slow, and the suite is not yet big enough to need policing |

**Flakiness policy, stated once:** a flaky test is fixed or deleted within one
day. It is never retried. `retries: 2` is how a suite stops meaning anything —
it converts a real intermittent bug into a green tick.

---

## Part 7 — the test that is actually urgent

Everything above is week 7. One piece of it is not, and this is the reason this
document exists at the front of the project rather than at the end.

[ADR-0006](adr/0006-audio-delivery.md) chose **2-second HLS segments** because
listening rooms need sync below 250 ms. **That number is a bet, and nobody has
measured it.** Three documents are already built on top of it:

- [`03-capacity-and-cost.md`](03-capacity-and-cost.md) — segment count drives
  request rate, which drives the server sizing
- [`04-listening-rooms-design.md`](04-listening-rooms-design.md) — the entire
  drift table assumes correction is possible within a segment boundary
- the **Player UI**, which is one of the two pieces written by hand

If 2-second segments turn out to give 400 ms of unavoidable jitter, all three
are wrong, and every later drawing built on them is wrong too. Paper cannot
answer it: the answer depends on how a real browser's media element behaves at
a segment boundary.

**Run on 2026-11-30. The bet lost.** Seek granularity is not bounded by segment
duration: a seek 2.226 s into a six-second segment landed within 73 ms of the
target. Start spread and inter-player drift were identical between a 2 s and a
6 s ladder. See [`spikes/hls-sync/`](../spikes/hls-sync/README.md) and
[ADR-0016](adr/0016-segment-length-remeasured.md), which settled on four
seconds — an ordinary trade-off once the constraint that forced two turned out
not to exist.

Three things about *how* it went are worth more than the result:

1. **The first pass produced a confident, meaningless number.** It seeked, read
   `currentTime` back, and reported 0.0 ms error on every target in both
   ladders. The HTML5 setter moves the official playback position immediately,
   so it was reading its own assignment. A result too clean to be true usually
   is — and a measurement you cannot explain the *mechanism* of is not a
   measurement.
2. **One run of the 2 s vs 6 s comparison showed a real-looking difference**
   (0.2 ms against 16.7 ms of start spread). Three runs showed the same value
   appearing in both ladders: it was one noisy sample, quantized by the 60 Hz
   sampler. Two extra minutes bought the difference between a finding and a
   fiction.
3. **A four-second window suggested the media clock ran 0.12% fast** — 74 ms
   per minute, which would have eaten the entire sync budget on its own. A
   ninety-second least-squares fit put it at 0 ppm with a worst residual under
   1 ms. *A rate error cannot be measured in a window shorter than the error.*

And the honest limit, which is now the week-6 task: two browser contexts on one
machine share one audio clock, so **inter-machine skew — the drift the whole
correction loop exists for — was not measurable at all.**
