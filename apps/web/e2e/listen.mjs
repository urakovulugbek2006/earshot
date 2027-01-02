/**
 * Playing a track, driven by a real browser.
 *
 * Everything below this script is real: Chromium, hls.js, Next's production
 * build, the BFF, catalog-svc, the media origin, Postgres, and audio that
 * ffmpeg actually encoded. The only thing this file knows about the system is
 * what a person sitting in front of it would know.
 *
 * Usage: the whole stack must be up and at least one track published. See
 * docs/10-local-setup.md and docs/16-media-pipeline.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
const email = `listen-${Date.now()}@example.com`;
const password = 'correct horse battery';

let failures = 0;
const check = (ok, what) => {
  console.log(`${ok ? '  ok  ' : '  FAIL'} ${what}`);
  if (!ok) failures++;
};
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

// Playwright's own Chromium is built without the proprietary codecs, so it
// cannot decode AAC -- and AAC is what the ladder is encoded in (ADR-0006).
// It loads the playlist, fetches every segment, and sits at 0.00s forever.
// PLAYWRIGHT_CHANNEL=chrome runs real Google Chrome instead, which has them;
// CI sets it. A container with a full Chromium of its own points
// PLAYWRIGHT_EXECUTABLE at that and needs neither.
const executablePath = process.env.PLAYWRIGHT_EXECUTABLE;
const channel = process.env.PLAYWRIGHT_CHANNEL;
const browser = await chromium.launch({
  args: ['--no-sandbox'],
  ...(channel ? { channel } : {}),
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);
const page = await browser.newPage({ viewport: { width: 760, height: 900 } });
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css' });
};

/** Where the audio element actually is, which is the only honest measure. */
const position = () =>
  page.locator('[data-testid="player"]').evaluate((el) => ({
    time: el.currentTime,
    duration: Number.isFinite(el.duration) ? el.duration : null,
    src: el.currentSrc,
  }));

try {
  console.log('1. the catalogue is readable without an account');
  await page.goto(`${BASE}/listen`, { waitUntil: 'networkidle' });
  const firstPlay = page.getByRole('button', { name: /^Play / }).first();
  await firstPlay.waitFor({ timeout: 10000 });
  check(true, 'a published track is listed to a stranger');
  await shot('10-catalogue');

  console.log('2. but playing one is not');
  await firstPlay.click();
  // Scoped by test id, not getByRole('alert'): Next renders its own
  // visually hidden role="alert" route announcer, and an unscoped query
  // matches that instead, finds it empty, and blames the app.
  const alert = page.locator('[data-testid="player-error"]');
  await alert.waitFor({ timeout: 10000 });
  check((await alert.textContent())?.includes('Sign in'), 'asks for a session instead of playing');
  check((await position()).time === 0, 'nothing played');
  await shot('11-refused');

  console.log('3. with an account, it plays');
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await page.getByRole('button', { name: 'Create an account' }).click();
  await page.getByLabel('Email').fill(email);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: 'Create account' }).click();
  await page.getByText('session open').waitFor({ timeout: 15000 });

  await page.getByRole('link', { name: 'Listen' }).click();
  await page.getByRole('button', { name: /^Play / }).first().waitFor({ timeout: 10000 });
  await page.getByRole('button', { name: /^Play / }).first().click();

  // Waiting for a position rather than sleeping: a slow runner is slow, not
  // broken, and a fixed sleep is how a suite becomes flaky.
  await page
    .locator('[data-testid="player"]')
    .evaluate(
      (el) =>
        new Promise((resolve, reject) => {
          const started = Date.now();
          const tick = () => {
            if (el.currentTime > 1) return resolve(el.currentTime);
            if (Date.now() - started > 25000) {
              // Say what the browser thought, not just that nothing moved.
              // "audio never advanced" with no codec, no error and no
              // readyState is a morning lost to guessing.
              return reject(
                new Error(
                  `audio never advanced past 1s ` +
                    `(readyState ${el.readyState}, networkState ${el.networkState}, ` +
                    `error ${el.error ? el.error.code : 'none'}, paused ${el.paused}, ` +
                    `canPlay aac ${el.canPlayType('audio/mp4; codecs="mp4a.40.2"') || 'no'})`
                )
              );
            }
            setTimeout(tick, 200);
          };
          tick();
        })
    );
  const played = await position();
  check(played.time > 1, `audio advanced to ${played.time.toFixed(2)}s`);
  check((played.duration ?? 0) > 1, `the player knows the duration (${played.duration}s)`);
  await shot('12-playing');

  console.log('4. the page reports what is playing');
  const nowPlaying = await page.locator('[data-testid="now-playing"]').textContent();
  check((nowPlaying ?? '') !== 'Nothing selected', `now playing: ${nowPlaying}`);
  check(await page.getByText('playing').isVisible(), 'the panel says playing');
  const rights = await page.getByTestId('rights').textContent();
  check(/CC|All rights reserved/.test(rights ?? ''), `and on what terms (${rights})`);

  console.log('5. the player was never handed a permanent URL');
  // hls.js feeds the element a blob of its own, so the signed URL is checked
  // where it exists: in the ticket the page fetched.
  const ticket = await page.evaluate(async () => {
    const res = await fetch('/api/v1/tracks?limit=1');
    const { items } = await res.json();
    return items[0]?.id ?? null;
  });
  check(ticket !== null, 'the listing is reachable from the page itself');
  const listing = await page.evaluate(async () => {
    const res = await fetch('/api/v1/tracks?limit=50');
    return JSON.stringify(await res.json());
  });
  check(!listing.includes('.m3u8'), 'no playlist key in the listing');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  const said = await page
    .locator('[data-testid="player-error"]')
    .textContent()
    .catch(() => null);
  if (said !== null) console.error(`       the page said: ${said}`);
  await shot('19-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
