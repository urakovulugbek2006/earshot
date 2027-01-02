/**
 * An album, found and played in its own order, in a real browser.
 *
 * Usage: the whole stack must be up, with "Yozgi tun" published: two short
 * tracks, the second of them first. See docs/10-local-setup.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const ALBUM = 'Yozgi tun';
const ARTIST = 'Bobur';
const ORDER = ['Shabada', 'Yulduzlar'];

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
const page = await (await browser.newContext({ viewport: { width: 375, height: 760 } })).newPage();
page.setDefaultTimeout(15000);
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};
const button = (name) => page.getByRole('button', { name, exact: true });
const link = (name) => page.getByRole('link', { name, exact: true });
const panel = (name) => page.locator('section', { has: page.getByText(name, { exact: true }) });
const heading = (name) => page.getByRole('heading', { name, exact: true }).waitFor();
const order = async () => {
  await page.locator('ol li').nth(ORDER.length - 1).waitFor();
  return page
    .locator('ol')
    .getByRole('button', { name: /^(Play|Pause) / })
    .evaluateAll((all) => all.map((b) => b.getAttribute('aria-label').replace(/^\w+ /, '')));
};
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);
const nowPlaying = (title) =>
  page.locator('[data-testid="now-playing"]').filter({ hasText: title }).waitFor();

try {
  console.log('1. a stranger finds it');
  await page.goto(`${BASE}/listen`);
  await page.getByRole('searchbox').fill('yozgi tun');
  await panel('Albums').getByRole('link', { name: ALBUM }).click();
  await heading(ALBUM);
  check(same(await order(), ORDER), 'its tracks are in its order and not in the one they came in');
  await link(ARTIST).first().click();
  await heading(ARTIST);
  await panel('Albums').getByRole('link', { name: ALBUM }).waitFor();
  check(true, 'it is on the page of whoever made it');
  await panel('Tracks').getByRole('link', { name: ALBUM }).first().click();
  await heading(ALBUM);
  check(true, 'and its tracks lead to it');
  await page.goto(`${BASE}/albums/00000000-0000-4000-8000-000000000000`);
  await page.getByText('There is no such album').waitFor();
  check(true, 'one that is not there is said not to be');

  console.log('2. it is played from the first to the last');
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await button('Create an account').click();
  await page.getByLabel('Email').fill(`album-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await button('Create account').click();
  await page.getByText('session open').waitFor();
  await link('Listen').click();
  await page.getByRole('searchbox').fill('yozgi tun');
  await panel('Albums').getByRole('link', { name: ALBUM }).click();
  await button('Play all').click();
  await nowPlaying(ORDER[0]);
  await page.getByText('playing', { exact: true }).waitFor();
  await page.locator('ol [aria-current=true]').filter({ hasText: ORDER[0] }).waitFor();
  await shot('50-album');
  await nowPlaying(ORDER[1]);
  check(true, 'the second comes after the first by itself');
  const lined = page.waitForRequest((r) => r.method() === 'PUT' && r.url().endsWith('/queue'));
  await button(`Like ${ORDER[0]}`).click();
  await button(`Play ${ORDER[0]}`).click();
  check((await lined).postDataJSON().trackIds.length === ORDER.length, 'pressing one lines up the rest with it');
  await page.reload();
  await page.locator(`[aria-pressed=true][aria-label="Like ${ORDER[0]}"]`).waitFor();
  check(true, 'it says what is liked');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('59-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
