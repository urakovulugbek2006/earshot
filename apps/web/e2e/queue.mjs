/**
 * A queue, and carrying on with it on another device, in two real browsers
 * signed in as the same person.
 *
 * Usage: the whole stack must be up and two tracks with different names
 * published, one of them a couple of minutes long. See docs/10-local-setup.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

let failures = 0;
const check = (ok, what) => {
  console.log(`${ok ? '  ok  ' : '  FAIL'} ${what}`);
  if (!ok) failures++;
};

const executablePath = process.env.PLAYWRIGHT_EXECUTABLE;
const channel = process.env.PLAYWRIGHT_CHANNEL;
const browser = await chromium.launch({
  args: ['--no-sandbox', '--autoplay-policy=no-user-gesture-required'],
  ...(channel ? { channel } : {}),
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);

const email = `queue-${Date.now()}@example.com`;
const password = 'correct horse battery';

async function device(viewport, isNew) {
  const page = await (await browser.newContext({ viewport })).newPage();
  page.setDefaultTimeout(15000);
  await page.goto(BASE, { waitUntil: 'networkidle' });
  if (isNew) await page.getByRole('button', { name: 'Create an account' }).click();
  await page.getByLabel('Email').fill(email);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: isNew ? 'Create account' : 'Sign in' }).click();
  await page.getByText('session open').waitFor();
  return page;
}

const button = (page, name) => page.getByRole('button', { name, exact: true });
const strip = (page) => page.getByRole('region', { name: 'Player' });
const at = (page) => page.locator('[data-testid="player"]').evaluate((el) => el.currentTime);
const goTo = (page, name) => page.getByRole('link', { name, exact: true }).click();
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

async function playing(page, title) {
  await page.locator('[data-testid="now-playing"]').filter({ hasText: title }).waitFor();
  // Enough of it there to play, or "moved on" is only the jump to where it starts.
  await page.waitForFunction(() => {
    const el = document.querySelector('[data-testid="player"]');
    return !el.paused && el.readyState >= 3;
  });
  const from = await at(page);
  await page.waitForFunction((t) => {
    const el = document.querySelector('[data-testid="player"]');
    return !el.paused && el.currentTime > t + 0.5;
  }, from);
}

/** Goes on once the listener's place in the track has been taken note of. */
const noted = (page) =>
  page.waitForResponse(
    (r) => r.url().endsWith('/playback/state') && r.request().method() === 'PUT' && r.ok()
  );

/** The titles in the queue, top to bottom, once there are as many as expected. */
async function order(page, count) {
  const moves = page.getByRole('button', { name: /^Move .* up$/ });
  await moves.nth(count - 1).waitFor();
  return moves.evaluateAll((all) => all.map((b) => b.getAttribute('aria-label').slice(5, -3)));
}

const laptop = await device({ width: 900, height: 900 }, true);
let phone;
const shot = async (page, name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};

