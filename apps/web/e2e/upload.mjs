/**
 * A file sent from a browser, over a line that breaks and from a page that is
 * closed halfway, and the track it becomes: reviewed, published, renamed, hidden,
 * shown again and taken down.
 *
 * Usage: the whole stack must be up, worker and search engine included, with
 * UPLOADERS letting anybody in and TRUSTED_UPLOADERS not, so that what it sends
 * is reviewed. MODERATOR is the name:password of one. It leaves nothing that can
 * be heard.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
import { wrongWith } from './lib/access.mjs';
import { refusedBy } from './lib/policy.mjs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
const DESK = process.env.REVIEW_URL ?? 'http://127.0.0.1:4007';
// The one of .env.example.
const MODERATOR = process.env.MODERATOR ?? 'dev:dev_only_moderator_password_32_chars';
const SHOTS = process.env.SHOT_DIR ?? 'e2e-shots';
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const stamp = Date.now().toString(36);
const DRAFT = `Qoralama ${stamp}`;
const TITLE = `Навбаҳор ${stamp}`;
const ARTIST = `Yuklovchi ${stamp}`;
const GENRE = `Shashmaqom ${stamp}`;

let failures = 0;
const check = (ok, what) => {
  console.log(`${ok ? '  ok  ' : '  FAIL'} ${what}`);
  if (!ok) failures++;
};

/** A tone as a WAV file, 44.1 kHz and 16 bits. */
function wav(seconds) {
  const samples = Math.round(seconds * 44100);
  const file = Buffer.alloc(44 + samples * 2);
  file.write('RIFF', 0);
  file.writeUInt32LE(36 + samples * 2, 4);
  file.write('WAVEfmt ', 8);
  file.writeUInt32LE(16, 16);
  file.writeUInt16LE(1, 20);
  file.writeUInt16LE(1, 22);
  file.writeUInt32LE(44100, 24);
  file.writeUInt32LE(88200, 28);
  file.writeUInt16LE(2, 32);
  file.writeUInt16LE(16, 34);
  file.write('data', 36);
  file.writeUInt32LE(samples * 2, 40);
  for (let i = 0; i < samples; i++) {
    file.writeInt16LE(Math.round(8000 * Math.sin((2 * Math.PI * 392 * i) / 44100)), 44 + i * 2);
  }
  return file;
}

const executablePath = process.env.PLAYWRIGHT_EXECUTABLE;
const channel = process.env.PLAYWRIGHT_CHANNEL;
const browser = await chromium.launch({
  args: ['--no-sandbox'],
  ...(channel ? { channel } : {}),
  ...(executablePath ? { executablePath } : {}),
});
const forbidden = refusedBy(browser);
let page;
let desk;
/** What never got an answer, which the page only calls out of reach. */
const lost = [];
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};
const button = (name) => page.getByRole('button', { name, exact: true });
const link = (name) => page.getByRole('link', { name, exact: true });
const row = (title) => page.locator('li').filter({ hasText: title });

