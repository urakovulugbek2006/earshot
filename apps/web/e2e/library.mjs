/**
 * Liking, following, and a playlist from being made to being deleted, in a real browser
 * and with somebody else looking on.
 *
 * Usage: the whole stack must be up and two tracks with different names
 * published. See docs/10-local-setup.md.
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

async function newPerson(name) {
  const context = await browser.newContext({ viewport: { width: 760, height: 1000 } });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await page.getByRole('button', { name: 'Create an account' }).click();
  await page.getByLabel('Email').fill(`${name}-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await page.getByRole('button', { name: 'Create account' }).click();
  await page.getByText('session open').waitFor();
  return page;
}

const owner = await newPerson('owner');
const shot = async (name) => {
  if (SHOTS) await owner.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};
const button = (page, name) => page.getByRole('button', { name, exact: true });

/** The titles on the page, top to bottom, once there are as many as expected. */
async function order(page, count) {
  const plays = page.getByRole('button', { name: /^Play (?!all$)/ });
  await plays.nth(count - 1).waitFor();
  return plays.evaluateAll((all) => all.map((b) => b.getAttribute('aria-label').slice(5)));
}
const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

try {
  console.log('1. a like is still there after a reload');
  await owner.getByRole('link', { name: 'Listen' }).click();
  const [one, two] = [...new Set(await order(owner, 2))];
  if (two === undefined) throw new Error('two tracks with different names have to be published');
  for (const title of [one, two]) {
    const saved = owner.waitForResponse((r) => r.url().endsWith('/like'));
    await button(owner, `Like ${title}`).first().click();
    check((await saved).status() === 204, `liked ${title}`);
  }
  await owner.reload();
  await owner.locator('[aria-pressed=true]').nth(1).waitFor();
  check(true, 'both are marked after a reload');

  console.log('2. tracks go into a playlist from the catalogue');
  await button(owner, `Add ${one}`).first().click();
  await button(owner, 'New playlist').click();
  await owner.getByText(`Added to ${one}.`).waitFor();
  await button(owner, `Add ${two}`).first().click();
  await button(owner, one).click();
  await owner.getByText(`Added to ${one}.`).nth(1).waitFor();
  await shot('30-catalogue');

  console.log('3. the library has both');
  await owner.getByRole('link', { name: 'Library' }).click();
  const link = owner.getByRole('link', { name: new RegExp(`${one}.*2 tracks`) });
  await link.waitFor();
  check(same(await order(owner, 2), [two, one]), 'liked, the latest first');
  await shot('31-library');

  console.log('4. the order is changed from the keyboard');
  await link.click();
  await owner.waitForURL(/\/playlists\//);
  check(same(await order(owner, 2), [one, two]), 'in the order they were added');
  const changed = () => owner.waitForResponse((r) => r.request().method() === 'PATCH');
  let done = changed();
  await button(owner, `Move ${two} up`).focus();
  await owner.keyboard.press('Enter');
  check((await done).ok(), 'moved');
  const focused = await owner.evaluate(() => document.activeElement?.getAttribute('aria-label'));
  check(focused === `Move ${two} down`, `the focus is still on it (${focused})`);
  await owner.reload();
  check(same(await order(owner, 2), [two, one]), 'and it is so after a reload');

  console.log('5. and by dragging');
  done = changed();
  await owner.getByRole('listitem').filter({ hasText: two }).dragTo(
    owner.getByRole('listitem').filter({ hasText: one })
  );
  check((await done).ok(), 'dropped');
  await owner.reload();
  check(same(await order(owner, 2), [one, two]), 'back as it was, after a reload too');
  await shot('32-playlist');

  console.log('6. one track after another');
  await button(owner, `Play ${one}`).click();
  const nowPlaying = owner.locator('[data-testid="now-playing"]');
  await owner.getByText('playing', { exact: true }).waitFor();
  check((await nowPlaying.textContent()) === one, `playing ${one}`);
  await owner.locator('audio').evaluate((el) => {
    el.currentTime = el.duration - 1;
  });
  await nowPlaying.filter({ hasText: two }).waitFor();
  await owner.waitForFunction(() => document.querySelector('audio').currentTime > 0.5);
  check(true, `then ${two}, without anybody pressing anything`);

  console.log('7. an artist is followed from their page');
  // Everything of theirs, one to a page, and "Play all" means all. Asked for
  // that way here because nobody has published twenty-one tracks.
  await owner.route('**/api/v1/artists/*/tracks?limit=20*', (route) =>
    route.continue({ url: route.request().url().replace('limit=20', 'limit=1') })
  );
  const playlistAt = owner.url();
  const maker = owner.getByRole('listitem').filter({ hasText: one }).getByRole('link').first();
  const name = await maker.textContent();
  await maker.click();
  await owner.waitForURL(/\/artists\//);
  await owner.getByRole('heading', { name, exact: true }).waitFor();
  const shown = await order(owner, 1);
  await button(owner, 'Show more').click();
  const more = await order(owner, 2);
  check(shown.length === 1 && more.length === 2 && more[0] === shown[0], 'their tracks, a page at a time');
  const press = async () => {
    const saved = owner.waitForResponse((r) => r.url().endsWith('/follow'));
    await button(owner, `Follow ${name}`).click();
    return (await saved).status() === 204;
  };
  check(await press(), `followed ${name}`);
  await owner.reload();
  await owner.locator('[aria-pressed=true]', { hasText: 'Following' }).waitFor();
  check(true, 'and still after a reload');
  await shot('33-artist');
  await order(owner, 1);
  const lined = owner.waitForRequest((r) => r.method() === 'PUT' && r.url().endsWith('/queue'));
  await button(owner, 'Play all').click();
  const { trackIds } = (await lined).postDataJSON();
  check(trackIds.length >= 2, `"Play all" takes those not shown yet too (${trackIds.length})`);
  await owner.getByText('playing', { exact: true }).waitFor();
  await owner.getByRole('link', { name: 'Library' }).click();
  const followed = owner
    .locator('section', { has: owner.getByText('Following', { exact: true }) })
    .getByRole('link', { name, exact: true });
  await followed.click();
  await owner.getByRole('heading', { name, exact: true }).waitFor();
  check(true, 'the library leads back to them');
  check(await press(), 'let go of');
  await owner.getByRole('link', { name: 'Library' }).click();
  await owner.getByText('Nobody yet.').waitFor();
  check((await followed.count()) === 0, 'and gone from the library');
  await owner.goto(playlistAt);
  await button(owner, 'Save').waitFor();

  console.log('8. private until it is not');
  const other = await newPerson('other');
  await other.goto(owner.url());
  await other.getByText('no such playlist').waitFor();
  check(true, 'somebody else is told there is no such playlist');
  await owner.getByLabel('Title').fill('Kechki');
  await owner.getByLabel('Anyone with the link').check();
  await button(owner, 'Save').click();
  await owner.getByText('Saved.').waitFor();
  await other.reload();
  await other.getByRole('heading', { name: 'Kechki' }).waitFor();
  check(same(await order(other, 2), [one, two]), 'with the link they see it, under its new name');
  check((await other.getByRole('button', { name: /^(Move|Remove|Save|Delete)/ }).count()) === 0,
    'and are offered nothing that would change it');

  console.log('9. taken apart');
  await button(owner, `Remove ${one}`).click();
  await owner.getByText('1 track', { exact: true }).waitFor();
  await button(owner, 'Delete').click();
  await button(owner, 'Really delete?').click();
  await owner.getByText('No playlists yet.').waitFor();
  check(true, 'deleted');
  await other.reload();
  await other.getByText('no such playlist').waitFor();
  check(true, 'for everybody');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('39-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