try {
  const { items } = await (await fetch(`${BASE}/api/v1/tracks?limit=50`)).json();
  const byLength = [...items].sort((a, b) => b.durationMs - a.durationMs);
  const long = byLength[0]?.title;
  const short = byLength.findLast((t) => t.title !== long)?.title;
  if (short === undefined || byLength[0].durationMs < 120_000) {
    throw new Error('two tracks have to be published, one of them two minutes long');
  }

  console.log('1. the music goes on when the page changes');
  await goTo(laptop, 'Listen');
  await button(laptop, `Play ${short}`).first().click();
  await playing(laptop, short);
  const before = await at(laptop);
  await goTo(laptop, 'Library');
  await laptop.getByRole('heading', { name: 'Library' }).waitFor();
  await playing(laptop, short);
  check((await at(laptop)) > before, 'from where it was, on another page');

  console.log('2. tracks are lined up');
  await goTo(laptop, 'Catalogue');
  for (const [title, where, said] of [
    [short, 'To the queue', 'Added to the queue.'],
    [long, 'Play next', 'Plays next.'],
  ]) {
    await button(laptop, `Add ${title}`).first().click();
    await button(laptop, where).click();
    await laptop.getByText(said).first().waitFor();
  }
  await strip(laptop).getByRole('link', { name: 'Queue' }).click();
  check(same(await order(laptop, 3), [short, long, short]), 'the last one added to be next is next');
  check(await button(laptop, `Remove ${short}`).first().isDisabled(), 'what is playing cannot be taken out');
  await shot(laptop, '40-queue');

  console.log('3. and rearranged');
  const saved = laptop.waitForResponse((r) => r.request().method() === 'PATCH');
  await button(laptop, `Move ${long} down`).focus();
  await laptop.keyboard.press('Enter');
  check((await saved).ok(), 'moved');
  check(same(await order(laptop, 3), [short, short, long]), 'the two have changed places');

  console.log('4. one after another');
  let isNoted = noted(laptop);
  await laptop.locator('[data-testid="player"]').evaluate((el) => {
    el.currentTime = el.duration - 1;
  });
  await isNoted;
  await laptop.locator('[aria-current=true]').nth(0).waitFor();
  await laptop.waitForFunction(
    () => document.querySelectorAll('main li')[1]?.getAttribute('aria-current') === 'true'
  );
  await playing(laptop, short);
  check((await at(laptop)) < 5, 'the same track again is the next item, not the end');
  await button(laptop, 'Next track').click();
  await playing(laptop, long);
  check(true, `then ${long}`);
  await button(laptop, 'Previous track').click();
  await playing(laptop, short);
  check(true, 'and back');
  await button(laptop, 'Next track').click();
  await playing(laptop, long);

  console.log('5. what was played is remembered at once');
  await goTo(laptop, 'Catalogue');
  await goTo(laptop, 'Library');
  const recent = laptop.locator('section').filter({ hasText: 'Recently played' });
  await recent.getByText(short).waitFor();
  check((await recent.getByText(short).count()) === 1, `${short} once, though it was started twice`);

  console.log('6. another device carries on from the same second');
  isNoted = noted(laptop);
  await strip(laptop).getByLabel('Position').fill('60000');
  await strip(laptop).getByLabel('Position').blur();
  await isNoted;
  phone = await device({ width: 375, height: 700 }, false);
  await strip(phone).getByText('Playing on another device').waitFor();
  check((await phone.locator('[data-testid="now-playing"]').textContent()) === long, 'the phone shows what is on');
  check((await at(phone)) === 0, 'and makes no sound of its own');
  await shot(phone, '41-phone');
  await button(strip(phone), 'Play').click();
  await playing(phone, long);
  const [a, b] = await Promise.all([at(laptop), at(phone)]);
  check(Math.abs(a - b) < 3, `the laptop is at ${a.toFixed(1)} s and the phone at ${b.toFixed(1)} s`);
  await strip(laptop).getByText('Playing on another device').waitFor();
  const still = await at(laptop);
  await laptop.waitForTimeout(700);
  check((await at(laptop)) === still && (await button(strip(laptop), 'Play').isVisible()),
    'the laptop has stopped by itself');

  console.log('7. paused on one, picked up on the other');
  isNoted = noted(phone);
  await button(strip(phone), 'Pause').click();
  await isNoted;
  const left = await at(phone);
  await button(strip(laptop), 'Play').click();
  await playing(laptop, long);
  const found = await at(laptop);
  check(found >= left - 0.1 && found < left + 3, `left at ${left.toFixed(1)} s, found at ${found.toFixed(1)} s`);

  console.log('8. a reload loses the sound and not the place');
  const was = await at(laptop);
  await laptop.reload();
  await strip(laptop).waitFor();
  check((await at(laptop)) === 0, 'silent');
  await button(strip(laptop), 'Play').click();
  await playing(laptop, long);
  const now = await at(laptop);
  check(now >= was - 0.1 && now < was + 4, `was at ${was.toFixed(1)} s, goes on from ${now.toFixed(1)} s`);

  console.log('9. a room has its own sound');
  await goTo(laptop, 'Catalogue');
  await goTo(laptop, 'Rooms');
  await playing(laptop, long);
  await laptop.getByLabel('Name').fill('Friday night');
  await laptop.getByRole('button', { name: 'Open' }).click();
  await laptop.waitForURL(/\/rooms\/.+/);
  await laptop.waitForFunction(() => document.querySelector('[data-testid="player"]').paused);
  check((await strip(laptop).count()) === 0, 'the music stops at the door');

  console.log('10. cleared');
  await laptop.goto(`${BASE}/queue`);
  await order(laptop, 3);
  await button(laptop, 'Clear').click();
  await laptop.waitForFunction(() => document.querySelectorAll('main li').length === 1);
  await laptop.reload();
  check(same(await order(laptop, 1), [long]), 'only what is on is left, after a reload too');

  console.log('11. a queue made on the other device in the meantime');
  await button(strip(laptop), 'Play').click();
  await playing(laptop, long);
  await goTo(phone, 'Listen');
  const liked = phone.waitForResponse((r) => r.url().endsWith('/like'));
  await button(phone, `Like ${short}`).first().click();
  await liked;
  await goTo(phone, 'Library');
  const made = phone.waitForResponse((r) => r.request().method() === 'PUT' && r.url().endsWith('/queue'));
  await button(phone.locator('section').filter({ hasText: 'Liked' }).last(), `Play ${short}`).click();
  check((await made).ok(), 'the phone has another one');
  await goTo(laptop, 'Catalogue');
  // Two presses, the second before the first has been answered.
  await button(laptop, `Play ${short}`).first().click();
  await button(laptop, `Play ${long}`).first().click();
  await playing(laptop, long);
  await strip(phone).getByText('Playing on another device').waitFor();
  check(true, 'the laptop takes over all the same');
  await strip(laptop).getByRole('link', { name: 'Queue' }).click();
  check(same(await order(laptop, 3), [short, short, long]), 'and adds to what the phone made');
  await laptop.getByRole('listitem').first().getByRole('button', { name: `Play ${short}` }).click();
  await playing(laptop, short);
  await goTo(laptop, 'Catalogue');
  await button(laptop, `Play ${long}`).first().click();
  await button(laptop, `Play ${short}`).first().click();
  await playing(laptop, short);
  await strip(laptop).getByRole('link', { name: 'Queue' }).click();
  check(same(await order(laptop, 5), [short, long, short, short, long]),
    'two pressed in a row are next to each other, ahead of the rest');

  console.log('12. shuffled, and as it was');
  const lined = await order(laptop, 5);
  const press = async (name) => {
    const answer = laptop.waitForResponse(
      (r) => r.request().method() === 'PATCH' && r.url().endsWith('/queue')
    );
    await button(strip(laptop), name).click();
    const { items: now } = await (await answer).json();
    return now.map((i) => i.id);
  };
  const shown = (page) =>
    page.locator('main li').evaluateAll((all) => all.findIndex((li) => li.ariaCurrent === 'true'));
  const isOn = (n) =>
    laptop.waitForFunction(
      (at) => document.querySelectorAll('main li')[at]?.getAttribute('aria-current') === 'true',
      n
    );
  const on = await shown(laptop);
  const ids = await press('Shuffle');
  await isOn(0);
  check(on > 0, `what is on has gone from place ${on + 1} to the top`);
  check((await button(strip(laptop), 'Shuffle').getAttribute('aria-pressed')) === 'true', 'and the button says so');
  const mixed = await order(laptop, 5);
  check(same([...mixed].sort(), [...lined].sort()), 'nothing is lost');
  await shot(laptop, '42-shuffled');
  await phone.goto(`${BASE}/queue`);
  check(same(await order(phone, 5), mixed), 'the phone has the same order');
  check((await button(strip(phone), 'Shuffle').getAttribute('aria-pressed')) === 'true', 'and says that it is shuffled');
  await shot(phone, '43-phone-shuffled');
  const back = await press('Shuffle');
  await isOn(on);
  check(!same(ids, back) && same(await order(laptop, 5), lined), 'the order it was lined up in comes back');

  console.log('13. again, and round again');
  const atTheEnd = async () => {
    await laptop.locator('[data-testid="player"]').evaluate((el) => {
      el.currentTime = el.duration - 1;
    });
    await laptop.waitForFunction(() => {
      const el = document.querySelector('[data-testid="player"]');
      return !el.paused && el.currentTime < el.duration - 2;
    });
  };
  await press('Repeat: off');
  await press('Repeat: all');
  await atTheEnd();
  await playing(laptop, short);
  check((await shown(laptop)) === on, 'one: the same item, from the start');
  await button(laptop, 'Next track').click();
  await isOn(on + 1);
  check(true, 'but Next is the next one');
  await press('Repeat: one');
  await press('Repeat: off');
  await laptop.getByRole('listitem').last().getByRole('button', { name: `Play ${long}` }).click();
  await isOn(4);
  await playing(laptop, long);
  await atTheEnd();
  await isOn(0);
  await playing(laptop, short);
  check(true, 'all: the first one comes after the last');
  await laptop.reload();
  await button(strip(laptop), 'Repeat: all').waitFor();
  check(true, 'still, after a reload');

  console.log('14. music without a queue');
  // Playback-svc is down, as far as this browser can tell.
  await laptop.route(/\/api\/v1\/(queue|playback)/, (r) => r.fulfill({ status: 503, body: '' }));
  // Another one than it remembers, which is merely carried on with. That can be
  // either: the reload above may have come before the server heard of the change.
  const other = (await strip(laptop).textContent()).includes(long) ? short : long;
  await goTo(laptop, 'Catalogue');
  await button(laptop, `Play ${other}`).first().click();
  await playing(laptop, other);
  await strip(laptop).getByText('The queue was not saved').waitFor();
  check(true, 'plays, and says what it could not do');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot(laptop, '49-failure');
  if (phone) await shot(phone, '49-failure-phone');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
