/**
 * The walking skeleton, driven by a real browser.
 *
 * Everything below this script is real: Chromium, Next's production build,
 * the BFF, identity-svc, Postgres. Nothing is stubbed, and the only thing
 * this file knows about the system is what a person sitting in front of it
 * would know — what is on the screen.
 *
 * Usage: the four processes must already be up. See docs/10-local-setup.md.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
const email = `e2e-${Date.now()}@example.com`;
const password = 'correct horse battery';

let failures = 0;
const check = (ok, what) => {
  console.log(`${ok ? '  ok  ' : '  FAIL'} ${what}`);
  if (!ok) failures++;
};
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

// Some environments ship a Chromium that this Playwright version did not
// install. PLAYWRIGHT_EXECUTABLE points at it; unset, Playwright uses its own.
const executablePath = process.env.PLAYWRIGHT_EXECUTABLE;
const browser = await chromium.launch({
  args: ['--no-sandbox'],
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);
const context = await browser.newContext({ viewport: { width: 760, height: 720 } });
const page = await context.newPage();
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css' });
};

async function fillAndSubmit(button) {
  await page.getByLabel('Email').fill(email);
  await page.getByLabel('Password').fill(password);
  await page.getByRole('button', { name: button }).click();
}

try {
  console.log('1. the form is there, and nothing claims a session');
  await page.goto(BASE, { waitUntil: 'networkidle' });
  check(await page.getByRole('button', { name: 'Sign in' }).isVisible(), 'sign-in form visible');
  check(!(await page.getByText('session open').isVisible().catch(() => false)), 'not signed in');
  await shot('01-signed-out');

  console.log('2. a wrong password is refused, in words');
  await page.getByLabel('Email').fill(email);
  await page.getByLabel('Password').fill('wrong wrong wrong');
  await page.getByRole('button', { name: 'Sign in' }).click();
  // Scoped to the form on purpose. Next renders its own role="alert" element
  // -- a visually hidden route announcer -- so an unscoped getByRole('alert')
  // matches that instead, finds it empty, and reports a failure in the app
  // that is really a failure in the test.
  const alert = page.locator('form').getByRole('alert');
  await alert.waitFor({ timeout: 5000 });
  check((await alert.textContent())?.includes('Wrong email or password'), 'says what went wrong');
  await shot('02-rejected');

  console.log('3. creating an account signs you in');
  await page.getByRole('button', { name: 'Create an account' }).click();
  await fillAndSubmit('Create account');
  await page.getByText('session open').waitFor({ timeout: 10000 });
  check(await page.getByText(email).isVisible(), 'the account shows the address used');
  await shot('03-signed-in');

  console.log('4. reload: the token is gone, the cookie brings it back');
  await page.reload({ waitUntil: 'networkidle' });
  await page.getByText('session open').waitFor({ timeout: 10000 });
  check(true, 'session restored from the httpOnly cookie alone');

  console.log('5. the page cannot read the session cookie');
  const visible = await page.evaluate(() => document.cookie);
  check(!visible.includes('earshot_refresh'), `document.cookie hides it (saw "${visible}")`);

  console.log('6. signing out, then signing back in');
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.getByRole('button', { name: 'Sign in' }).waitFor({ timeout: 5000 });
  check(true, 'back to the form');

  await fillAndSubmit('Sign in');
  await page.getByText('session open').waitFor({ timeout: 10000 });
  check(true, 'the account created a moment ago still works');
  await shot('04-signed-in-again');

  console.log('7. a page that asks for several things at once when the token runs out');
  // Each of them is told that it has, as the BFF would fifteen minutes later,
  // and each then wants a new one. The cookie can be traded once.
  const refused = new Set();
  let trades = 0;
  page.on('request', (r) => {
    if (r.url().endsWith('/auth/refresh')) trades++;
  });
  await page.route('**/api/v1/me/**', async (route) => {
    const url = route.request().url();
    if (refused.has(url)) return route.continue();
    refused.add(url);
    return route.fulfill({ status: 401, contentType: 'application/problem+json', body: '{"code":"session_expired"}' });
  });
  await page.getByRole('link', { name: 'Listen' }).click();
  await page.getByRole('link', { name: 'Library' }).click();
  await page.getByText('No playlists yet.').waitFor({ timeout: 10000 });
  await page.getByText('Nobody yet.').waitFor({ timeout: 10000 });
  check(refused.size >= 4 && trades === 1, `${refused.size} refusals make one trade (saw ${trades})`);
  await page.unroute('**/api/v1/me/**');
  await page.reload({ waitUntil: 'networkidle' });
  await page.getByText('No playlists yet.').waitFor({ timeout: 10000 });
  check(true, 'and the session is still there');

  console.log('8. two tabs at the same moment');
  // They have one cookie, and it can be traded once.
  const other = await context.newPage();
  for (let i = 0; i < 6; i++) {
    await Promise.all([page, other].map((p) => p.goto(BASE)));
    await Promise.all([page, other].map((p) => p.getByText('session open').waitFor({ timeout: 10000 })));
  }
  check(true, 'both are still signed in, six times over');
  // A page that goes away in the middle never sees the answer.
  for (let i = 0; i < 12; i++) {
    const trade = page.waitForRequest(/auth\/refresh/);
    await page.reload({ waitUntil: 'commit' });
    await trade;
    await page.waitForTimeout(i * 4);
  }
  await page.reload();
  check(
    await page.getByText('session open').waitFor({ timeout: 10000 }).then(() => true, () => false),
    'and so is somebody who reloads before it is traded, twelve times'
  );

  console.log('9. what somebody else wrote is not run');
  await page.goto(`${BASE}/nowhere`);
  await page.getByText('There is nothing here').waitFor();
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
  const ran = await page.evaluate(async () => {
    const into = document.body.appendChild(document.createElement('div'));
    into.innerHTML = '<img src="data:," onerror="window.ran = true">';
    const script = document.createElement('script');
    script.textContent = 'window.ran = true';
    into.append(script);
    const told = await fetch('https://example.org/?cookie=1').then(() => true, () => false);
    await new Promise((done) => setTimeout(done, 200));
    return { ran: window.ran ?? false, told };
  });
  check(!ran.ran && !ran.told && forbidden.length >= 3, `neither it nor what it would tell (${JSON.stringify(ran)}, ${forbidden.length} refused)`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('99-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
