/**
 * Every page, for somebody who does not see it or has no mouse.
 *
 * Nothing here is clicked: what cannot be done from the keyboard fails.
 *
 * Usage: the whole stack must be up, with the album that docs/10 tells how to
 * upload and a longer track. See docs/10-local-setup.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';

import { tabThrough, wrongWith } from './lib/access.mjs';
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

const open = async () => {
  const page = await (await browser.newContext({ viewport: { width: 760, height: 700 } })).newPage();
  page.setDefaultTimeout(15000);
  return page;
};
const button = (page, name) => page.getByRole('button', { name, exact: true });
const link = (page, name) => page.getByRole('link', { name, exact: true });
const press = async (of, key = 'Enter') => {
  await of.first().focus();
  await of.page().keyboard.press(key);
};
const type = async (page, label, text) => {
  await page.getByLabel(label).focus();
  await page.keyboard.type(text);
};
const focused = (page) =>
  page.evaluate(() => {
    const el = document.activeElement;
    return el === null || el === document.body ? null : (el.getAttribute('aria-label') ?? el.textContent ?? el.id);
  });

const titles = new Map();
async function look(page, name, how) {
  const { wrong, stops } = await wrongWith(page, how);
  check(wrong.length === 0, `${name}, ${stops.length} stops`);
  for (const w of wrong) console.log(`         ${w}`);
  titles.set(name, await page.title());
}

async function newPerson(name) {
  const page = await open();
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await press(button(page, 'Create an account'));
  await type(page, 'Email', `access-${name}-${Date.now()}@example.com`);
  await type(page, 'Your name', name);
  await type(page, 'Password', 'correct horse battery');
  await page.keyboard.press('Enter');
  await page.getByText('session open').waitFor();
  return page;
}

try {
  console.log('1. signed out');
  const anybody = await open();
  await anybody.goto(BASE, { waitUntil: 'networkidle' });
  await look(anybody, 'sign in');
  await press(button(anybody, 'Create an account'));
  const hint = await anybody.getByLabel('Password').evaluate((el) =>
    (el.getAttribute('aria-describedby') ?? '').split(' ').map((id) => document.getElementById(id)?.textContent ?? '').join(' ')
  );
  check(/At least 12/.test(hint), 'what a password has to be is read out with its box');
  await look(anybody, 'sign up');
  for (const [name, path, how] of [
    ['library, signed out', '/library'],
    ['no such page', '/no/such/page'],
    // Everything twice, once for each theme, which is what it is for.
    ['the gallery', '/gallery', { except: ['landmark-unique'] }],
  ]) {
    await anybody.goto(BASE + path, { waitUntil: 'networkidle' });
    await look(anybody, name, how);
  }

  const { items: tracks } = await (await fetch(`${BASE}/api/v1/tracks?limit=50`)).json();
  const long = tracks.reduce((a, b) => (b.durationMs > a.durationMs ? b : a));
  const onAlbum = tracks.find((t) => t.album.kind !== 'single');
  if (onAlbum === undefined) throw new Error('an album has to be published');

  console.log('2. the catalogue');
  const page = await newPerson('Aziza');
  await look(page, 'the account');
  await press(link(page, 'Listen'));
  await button(page, `Play ${long.title}`).waitFor();
  const announced = await page.evaluate(
    () => document.querySelector('next-route-announcer')?.shadowRoot?.textContent ?? ''
  );
  check(/Listen/.test(announced), `the next page says where one is (“${announced}”)`);

  const add = button(page, `Add ${long.title}`);
  const said = page.getByRole('listitem').filter({ has: add }).getByRole('status');
  check((await said.count()) === 1, 'there is something to say it with before there is something to say');
  await press(add);
  await button(page, 'New playlist').waitFor();
  await look(page, 'the catalogue, adding a track');
  await press(button(page, 'New playlist'));
  await page.getByText(`Added to ${long.title}.`).waitFor();
  check((await focused(page)) === `Add ${long.title}`, `the focus is back where it was (${await focused(page)})`);

  console.log('3. the player');
  await press(button(page, `Play ${long.title}`));
  await page.getByText('playing', { exact: true }).waitFor();
  await look(page, 'the catalogue, playing');
  const there = await tabThrough(page);
  check(/Skip/.test(there[0]?.name ?? ''), `the player can be passed by (${there[0]?.name})`);
  // Low enough for the page to scroll under it, and not so low that it lets go.
  await page.setViewportSize({ width: 760, height: 500 });
  const back = await tabThrough(page, 'Shift+Tab');
  const under = back.filter((s) => s.wrong.length > 0);
  await page.setViewportSize({ width: 760, height: 700 });
  check(back.length === there.length, `as many stops going back (${back.length} of ${there.length})`);
  check(under.length === 0, `going back, it lies over nothing that has the focus ${JSON.stringify(under)}`);
  const sound = () => page.locator('audio').evaluate((el) => [el.muted, el.volume]);
  await press(button(page, 'Mute'));
  check((await sound())[0], 'it can be made silent');
  await press(button(page, 'Mute'));
  await press(page.getByLabel('Volume'), 'Home');
  await page.keyboard.press('ArrowRight');
  const [muted, volume] = await sound();
  check(!muted && volume > 0 && volume < 0.2, `or quiet (${volume})`);
  // As a screen reader does it, without a key that is let go of.
  await page.getByLabel('Position').evaluate((el) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, '100000');
    el.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await page.waitForFunction(() => document.querySelector('audio').currentTime > 99);
  check(true, 'and moved to another place');
  await type(page, 'Search', onAlbum.artists[0].name);
  await page.getByText('Albums', { exact: true }).waitFor();
  await look(page, 'search');

  console.log('4. what is kept');
  const go = async (path, name, ready) => {
    await page.goto(BASE + path, { waitUntil: 'networkidle' });
    await ready.first().waitFor();
    await look(page, name);
  };
  const plays = page.getByRole('button', { name: /^Play / });
  await go(`/albums/${onAlbum.album.id}`, 'an album', plays);
  await go(`/artists/${onAlbum.artists[0].id}`, 'an artist', plays);
  await press(button(page, `Follow ${onAlbum.artists[0].name}`));
  await go('/library', 'the library', link(page, onAlbum.artists[0].name));
  await press(page.getByRole('link', { name: new RegExp(`^${long.title}`) }));
  await page.waitForURL(/\/playlists\//);
  await plays.first().waitFor();
  await look(page, 'a playlist');
  await press(button(page, 'Save'));
  await page.getByText('Saved.').waitFor();
  check((await focused(page)) !== null, 'saving leaves the focus somewhere');
  // A queue of one that is playing has nothing in it that can be taken out.
  await page.goto(`${BASE}/albums/${onAlbum.album.id}`, { waitUntil: 'networkidle' });
  await press(button(page, 'Play all'));
  await page.getByText('playing', { exact: true }).waitFor();
  await go('/queue', 'the queue', page.getByRole('button', { name: /^Remove / }));
  await press(page.locator('button:enabled[aria-label^="Remove "]'));
  check(/^(Remove|Play|Pause) /.test(await focused(page)), `taking a track out leads to the next (${await focused(page)})`);
  await go('/upload', 'uploading', page.getByLabel('File'));

  console.log('5. a room');
  await page.goto(`${BASE}/rooms`, { waitUntil: 'networkidle' });
  await look(page, 'the rooms');
  await type(page, 'Name', 'Kechki');
  await page.keyboard.press('Enter');
  const code = await page.getByTestId('invite-code').textContent();
  const guest = await newPerson('Bobur');
  await guest.goto(`${BASE}/rooms`, { waitUntil: 'networkidle' });
  await type(guest, 'Invite code', code);
  await guest.keyboard.press('Enter');
  await page.getByTestId('member').nth(1).waitFor();
  await type(guest, 'Message', 'Salom');
  await guest.keyboard.press('Enter');
  check((await focused(guest)) !== null, 'after a message the next can be written');
  await press(button(page, `Load ${long.title}`));
  await guest.getByTestId('room-track').filter({ hasText: long.title }).waitFor();
  await press(button(page, 'Play'));
  await button(page, 'Pause').waitFor();
  await page.getByTestId('chat-line').getByText('Salom').waitFor();
  await look(page, 'a room, by its host');
  await look(guest, 'a room, by a guest');
  const spoken = await guest.getByRole('status').allTextContents();
  check(spoken.some((s) => s.includes(long.title)), 'what somebody else puts on is said');
  await press(button(guest, 'Mute'));
  check(await guest.getByTestId('room-audio').evaluate((el) => el.muted), 'whoever may not pause can be without the sound');
  if (SHOTS) {
    await guest.getByRole('button', { name: 'Send' }).focus();
    await guest.screenshot({ path: `${SHOTS}/90-room-guest.png`, fullPage: true });
  }

  // The same page in two states is one page.
  const pages = [...titles].filter(([name]) => !/signed out|playing|search|guest/.test(name));
  const shared = pages.filter(([, t], i) => pages.findIndex(([, o]) => o === t) !== i);
  check(shared.length === 0, `no two pages have one title ${shared}`);
} catch (err) {
  console.log(`  FAIL ${err.stack}`);
  failures++;
} finally {
  check(forbidden.length === 0, `nothing was against the page's own policy ${forbidden[0] ?? ''}`);
  await browser.close();
}
console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
