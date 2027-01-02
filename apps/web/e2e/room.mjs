/**
 * Two people, one room, one measurement: how far apart are they?
 *
 * This is the test the whole project exists for. Everything below it is
 * real — two browser contexts with their own sessions and their own
 * sockets, the Go sync service, ffmpeg-encoded audio over HLS — and the
 * assertion is the product claim: under 250 ms.
 *
 * Measuring two browsers at once is the tricky part. Reading
 * `audio.currentTime` from each takes a round trip, and the round trips are
 * not simultaneous, so each page reports its position *and* the wall-clock
 * instant it read it. Both contexts run on one machine, so `Date.now()` is
 * a clock they share, and the positions are adjusted to a common instant
 * before being compared. Without that correction the measurement error is
 * the thing being measured.
 *
 * Usage: the whole stack must be up with at least one published track.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';

import { startLaggyProxy } from './lib/laggy-proxy.mjs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
const BUDGET_MS = Number(process.env.DRIFT_BUDGET_MS ?? 250);
const password = 'correct horse battery';

let failures = 0;
const check = (ok, what) => {
  console.log(`${ok ? '  ok  ' : '  FAIL'} ${what}`);
  if (!ok) failures++;
};
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const executablePath = process.env.PLAYWRIGHT_EXECUTABLE;
const channel = process.env.PLAYWRIGHT_CHANNEL;
// <-loopback> because Chromium bypasses proxies for localhost by default,
// and the slow-network phase below needs the guest's traffic -- including
// its WebSocket -- to actually go through one.
const browser = await chromium.launch({
  args: ['--no-sandbox', '--proxy-bypass-list=<-loopback>'],
  ...(channel ? { channel } : {}),
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);

const proxy = await startLaggyProxy();

/** A fresh account in its own context: separate cookies, separate session. */
async function listener(label, { name, through } = {}) {
  const context = await browser.newContext({
    viewport: { width: 900, height: 900 },
    ...(through === undefined ? {} : { proxy: { server: through } }),
  });
  const page = await context.newPage();
  page.on('pageerror', (err) => console.log(`  [${label}] ${err.message}`));
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await page.getByRole('button', { name: 'Create an account' }).click();
  await page.getByLabel('Email').fill(`room-${label}-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill(password);
  if (name !== undefined) await page.getByLabel('Your name').fill(name);
  await page.getByRole('button', { name: 'Create account' }).click();
  await page.getByText('session open').waitFor({ timeout: 20000 });
  return { label, context, page };
}

/** Position, and the instant it was read, on a clock both pages share. */
const read = (page) =>
  page.evaluate(() => {
    const el = document.querySelector('[data-testid="room-audio"]');
    return {
      at: Date.now(),
      positionMs: el === null ? null : el.currentTime * 1000,
      paused: el === null ? true : el.paused,
      rate: el === null ? 0 : el.playbackRate,
    };
  });

/** Clicks the autoplay button if the browser is holding audio back. */
async function allowSound(page) {
  const button = page.getByRole('button', { name: 'Join playback' });
  if (await button.isVisible().catch(() => false)) await button.click();
}

const host = await listener('host', { name: 'Nazira' });
// The guest goes through the proxy from the start, at full speed. Latency
// is turned on later, under a room that is already in sync.
// No name yet: they give one later, the way an account from before names would.
const guest = await listener('guest', { through: proxy.url });

try {
  console.log('1. the host opens a room');
  await host.page.goto(`${BASE}/rooms`, { waitUntil: 'networkidle' });
  await host.page.getByLabel('Name').fill('Friday night');
  await host.page.getByRole('button', { name: 'Open' }).click();
  await host.page.waitForURL(/\/rooms\/[0-9a-f-]{36}/, { timeout: 20000 });
  const roomUrl = host.page.url();
  const code = await host.page.locator('[data-testid="invite-code"]').textContent();
  check((code ?? '').length >= 16, `the host has a code (${(code ?? '').length} chars)`);
  await host.page.screenshot({ path: `${SHOTS}/20-room-open.png`, scale: 'css' });

  console.log('2. the guest gives a name, and comes in with the code');
  await guest.page.getByLabel('Your name').fill('Жасур');
  await guest.page.getByRole('button', { name: 'Save' }).click();
  await guest.page.getByText('What people in a room see.').waitFor({ timeout: 5000 });

  // The guest's access token runs out just as they arrive. The page renews it,
  // and that must not cost them the connection they have just made.
  let expired = 0;
  await guest.page.route('**/api/v1/users?*', (route) =>
    expired++ === 0 ? route.fulfill({ status: 401, json: {} }) : route.continue()
  );
  // To the guest it is not among the newest, so the page has to ask what it is.
  await guest.page.route('**/api/v1/tracks?*', (route) => route.fulfill({ json: { items: [] } }), { times: 1 });
  let sockets = 0;
  guest.page.on('websocket', () => sockets++);
  const roomId = roomUrl.split('/rooms/')[1].split('?')[0];
  await guest.page.goto(`${BASE}/rooms/${roomId}?code=${encodeURIComponent(code.trim())}`, {
    waitUntil: 'networkidle',
  });
  // Both sockets are up once each page can see two people in the room.
  for (const who of [host, guest]) {
    await who.page
      .locator('[data-testid="offset"]')
      .filter({ hasNotText: '—' })
      .waitFor({ timeout: 20000 });
  }
  check(true, 'both clients estimated the server clock');

  const called = (page, name) =>
    page
      .locator('[data-testid="member-name"]')
      .getByText(name, { exact: true })
      .waitFor({ timeout: 10000 })
      .then(() => true)
      .catch(() => false);
  check(await called(guest.page, 'Nazira'), 'the guest sees the host by name');
  check(await called(host.page, 'Жасур'), 'the host sees the guest by name');
  check(expired > 1 && sockets === 1, `renewing a token kept the one connection (${sockets} opened)`);

  console.log('3. the guest cannot touch the controls');
  // host_only, and the server is the one enforcing it: the page hides the
  // button, but the Go tests are what prove a crafted message is refused.
  const guestPlay = guest.page.getByRole('button', { name: 'Play' });
  check(await guestPlay.isDisabled(), 'the guest’s play button is disabled');

  console.log('4. the host puts something on and presses play');
  // The longest there is. One that ended before this did would leave two
  // stopped players, and those are never apart.
  const { items: published } = await (await fetch(`${BASE}/api/v1/tracks?limit=50`)).json();
  const long = published.reduce((a, b) => (b.durationMs > a.durationMs ? b : a));
  check(long.durationMs >= 240_000, `${long.title} is long enough to last`);
  const playsOf = async ({ id, artists }) => {
    const res = await fetch(`${BASE}/api/v1/artists/${artists[0].id}/tracks?limit=100`);
    return (await res.json()).items.find((t) => t.id === id).plays;
  };
  const playsBefore = await playsOf(long);
  await host.page.getByRole('button', { name: `Load ${long.title}`, exact: true }).click();
  await host.page.getByRole('button', { name: 'Play' }).click();
  await allowSound(host.page);
  // Give the barrier time to pass, then let them run.
  await host.page.waitForTimeout(3000);
  await allowSound(guest.page);
  await host.page.waitForTimeout(6000);

  check(
    (await guest.page.getByTestId('room-track').textContent()) === long.title &&
      (await guest.page.getByTestId('rights').textContent())?.startsWith(long.rights.name),
    `the guest sees what it is, and on what terms (${long.rights.name})`
  );

  console.log('5. how far apart are they?');
  const [a, b] = await Promise.all([read(host.page), read(guest.page)]);
  check(!a.paused && a.positionMs > 1000, `the host is playing (${(a.positionMs / 1000).toFixed(2)}s)`);
  check(!b.paused && b.positionMs > 1000, `the guest is playing (${(b.positionMs / 1000).toFixed(2)}s)`);

  // Adjust both to the same instant before comparing.
  const ref = Math.max(a.at, b.at);
  const adjusted = [a, b].map((r) => r.positionMs + (ref - r.at) * r.rate);
  const apart = Math.abs(adjusted[0] - adjusted[1]);
  console.log(
    `       host ${(adjusted[0] / 1000).toFixed(3)}s   guest ${(adjusted[1] / 1000).toFixed(3)}s`
  );
  check(apart < BUDGET_MS, `${apart.toFixed(0)} ms apart, budget ${BUDGET_MS} ms`);
  await host.page.screenshot({ path: `${SHOTS}/21-room-playing.png`, scale: 'css' });
  await guest.page.screenshot({ path: `${SHOTS}/22-room-guest.png`, scale: 'css' });

  console.log('6. and they stay together');
  await host.page.waitForTimeout(8000);
  const [a2, b2] = await Promise.all([read(host.page), read(guest.page)]);
  const ref2 = Math.max(a2.at, b2.at);
  const adjusted2 = [a2, b2].map((r) => r.positionMs + (ref2 - r.at) * r.rate);
  const apart2 = Math.abs(adjusted2[0] - adjusted2[1]);
  check(apart2 < BUDGET_MS, `${apart2.toFixed(0)} ms apart eight seconds later`);

  // Everybody gets a moment to load before it goes on. Whoever plays through
  // that moment is ahead by all of it, and only one leap in five seconds is
  // allowed to put it right: found by fifty rooms, and not by this one.
  const restart = host.page.getByRole('button', { name: 'Restart' });
  await restart.click();
  await host.page.waitForTimeout(2000);
  await restart.click();
  await host.page.waitForTimeout(700);
  const waiting = await Promise.all([read(host.page), read(guest.page)]);
  check(waiting.every((r) => r.paused && r.positionMs < 50), 'started over, both wait for the start');
  await host.page.waitForTimeout(1800);
  const [a7, b7] = await Promise.all([read(host.page), read(guest.page)]);
  const ref7 = Math.max(a7.at, b7.at);
  const at7 = [a7, b7].map((r) => r.positionMs + (ref7 - r.at) * r.rate);
  check(
    Math.abs(at7[0] - at7[1]) < BUDGET_MS && at7.every((p) => p > 500 && p < 1500),
    `and then are together, a second in (${at7.map((p) => p.toFixed(0)).join(' and ')} ms)`
  );

  console.log('7. the guest\u2019s network goes bad, and the room holds');
  // Two clients on one machine is the floor, not a result: the loopback
  // between them has no latency worth measuring.
  //
  // Asymmetric on purpose -- 100 ms up, 300 ms down. The four-timestamp
  // handshake cancels symmetric latency exactly, so a symmetric test
  // shows a perfect result and proves nothing. Asymmetry is the part it
  // cannot see: the clock estimate goes wrong by about (down - up) / 2,
  // so 100 ms is the worst this link can do to us. In practice the run
  // lands well under that -- the estimate keeps older, better samples
  // for a while and the corrector only leans towards the new target at
  // 2% -- so the assertion below is the budget, not the prediction.
  //
  // Not Chromium's own network emulation: that leaves an already-open
  // WebSocket alone, which was measured rather than assumed. See
  // e2e/lib/laggy-proxy.mjs.
  proxy.setLatency({ up: 100, down: 300 });

  // Wait for the guest to notice, rather than sleeping a guessed amount.
  // It resyncs every 30 s and needs a run of slow samples before it
  // believes the network changed, so this takes a couple of minutes.
  const rttText = () => guest.page.locator('dt:text("round trip") + dd').textContent();
  const until = Date.now() + 150_000;
  let guestRtt = await rttText();
  while (Date.now() < until && Number.parseFloat(guestRtt ?? '0') < 100) {
    await guest.page.waitForTimeout(2000);
    guestRtt = await rttText();
  }
  console.log(`       the guest now sees a round trip of ${guestRtt}`);
  check(
    Number.parseFloat(guestRtt ?? '0') > 100,
    'the slow link reached the socket, so this measures something'
  );
  // And then let the drift corrector work with the new estimate.
  await host.page.waitForTimeout(8000);

  const [a4, b4] = await Promise.all([read(host.page), read(guest.page)]);
  const ref4 = Math.max(a4.at, b4.at);
  const adjusted4 = [a4, b4].map((r) => r.positionMs + (ref4 - r.at) * r.rate);
  const apart4 = Math.abs(adjusted4[0] - adjusted4[1]);
  console.log(
    `       host ${(adjusted4[0] / 1000).toFixed(3)}s   guest ${(adjusted4[1] / 1000).toFixed(3)}s`
  );
  // A looser budget on purpose: the offset estimate cannot be better than
  // the asymmetry of a link like this, and pretending otherwise would be
  // a test that passes by being vague.
  check(apart4 < 400, `${apart4.toFixed(0)} ms apart on a bad connection, budget 400 ms`);
  // And the one that matters as much: the good client was not dragged down
  // to the bad one. Never degrade the room to match its worst member.
  check(!a4.paused && a4.rate === 1, `the host was left alone (rate ${a4.rate})`);
  await guest.page.screenshot({ path: `${SHOTS}/23-room-degraded.png`, scale: 'css' });

  proxy.setLatency({ up: 0, down: 0 });

  console.log('8. the guest\u2019s socket is cut, and it comes back by itself');
  // The failure being tested is not "the socket closed" -- that is trivial.
  // It is what the user experiences: the audio element keeps playing while
  // the socket is gone, so a reconnect must not re-seek it. The room holds
  // its state for a minute after its last member leaves (EmptyRoomGrace),
  // and the client tells the server which version it had, so a short outage
  // should cost nothing audible at all.
  const beforeCut = await read(guest.page);
  // Watched from before the cut: it can be over in under a second.
  const away = host.page.locator('[data-testid="member"][data-away="true"]');
  const hostWasTold = away
    .waitFor({ state: 'attached', timeout: 15000 })
    .then(() => true)
    .catch(() => false);
  const cut = proxy.cut();
  check(cut > 0, `cut ${cut} open connection(s)`);

  // It should notice and say so, rather than looking fine while dead.
  const connection = guest.page.locator('[data-testid="connection"]');
  const sawTrouble = await connection
    .filter({ hasText: /reconnecting|connecting/ })
    .first()
    .waitFor({ state: 'attached', timeout: 15000 })
    .then(() => true)
    .catch(() => false);
  check(sawTrouble, 'the guest noticed the connection had gone');
  check(await hostWasTold, 'the host was shown the guest as reconnecting');

  // And then come back without being touched.
  await connection
    .filter({ hasText: /in sync|paused/ })
    .first()
    .waitFor({ state: 'attached', timeout: 30000 });
  const afterCut = await read(guest.page);
  check(!afterCut.paused, 'the audio never stopped');
  check(
    afterCut.positionMs > beforeCut.positionMs,
    'the track kept moving through the outage'
  );

  // The point: no jump. The position advanced by about the time that
  // passed, not by a seek back to wherever the server thought the room was.
  const elapsed = afterCut.at - beforeCut.at;
  const advanced = afterCut.positionMs - beforeCut.positionMs;
  console.log(
    `       ${(elapsed / 1000).toFixed(1)}s passed, the guest advanced ${(advanced / 1000).toFixed(1)}s`
  );
  check(
    Math.abs(advanced - elapsed) < 1000,
    `the reconnect cost no jump (off by ${Math.abs(advanced - elapsed).toFixed(0)} ms)`
  );

  await host.page.waitForTimeout(3000);
  const [a5, b5] = await Promise.all([read(host.page), read(guest.page)]);
  const ref5 = Math.max(a5.at, b5.at);
  const adjusted5 = [a5, b5].map((r) => r.positionMs + (ref5 - r.at) * r.rate);
  const apart5 = Math.abs(adjusted5[0] - adjusted5[1]);
  check(apart5 < BUDGET_MS, `${apart5.toFixed(0)} ms apart after reconnecting`);
  check((await away.count()) === 0, 'and the host no longer sees anybody reconnecting');
  await guest.page.screenshot({ path: `${SHOTS}/24-room-reconnected.png`, scale: 'css' });

  console.log('9. pausing stops both of them');
  await host.page.getByRole('button', { name: 'Pause' }).click();
  await host.page.waitForTimeout(1500);
  const [a3, b3] = await Promise.all([read(host.page), read(guest.page)]);
  check(a3.paused && b3.paused, 'both paused');
  check(
    Math.abs(a3.positionMs - b3.positionMs) < BUDGET_MS,
    `they paused ${Math.abs(a3.positionMs - b3.positionMs).toFixed(0)} ms apart`
  );

  console.log('10. they talk, and a dropped connection neither loses a line nor repeats it');
  const heard = (page) => page.locator('[data-testid="chat-line"][data-status="sent"]');
  const bodies = (page) => heard(page).locator('[data-testid="chat-body"]').allTextContents();
  const type = async (page, text) => {
    await page.getByLabel('Message', { exact: true }).fill(text);
    await page.getByLabel('Message', { exact: true }).press('Enter');
  };
  // Markup on purpose: it has to arrive as the characters somebody typed.
  const markup = '<img src=x onerror="document.title=1"> hi';
  await type(host.page, markup);
  await heard(guest.page).nth(0).waitFor({ timeout: 5000 });
  check((await bodies(guest.page))[0] === markup, 'the guest reads what the host typed, as text');
  check(
    (await heard(guest.page).nth(0).locator('[data-testid="chat-author"]').textContent()) === 'Nazira',
    'with the host\u2019s name beside it'
  );
  // Cut and typed in the same breath, so this one has no connection to go
  // down. Nobody presses anything again.
  proxy.cut();
  await type(guest.page, 'said into the void');
  await heard(host.page).nth(1).waitFor({ timeout: 30000 });
  await type(host.page, 'got you');
  // Both of them. They are on different pods, and nothing says that whoever
  // typed a line hears it back before the other one does.
  for (const who of [host, guest]) await heard(who.page).nth(2).waitFor({ timeout: 5000 });
  const said = [markup, 'said into the void', 'got you'];
  const [onHost, onGuest] = [await bodies(host.page), await bodies(guest.page)];
  check(
    JSON.stringify(onHost) === JSON.stringify(said) && JSON.stringify(onGuest) === JSON.stringify(said),
    `both have the same ${said.length} lines, once each`
  );
  check(
    (await guest.page.locator('[data-testid="chat-line"]').count()) === said.length,
    'and the guest is not still showing one as unsent'
  );
  await guest.page.screenshot({ path: `${SHOTS}/26-room-chat.png`, scale: 'css', fullPage: true });

  console.log('11. the host takes back a message, and then a person');
  await host.page.getByRole('button', { name: 'Remove message: said into the void' }).click();
  await guest.page.locator('[data-testid="chat-removed"]').waitFor({ timeout: 5000 });
  check(
    !(await guest.page.locator('body').innerText()).includes('said into the void'),
    'a removed message is gone from its author\u2019s page too'
  );
  check(
    (await guest.page.getByRole('button', { name: /from the room$/ }).count()) === 0,
    'the guest is not offered anybody to remove'
  );
  // Playing, because the music has to stop with everything else.
  await host.page.getByRole('button', { name: 'Play' }).click();
  await guest.page.waitForTimeout(3500);
  const beforeRemoval = await read(guest.page);
  await host.page.getByRole('button', { name: 'Remove Жасур from the room' }).click();
  const told = guest.page.locator('[data-testid="room-error"]');
  await told.getByText('The host removed you').waitFor({ timeout: 10000 });
  check(!beforeRemoval.paused && (await read(guest.page)).paused, 'the guest is told, and the music stops');
  await host.page
    .locator('[data-testid="member"]')
    .nth(1)
    .waitFor({ state: 'detached', timeout: 5000 });
  check(true, 'the host is alone, without waiting for them to come back');
  await guest.page.reload({ waitUntil: 'networkidle' });
  await told.getByText('The host removed you').waitFor({ timeout: 10000 });
  check(true, 'reloading with the same code does not get them in');
  await host.page.screenshot({ path: `${SHOTS}/27-room-removed.png`, scale: 'css', fullPage: true });
  await host.page.getByRole('button', { name: 'Let Жасур back in' }).click();
  await host.page.locator('[data-testid="removed"]').waitFor({ state: 'detached', timeout: 5000 });
  await guest.page.reload({ waitUntil: 'networkidle' });
  await host.page.locator('[data-testid="member"]').nth(1).waitFor({ timeout: 10000 });
  check(true, 'let back in, they are');
  await host.page.getByRole('button', { name: 'Pause' }).click();

  console.log('12. the host changes the code, and nobody inside notices');
  const oldCode = await host.page.locator('[data-testid="invite-code"]').textContent();
  await host.page.getByRole('button', { name: 'Change the code' }).click();
  await host.page
    .locator('[data-testid="invite-code"]')
    .filter({ hasNotText: oldCode })
    .waitFor({ timeout: 5000 });
  // The link in the guest's address bar still has the old one.
  await guest.page.reload({ waitUntil: 'networkidle' });
  await guest.page.locator('[data-testid="member"]').nth(1).waitFor({ timeout: 10000 });
  check(guest.page.url().includes(oldCode), 'the guest reloads with the old code, and is let back in');

  console.log('13. the host leaves, and the room is not left with nobody at the controls');
  // Until now the guest has had no controls at all: this is the panel that
  // only somebody who may steer is shown.
  const guestLoad = guest.page.getByRole('button', { name: /^Load / }).first();
  check((await guestLoad.count()) === 0, 'while the host is here the guest has nothing to steer with');
  const left = Date.now();
  await host.page.close({ runBeforeUnload: true });
  await guestLoad.waitFor({ timeout: 45_000 });
  // A closed tab sends a close frame and is believed at once; a dead network
  // would be held for the 30 s presence grace first. Either is correct, and
  // which one this was is worth seeing.
  console.log(`       the guest was given the controls after ${((Date.now() - left) / 1000).toFixed(1)}s`);
  check(true, 'the guest is now offered the controls');
  await guestLoad.click();
  await guest.page.getByRole('button', { name: 'Play' }).click();
  await guest.page.waitForTimeout(4000);
  const g = await read(guest.page);
  check(!g.paused, 'and what they press actually plays');

  // Everything above was one playing of one track, with the guest cut off in
  // the middle of it and a pause near the end.
  let plays = 0;
  for (let i = 0; i < 20 && plays < playsBefore + 2; i++) {
    plays = await playsOf(long);
    await guest.page.waitForTimeout(500);
  }
  check(plays === playsBefore + 2, `it counts as one play each (${plays - playsBefore})`);
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await host.page.screenshot({ path: `${SHOTS}/29-failure-host.png`, scale: 'css' }).catch(() => {});
  await guest.page.screenshot({ path: `${SHOTS}/29-failure-guest.png`, scale: 'css' }).catch(() => {});
  failures++;
} finally {
  await browser.close();
  await proxy.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
