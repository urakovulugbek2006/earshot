/**
 * A file sent from a browser, and the track it becomes: published, renamed,
 * hidden and shown again.
 *
 * Usage: the whole stack must be up, worker and search engine included, with
 * UPLOADERS letting anybody in. It leaves its track hidden.
 */
import { createRequire } from 'node:module';
import { mkdirSync } from 'node:fs';
const { chromium } = createRequire(import.meta.url)('playwright');

const BASE = process.env.WEB_URL ?? 'http://127.0.0.1:3000';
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
let page;
const shot = async (name) => {
  if (SHOTS) await page.screenshot({ path: `${SHOTS}/${name}.png`, scale: 'css', fullPage: true });
};
const button = (name) => page.getByRole('button', { name, exact: true });
const link = (name) => page.getByRole('link', { name, exact: true });
const row = (title) => page.locator('li').filter({ hasText: title });

/** Somebody new, in a browser of their own. */
async function arrive(who) {
  page = await (await browser.newContext({ viewport: { width: 375, height: 760 } })).newPage();
  page.setDefaultTimeout(15000);
  await page.goto(BASE, { waitUntil: 'networkidle' });
  await button('Create an account').click();
  await page.getByLabel('Email').fill(`${who}-${Date.now()}@example.com`);
  await page.getByLabel('Password').fill('correct horse battery');
  await button('Create account').click();
  await page.getByText('session open').waitFor();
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
  await row(DRAFT).getByText(/Waiting|Processing/).waitFor();
  await upstream(-1);
  const sent = await page.evaluate(() => window.sent);
  check(
    sent.some((v) => v > 0 && v < 100) && sent.every((v, i) => i === 0 || v >= sent[i - 1]),
    'it says how much of it has gone'
  );
  await shot('60-sent');
  await row(DRAFT).getByText('Published').waitFor({ timeout: 60000 });
  check(true, 'and, without being asked again, that it is published');

  console.log('2. one that is not music');
  await page.getByLabel('File').setInputFiles({ name: 'song.mp3', mimeType: 'audio/mpeg', buffer: Buffer.from('la la la') });
  await page.getByLabel('Title').fill('Words');
  await button('Upload').click();
  await row('Words').getByText('not an MP3, FLAC, WAV or M4A').waitFor({ timeout: 60000 });
  check((await row('Words').getByRole('button').count()) === 0, 'fails, and says why in words');
  await shot('61-failed');

  console.log('3. what was wrong about it is put right');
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
  await setShown('Hide', 'Hidden');

  console.log('5. it is nobody else’s');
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
} catch (err) {
  console.error(`\n  FAIL ${err.message}`);
  await shot('69-failure');
  failures++;
} finally {
  await browser.close();
}

console.log(failures === 0 ? '\nall good' : `\n${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
