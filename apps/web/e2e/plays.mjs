/**
 * Thirty seconds of a track, and its artist's page says one play more.
 *
 * Usage: the whole stack must be up, with a track of more than a minute
 * published and nobody else playing it. See docs/10-local-setup.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const LONG_MS = 60_000;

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
const nowPlaying = (title) =>
  page.locator('[data-testid="now-playing"]').filter({ hasText: title }).waitFor();

try {
  const { items } = await (await fetch(`${BASE}/api/v1/tracks?limit=50`)).json();
  const track = items.find((t) => t.durationMs > LONG_MS);
  if (track === undefined) throw new Error('no track of more than a minute is published');
  const artist = track.artists[0];
  const plays = async () => {
    const res = await fetch(`${BASE}/api/v1/artists/${artist.id}/tracks?limit=100`);
    return (await res.json()).items.find((t) => t.id === track.id).plays;
  };
  const before = await plays();
  check(Number.isInteger(before), `a stranger is told how often it was played (${before})`);

  await page.goto(BASE, { waitUntil: 'networkidle' });
  await button('Create an account').click();
  await page.getByLabel('Email').fill(`plays-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await button('Create account').click();
  await page.getByText('session open').waitFor();
  await link('Listen').click();
  await link(artist.name).first().click();
  await heading(artist.name);

  console.log('a little of it, and then far into it');
  await button(`Play ${track.title}`).click();
  await nowPlaying(track.title);
  await page.getByText('playing', { exact: true }).waitFor();
  await page.waitForTimeout(3000);
  await page.getByLabel('Position').fill('45000');
  await page.getByLabel('Position').blur();
  await page.waitForTimeout(4000);
  check((await plays()) === before, 'getting to the middle of it is not hearing it');

  console.log('half a minute');
  await page.waitForTimeout(25_000);
  // Which says where it has got to, without waiting for the next time it would.
  await page.getByLabel('Player').getByRole('button', { name: 'Pause' }).click();
  for (let i = 0; i < 20 && (await plays()) === before; i++) await page.waitForTimeout(500);
  check((await plays()) === before + 1, 'is a play');
  await page.reload();
  const said = `${(before + 1).toLocaleString('en')} ${before === 0 ? 'play' : 'plays'}`;
  await page.locator('li').filter({ hasText: track.title }).getByText(said).waitFor();
  check(true, `and the page says so: ${said}`);
  await shot('60-plays');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('69-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