/** Somebody new, in a browser of their own. */
async function arrive(who) {
  page = await (await browser.newContext({ viewport: { width: 375, height: 760 } })).newPage();
  page.on('requestfailed', (r) => lost.push(`${r.method()} ${r.url()}: ${r.failure()?.errorText}`));
  page.setDefaultTimeout(15000);
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await button('Create an account').click();
  await page.getByLabel('Email').fill(`${who}-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await button('Create account').click();
  await page.getByText('session open').waitFor();
}

/** A browser without a password, and then a moderator's. */
async function openDesk() {
  const stranger = await page.request.get(DESK).catch(() => null);
  check(stranger?.status() === 401, `nobody reviews without a password (${stranger?.status()})`);
  const at = MODERATOR.indexOf(':');
  const context = await browser.newContext({
    httpCredentials: { username: MODERATOR.slice(0, at), password: MODERATOR.slice(at + 1) },
    viewport: { width: 375, height: 760 },
  });
  desk = await context.newPage();
  desk.setDefaultTimeout(15000);
  desk.on('console', (m) => m.type() === 'error' && console.log(`       desk: ${m.text()}`));
}
const waiting = (title) => desk.getByRole('article', { name: title, exact: true });
async function decide(title, press, why) {
  await desk.goto(DESK);
  if ((await waiting(title).count()) === 0) await desk.goto(`${DESK}/?q=${encodeURIComponent(title)}`);
  if (why !== undefined) await waiting(title).getByLabel('Why, for its uploader').fill(why);
  const answered = desk.waitForResponse((r) => r.request().method() === 'POST');
  await waiting(title).getByRole('button', { name: press, exact: true }).click();
  const status = (await answered).status();
  if (status !== 303) throw new Error(`${press} for ${title} got ${status}`);
}

async function sayItIsMine() {
  await page.getByLabel('Mine').check();
  await page.getByLabel('Licence', { exact: true }).selectOption({ label: 'CC BY 4.0' });
}

/** Searched for again until it says so: the index is told a moment later. */
async function searchFinds(text, title, there) {
  for (let i = 0; i < 30; i++) {
    const res = await page.request.get(`${BASE}/api/v1/search?q=${encodeURIComponent(text)}`);
    const { tracks } = await res.json();
    if (tracks.some((t) => t.title === title) === there) return true;
    await page.waitForTimeout(500);
  }
  return false;
}

try {
  console.log('1. a file is sent');
  page = await browser.newPage();
  page.setDefaultTimeout(15000);
  await page.goto(`${BASE}/upload`);
  await page.getByText('to upload something').waitFor();
  check(true, 'a stranger is asked to sign in');

  await arrive('uploader');
  await link('Listen').click();
  await link('Library').click();
  await link('Upload').click();
  await page.getByText('Nothing yet.', { exact: true }).waitFor();

  // As slow as a phone, or it is over before there is anything to see.
  const cdp = await page.context().newCDPSession(page);
  const upstream = (uploadThroughput) =>
    cdp.send('Network.emulateNetworkConditions', { offline: false, latency: 0, downloadThroughput: -1, uploadThroughput });
  await cdp.send('Network.enable');
  await upstream(700_000);
  await page.evaluate(() => {
    window.sent = [];
    new MutationObserver(() => {
      const bar = document.querySelector('progress');
      if (bar) window.sent.push(bar.value);
    }).observe(document.body, { subtree: true, childList: true, attributes: true });
  });
  await page.getByLabel('File').setInputFiles({ name: 'final_mix_v3.wav', mimeType: 'audio/wav', buffer: wav(20) });
  await page.getByLabel('Title').fill(DRAFT);
  await page.getByLabel('Artist').fill(ARTIST);
  await page.getByLabel('Genres').fill(`folk, ${GENRE},`);
  await button('Upload').click();
  await page.waitForTimeout(300);
  check((await row(DRAFT).count()) === 0, 'nothing is sent before it is said whose it is');
  const licences = page.getByLabel('Licence', { exact: true });
  await page.getByLabel('Mine').check();
  await licences.selectOption({ label: 'All rights reserved' });
  await page.getByLabel('Somebody else').check();
  check((await licences.inputValue()) === '', 'nobody reserves the rights of somebody else');
  await licences.selectOption({ label: 'CC BY-NC-SA 3.0' });
  await page.getByText('not to make money').waitFor();
  await page.getByLabel('Where it is from').fill(`https://example.org/${stamp}?a=1&b=2`);
  await page.getByLabel('Credit').fill(`${ARTIST} and friends`);
  await shot('59-rights');
  await button('Upload').click();
  await row(DRAFT).getByText(/Waiting|Processing/).waitFor();
  await upstream(-1);
  const sent = await page.evaluate(() => window.sent);
  check(
    sent.some((v) => v > 0 && v < 100) && sent.every((v, i) => i === 0 || v >= sent[i - 1]),
    `it says how much of it has gone (${[...new Set(sent)]})`
  );
  await shot('60-sent');
  await row(DRAFT).getByText('In review').waitFor({ timeout: 60000 });
  check(true, 'and, without being asked again, that it is being reviewed');

  const anywhere = async (title) => {
    const all = await page.request.get(`${BASE}/api/v1/tracks?limit=100`).then((r) => r.json());
    const found = await page.request.get(`${BASE}/api/v1/search?q=${encodeURIComponent(title)}`).then((r) => r.json());
    return [...all.items, ...found.tracks].some((t) => t.title === title);
  };
  check(!(await anywhere(DRAFT)), 'nobody else can see it');
  await openDesk();
  await desk.goto(DESK);
  await waiting(DRAFT).waitFor();
  const told = await waiting(DRAFT).textContent();
  check(
    told.includes(`${ARTIST} and friends`) && told.includes(`https://example.org/${stamp}?a=1&b=2`) && told.includes('CC BY-NC-SA 3.0'),
    'a moderator sees whose it is said to be'
  );
  const audio = waiting(DRAFT).locator('audio');
  await audio.evaluate((el) => el.play());
  for (let i = 0; i < 100 && (await audio.evaluate((el) => el.currentTime)) < 1; i++) await desk.waitForTimeout(100);
  const heard = await audio.evaluate((el) => [el.currentTime, el.webkitAudioDecodedByteCount]);
  check(heard[0] >= 1 && heard[1] > 0, `and can listen to it (${heard[0].toFixed(1)} s, ${heard[1]} bytes decoded)`);
  await desk.screenshot({ path: `${SHOTS}/66-review.png`, fullPage: true });
  const { wrong } = await wrongWith(desk);
  check(wrong.length === 0, `who reviews can do it without seeing it, or a mouse ${wrong.join('\n         ')}`);
  const wide = await desk.evaluate(() => document.documentElement.scrollWidth - innerWidth);
  const edge = (await waiting(DRAFT).boundingBox()).x;
  check(wide <= 0 && (await waiting(DRAFT).evaluate((el) => innerWidth - el.getBoundingClientRect().right)) === edge, 'on a telephone as well');
  await decide(DRAFT, 'Publish');
  check((await waiting(DRAFT).count()) === 0, 'once it is published it does not wait');

  console.log('2. one that is not music');
  await page.getByLabel('File').setInputFiles({ name: 'song.mp3', mimeType: 'audio/mpeg', buffer: Buffer.from('la la la') });
  await page.getByLabel('Title').fill('Words');
  check((await page.getByLabel('Where it is from').inputValue()) === '', 'the next one is from a page of its own');
  await page.getByLabel('Mine').check();
  await button('Upload').click();
  await row('Words').getByText('not an MP3, FLAC, WAV or M4A').waitFor({ timeout: 60000 });
  check((await row('Words').getByRole('button').count()) === 0, 'fails, and says why in words');
  await shot('61-failed');

  console.log('3. what was wrong about it is put right');
  await page.reload();
  await row(DRAFT).getByText('Published').waitFor();
  check(await searchFinds(DRAFT, DRAFT, true), 'it is found by what it was first called');
  await button(`Edit ${DRAFT}`).click();
  const form = row(DRAFT).locator('form');
  check((await form.getByLabel('Genres').inputValue()).toLowerCase() === `folk, ${GENRE}`.toLowerCase(), 'the form has what is there now');
  await form.getByLabel('Title').fill(TITLE);
  await form.getByLabel('Genres').fill(GENRE);
  await shot('62-edit');
  await button('Save').click();
  await button(`Edit ${TITLE}`).waitFor();
  check(!(await row(TITLE).textContent()).includes('olk'), 'a genre that was taken out is gone');
  check(await searchFinds(TITLE, TITLE, true), 'it is found by its new name');
  check(await searchFinds(DRAFT, TITLE, false), 'and not by the old one');
  await page.goto(`${BASE}/listen`);
  await page.getByLabel('Genre').selectOption({ label: GENRE });
  await button(`Play ${TITLE}`).waitFor();
  check((await page.getByRole('button', { name: /^Play / }).count()) === 1, 'and under its genre, alone');
  check((await row(TITLE).getByRole('link', { name: 'CC BY-NC-SA 3.0' }).textContent()) === 'CC BY-NC-SA', 'the list has its licence');
  await button(`Play ${TITLE}`).click();
  const rights = page.getByRole('region', { name: 'Player' }).getByTestId('rights');
  await rights.waitFor();
  const links = await rights.getByRole('link').evaluateAll((all) => all.map((a) => a.href));
  check(
    (await rights.textContent()) === `${ARTIST} and friends · CC BY-NC-SA 3.0 · Source` &&
      links.join(' ') === `https://creativecommons.org/licenses/by-nc-sa/3.0/ https://example.org/${stamp}?a=1&b=2`,
    `while it plays, it says whose it is and on what terms (${await rights.textContent()})`
  );
  await shot('65-playing');
  await button(`Like ${TITLE}`).click();
  await page.locator(`[aria-pressed=true][aria-label="Like ${TITLE}"]`).waitFor();

  console.log('4. it is hidden, and shown again');
  const inTheCatalogue = async () => {
    const res = await page.request.get(`${BASE}/api/v1/tracks?limit=100`);
    return (await res.json()).items.some((t) => t.title === TITLE);
  };
  const setShown = async (press, state) => {
    await page.goto(`${BASE}/upload`);
    await button(`Edit ${TITLE}`).click();
    await button(press).click();
    await row(TITLE).getByText(state, { exact: true }).waitFor();
  };
  await setShown('Hide', 'Hidden');
  check(!(await inTheCatalogue()), 'hidden, nobody sees it');
  await page.goto(`${BASE}/library`);
  await page.getByText('No longer available').waitFor();
  check(true, 'whoever liked it is told so');
  await setShown('Show', 'Published');
  check(await inTheCatalogue(), 'shown again, it is back');
  await desk.goto(DESK);
  const changed = await waiting(TITLE).textContent();
  check(changed.includes(`It was: ${DRAFT}`), 'it was renamed, so somebody looks at it again');
  await decide(TITLE, 'Leave it');
  check((await waiting(TITLE).count()) === 0 && (await inTheCatalogue()), 'and it can be left as it is');
  await button(`Edit ${TITLE}`).click();
  const edit = row(TITLE).locator('form');
  check((await edit.getByLabel('Credit').inputValue()) === `${ARTIST} and friends`, 'the form has whose it is');
  await edit.getByLabel('Mine').check();
  await edit.getByLabel('Licence', { exact: true }).selectOption({ label: 'All rights reserved' });
  await button('Save').click();
  await row(TITLE).getByText('All rights reserved').waitFor();
  check(!(await row(TITLE).textContent()).includes('CC BY'), 'its licence can be put right as well');
  await decide(TITLE, 'Take down', 'It is somebody else’s');
  await page.reload();
  await row(TITLE).getByText('Taken down', { exact: true }).waitFor();
  await row(TITLE).getByText('It is somebody else’s').waitFor();
  await shot('67-taken-down');
  check((await row(TITLE).getByRole('button').count()) === 0 && !(await inTheCatalogue()), 'taken down, it is not its uploader’s to put back');

  console.log('5. the line breaks, and the page is closed');
  // Two parts of five megabytes and one a little shorter, and two seconds for each.
  const LONG = `Uzun ${stamp}`;
  const song = { name: 'uzun.wav', mimeType: 'audio/wav', buffer: wav(170) };
  const tried = [];
  const arrived = [];
  const partOf = (r) => /\/parts\/(\d+)$/.exec(r.url())?.[1];
  page.on('request', (r) => partOf(r) && tried.push(partOf(r)));
  page.on('response', (r) => r.ok() && partOf(r.request()) && arrived.push(partOf(r.request())));
  page.on('dialog', (d) => void d.accept());
  const until = async (so) => {
    for (let i = 0; i < 300 && !so(); i++) await page.waitForTimeout(50);
    check(so(), `got as far as it should (tried ${tried}, arrived ${arrived})`);
  };
  // The token runs out with the first of them.
  await page.route('**/parts/1', (route) =>
    route.fulfill({ status: 401, contentType: 'application/problem+json', body: '{"code":"session_expired"}' }), { times: 1 });
  await upstream(2_500_000);
  await page.getByLabel('File').setInputFiles(song);
  await page.getByLabel('Title').fill(LONG);
  await page.getByLabel('Artist').fill(ARTIST);
  await sayItIsMine();
  await button('Upload').click();
  await row(LONG).getByText('Sending').waitFor();
  await link('Catalogue').click();
  await page.getByLabel('Genre').waitFor();
  await until(() => arrived.length === 1 && tried.length === 3);
  check(true, 'it goes on while its sender is on another page');

  const connected = (on) =>
    cdp.send('Network.emulateNetworkConditions', { offline: !on, latency: 0, downloadThroughput: -1, uploadThroughput: 2_500_000 });
  await link('Library').click();
  await link('Upload').click();
  await row(LONG).getByText('Sending').waitFor();
  await connected(false);
  await row(LONG).getByText('It goes on by itself').waitFor();
  await shot('63-interrupted');
  await connected(true);
  await until(() => arrived.length === 2);
  check(arrived.join() === '1,2', 'the line breaks, and it goes on by itself with the part that was lost');

  await page.reload();
  await row(LONG).getByText('Unfinished').waitFor();
  const there = Number(await row(LONG).getByRole('progressbar').getAttribute('value'));
  check(there > 65 && there < 75, `after a reload it says how much is there (${there}%)`);
  await shot('64-unfinished');
  const again = page.getByLabel(`The file of ${LONG}`);
  await again.setInputFiles({ ...song, buffer: wav(169) });
  await row(LONG).getByText('That is another file').waitFor();
  check(true, 'another file is turned away');
  const before = tried.length;
  await again.setInputFiles(song);
  await row(LONG).getByText('In review').waitFor({ timeout: 60000 });
  check(tried.slice(before).join() === '3', `and the right one goes on from there (sent ${tried.slice(before)})`);
  await decide(LONG, 'Publish');
  await searchFinds(LONG, LONG, true);
  const mine = await page.request.get(`${BASE}/api/v1/search?q=${encodeURIComponent(LONG)}`).then((r) => r.json());
  check(mine.tracks[0]?.durationMs === 170000, `as long as the file was (${mine.tracks[0]?.durationMs} ms)`);

  // A line that is not broken but dead: nothing comes back, and nobody says so.
  await page.clock.install();
  await page.reload();
  await page.route('**/parts/1', () => {}, { times: 1 });
  await page.getByLabel('File').setInputFiles(song);
  await page.getByLabel('Title').fill('Changed my mind');
  await page.getByLabel('Artist').fill(ARTIST);
  await sayItIsMine();
  await button('Upload').click();
  await row('Changed my mind').getByText('Sending').waitFor();
  await page.clock.fastForward(31_000);
  await row('Changed my mind').getByText('It goes on by itself').waitFor();
  check(true, 'half a minute of silence counts as a break');
  await button('Discard Changed my mind').click();
  await row('Changed my mind').waitFor({ state: 'detached' });
  await upstream(-1);
  await page.reload();
  await row(LONG).waitFor();
  check((await row('Changed my mind').count()) === 0, 'one that is discarded is gone');
  await button(`Edit ${LONG}`).click();
  await button('Hide').click();
  await row(LONG).getByText('Hidden', { exact: true }).waitFor();

  console.log('6. it is nobody else’s');
  await arrive('other');
  await page.goto(`${BASE}/upload`);
  await page.getByText('Nothing yet.', { exact: true }).waitFor();
  check((await row(TITLE).count()) === 0, 'somebody else does not have it on their list');
  await page.route('**/api/v1/me/uploads*', async (route) => {
    const res = await route.fetch();
    await route.fulfill({ response: res, json: { ...(await res.json()), mayUpload: false } });
  });
  await page.reload();
  await page.getByText('by invitation').waitFor();
  check((await page.getByLabel('File').count()) === 0, 'and who is not invited is told before they choose a file');
  check(forbidden.length === 0, `no page asked for what its policy forbids ${forbidden}`);
} catch (err) {
  console.error(`\n  FAIL ${err.message}`, lost);
  await shot('69-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
