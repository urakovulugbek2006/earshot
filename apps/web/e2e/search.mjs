/**
 * Finding things, in a real browser and with a real engine behind it.
 *
 * Usage: the whole stack must be up with MEILI_URL set, and "Qurultoy" and
 * "Uzoq kecha", both by Nazira and only the second of them Folk, published. See docs/10-local-setup.md.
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
  args: ['--no-sandbox'],
  ...(channel ? { channel } : {}),
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);
const page = await browser.newPage({ viewport: { width: 760, height: 1000 } });
page.setDefaultTimeout(15000);
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};
const box = page.getByRole('searchbox', { name: 'Search' });
const button = (name) => page.getByRole('button', { name, exact: true });
const panel = (title) => page.locator('section', { has: page.getByText(title, { exact: true }) });

try {
  console.log('1. a stranger can look');
  await page.goto(`${BASE}/listen`, { waitUntil: 'networkidle' });
  let asked = 0;
  page.on('request', (r) => {
    if (r.url().includes('/api/v1/search')) asked++;
  });
  // Two mistakes in it, and typed the way people type.
  await box.pressSequentially('qurltoi', { delay: 30 });
  await panel('Tracks').getByRole('button', { name: 'Play Qurultoy' }).first().waitFor();
  check(true, '"qurltoi" finds Qurultoy');
  check(asked <= 2, `asked ${asked} times for seven letters`);
  check((await button('Play Uzoq kecha').count()) === 0, 'and not what was not looked for');
  await box.fill('zzzzqqqq');
  await page.getByText('Nothing found for “zzzzqqqq”.').waitFor();
  check(true, 'nothing found is said in words');

  // The answer to an earlier word, arriving after the one to a later word.
  await page.route('**/api/v1/search?q=Qurultoy', async (route) => {
    await new Promise((done) => setTimeout(done, 1000));
    await route.continue().catch(() => {}); // nobody is waiting for it any more
  });
  const slow = page.waitForRequest((r) => r.url().endsWith('q=Qurultoy'));
  await box.fill('Qurultoy');
  await slow;
  await box.fill('Uzoq kecha');
  await button('Play Uzoq kecha').first().waitFor();
  await page.waitForTimeout(1500);
  check((await button('Play Uzoq kecha').count()) > 0, 'a late answer does not replace a newer one');
  await page.unrouteAll();

  console.log('2. an artist leads to what they made');
  await box.fill('nazra');
  await panel('Artists').getByRole('link', { name: 'Nazira' }).click();
  await page.getByRole('heading', { name: 'Nazira' }).waitFor();
  await button('Play Uzoq kecha').first().waitFor();
  check((await button('Play Qurultoy').count()) > 0, 'a page with everything of theirs');
  check((await button('Follow Nazira').count()) === 0, 'and nothing to follow them with, to a stranger');
  await page.goBack();
  await panel('Artists').getByRole('link', { name: 'Nazira' }).waitFor();
  check((await box.inputValue()) === 'nazra', 'going back goes back to what was looked for');
  await page.goto(`${BASE}/artists/00000000-0000-4000-8000-000000000000`);
  await page.getByText('There is no such artist').waitFor();
  check(true, 'one that is not there is said not to be');

  console.log('3. only what is of one genre');
  const genre = page.getByLabel('Genre');
  await page.goto(`${BASE}/listen`);
  await genre.selectOption({ label: 'Folk' });
  const list = panel('Catalogue').locator('li');
  await list.filter({ hasText: 'Uzoq kecha' }).first().waitFor();
  check((await list.filter({ hasText: 'Qurultoy' }).count()) === 0, 'the catalogue keeps to it');
  await shot('41-genre');
  await box.fill('nazira');
  await panel('Tracks').getByRole('button', { name: 'Play Uzoq kecha' }).first().waitFor();
  check((await button('Play Qurultoy').count()) === 0, 'and so does a search');
  await panel('Artists').getByRole('link', { name: 'Nazira' }).click();
  await page.getByRole('heading', { name: 'Nazira' }).waitFor();
  await page.goBack();
  await panel('Tracks').getByRole('button', { name: 'Play Uzoq kecha' }).first().waitFor();
  check(
    (await genre.locator('option:checked').textContent()) === 'Folk' &&
      (await button('Play Qurultoy').count()) === 0,
    'which is still so after going back'
  );
  await genre.selectOption({ label: 'Any' });
  await button('Play Qurultoy').first().waitFor();
  check(true, 'until it is any genre again');

  console.log('4. what is found can be used');
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await button('Create an account').click();
  await page.getByLabel('Email').fill(`search-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await button('Create account').click();
  await page.getByText('session open').waitFor();
  await page.getByRole('link', { name: 'Listen' }).click();
  await box.fill('uzok keca');
  const saved = page.waitForResponse((r) => r.url().endsWith('/like'));
  await panel('Tracks').getByRole('button', { name: 'Like Uzoq kecha' }).first().click();
  check((await saved).ok(), 'liked from among the results');
  // The same answer the button waits for, and it may act on it a moment later.
  await page.waitForTimeout(100);
  await box.fill('');
  await panel('Catalogue').locator('[aria-pressed=true]').first().waitFor();
  check(true, 'and the catalogue knows it');

  console.log('5. a playlist is found once it is public, and not after');
  // Found by a name nobody else has, whatever else is in the index. One word:
  // part of two would find whatever else has that part.
  const name = `Tun${Date.now().toString(36)}`;
  await page.getByRole('link', { name: 'Library' }).click();
  await page.getByLabel('New playlist').fill(name);
  await button('Create').click();
  await page.waitForURL(/\/playlists\//);
  const at = page.url();
  const setTo = async (who) => {
    await page.goto(at);
    await page.getByLabel(who).check();
    await button('Save').click();
    await page.getByText('Saved.').waitFor();
    await page.goto(`${BASE}/listen?q=${encodeURIComponent(name)}`);
  };
  await setTo('Everyone');
  const link = page.getByRole('link', { name: new RegExp(name) });
  // The index is a moment behind by design, so this asks until it is not.
  for (let i = 0; i < 20 && (await link.count()) === 0; i++) {
    await page.reload({ waitUntil: 'networkidle' });
    await page.waitForTimeout(250);
  }
  check((await link.count()) === 1, 'found by its name');
  await shot('40-search');
  await link.click();
  await page.waitForURL(at);
  await page.goBack();
  await link.waitFor();
  check(true, 'going back goes back to what was found');
  // Not a moment behind in this direction.
  await setTo('Only you');
  await page.getByText('Nothing found for').waitFor();
  check((await link.count()) === 0, 'private, and gone at once');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('49-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
