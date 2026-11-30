/**
 * Pass 2. Three things pass 1 could not answer:
 *
 *   1. Where is the audio *actually* after a mid-segment seek? Pass 1 read
 *      currentTime back and got its own assignment returned.
 *   2. Does playbackRate give the correction authority doc 04 assumes?
 *      (Pass 1 had a bug in the driver and printed NaN.)
 *   3. Is the 2s-vs-6s difference in start spread real, or one noisy sample?
 */
import { createRequire } from 'node:module';
import { createServer } from 'node:http';
import { readFile, writeFile } from 'node:fs/promises';
import { extname, join } from 'node:path';
const { chromium } = createRequire(import.meta.url)('playwright');

const MEDIA = new URL('./media/', import.meta.url).pathname;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript',
  '.m3u8': 'application/vnd.apple.mpegurl', '.ts': 'video/mp2t' };
const srv = createServer(async (req, res) => {
  try {
    const p = join(MEDIA, decodeURIComponent(req.url.split('?')[0]));
    const b = await readFile(p);
    res.writeHead(200, { 'content-type': TYPES[extname(p)] ?? 'application/octet-stream',
      'cache-control': 'no-store' }); res.end(b);
  } catch { res.writeHead(404).end('no'); }
});
await new Promise((r) => srv.listen(0, '127.0.0.1', r));
const BASE = `http://127.0.0.1:${srv.address().port}`;

const f = (n, d = 1) => Number(n).toFixed(d);
const mean = (xs) => xs.reduce((a, b) => a + b, 0) / xs.length;
const sd = (xs) => Math.sqrt(mean(xs.map((x) => (x - mean(xs)) ** 2)));
const pct = (xs, p) => { const s = [...xs].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.floor(p / 100 * s.length))]; };

const browser = await chromium.launch({
  args: ['--no-sandbox', '--autoplay-policy=no-user-gesture-required'] });

async function page(ladder) {
  const ctx = await browser.newContext();
  const pg = await ctx.newPage();
  pg.on('pageerror', (e) => console.error('  [page error]', e.message));
  await pg.goto(`${BASE}/harness.html`);
  await pg.evaluate((u) => window.H.load(u), `${BASE}/${ladder}/index.m3u8`);
  return { ctx, pg };
}

/** currentTime minus the nearest whole second, at the moment a click is heard.
 *  The source clicks on every whole second, so this is the constant offset
 *  between what currentTime claims and what a listener is hearing. */
const offsets = (hits) => hits.map(([, ct]) => (ct - Math.round(ct)) * 1000);

const out = {};
console.log('='.repeat(66));
console.log('1. is the audio really where currentTime says it is?');
console.log('='.repeat(66));

for (const ladder of ['seg2s', 'seg6s']) {
  const segDur = ladder === 'seg2s' ? 2.005333 : 6.016;
  const { ctx, pg } = await page(ladder);
  await pg.evaluate((w) => window.H.startAt(w), Date.now() + 100);

  const base = await pg.evaluate(() => window.H.detectClicks(5000));
  if (base.acState !== 'running') {
    console.log(`\n${ladder}: AudioContext is "${base.acState}" -- no ground truth available here.`);
    await ctx.close(); continue;
  }
  const b = offsets(base.hits);
  console.log(`\n${ladder}  (AudioContext ${base.acState}, ${base.sampleRate} Hz, ` +
    `baseLatency ${f((base.baseLatency ?? 0) * 1000, 1)}ms)`);
  console.log(`  from a cold start: ${base.hits.length} clicks heard, ` +
    `offset mean ${f(mean(b))}ms  sd ${f(sd(b))}ms`);

  /* Seek deliberately into the middle of a segment. If seek granularity really
     were bounded by segment duration, the audible position would fall back to
     the segment start and this offset would move by up to a whole segment. */
  const rows = [];
  for (const mid of [0.37, 0.91, 1.63]) {
    const target = segDur * 9 + mid * segDur;
    await pg.evaluate((x) => window.H.seek(x), target);
    const after = await pg.evaluate(() => window.H.detectClicks(4000));
    const o = offsets(after.hits);
    const shift = mean(o) - mean(b);
    rows.push({ target, intoSegment: target % segDur, clicks: after.hits.length,
      offsetMs: mean(o), shiftMs: shift });
    console.log(`  seek to ${f(target, 3)}s (${f(target % segDur, 3)}s into segment ` +
      `${Math.floor(target / segDur)}): offset ${f(mean(o))}ms, ` +
      `shift vs cold start ${f(shift)}ms  [${after.hits.length} clicks]`);
  }
  out[ladder] = { baselineOffsetMs: mean(b), baselineSdMs: sd(b), seeks: rows };
  await ctx.close();
}

console.log(`\n${'='.repeat(66)}`);
console.log('2. playbackRate as a correction mechanism');
console.log('='.repeat(66));
{
  const { ctx, pg } = await page('seg2s');
  await pg.evaluate((w) => window.H.startAt(w), Date.now() + 100);
  await new Promise((r) => setTimeout(r, 1500));
  const rows = [];
  for (const rate of [1.02, 0.98, 1.002, 1.0]) {
    const t0 = await pg.evaluate((x) => window.H.setRate(x), rate);
    await new Promise((r) => setTimeout(r, 4000));
    const t1 = await pg.evaluate(() => window.H.now());
    const observed = (t1.ct - t0.ct) / ((t1.wall - t0.at) / 1000);
    rows.push({ asked: rate, observed, errPct: (observed / rate - 1) * 100 });
    console.log(`  asked ${rate}  ->  observed ${f(observed, 5)}×  ` +
      `(off by ${f((observed / rate - 1) * 100, 3)}%)   ` +
      `recovers 250ms of drift in ${f(0.25 / Math.abs(rate - 1), 1)}s`);
  }
  out.rates = rows;
  await ctx.close();
}

console.log(`\n${'='.repeat(66)}`);
console.log('3. coordinated start and drift, 3 runs per ladder');
console.log('='.repeat(66));
for (const ladder of ['seg2s', 'seg6s']) {
  const starts = [], p95s = [], maxs = [];
  for (let run = 0; run < 3; run++) {
    const A = await page(ladder), B = await page(ladder);
    const at = Date.now() + 400;
    const [sa, sb] = await Promise.all([
      A.pg.evaluate((w) => window.H.startAt(w), at),
      B.pg.evaluate((w) => window.H.startAt(w), at)]);
    starts.push(Math.abs(sa.lateBy - sb.lateBy));
    await Promise.all([A.pg.evaluate(() => window.H.startSampling(20)),
      B.pg.evaluate(() => window.H.startSampling(20))]);
    await new Promise((r) => setTimeout(r, 30_000));
    const [as, bs] = await Promise.all([A.pg.evaluate(() => window.H.stopSampling()),
      B.pg.evaluate(() => window.H.stopSampling())]);
    const d = [];
    let j = 0;
    for (const [w, ctA] of as) {
      while (j < bs.length - 2 && bs[j + 1][0] < w) j++;
      const [w0, c0] = bs[j], [w1, c1] = bs[j + 1] ?? bs[j];
      if (w < w0 || w > w1 || w1 === w0) continue;
      d.push(Math.abs((ctA - (c0 + (c1 - c0) * ((w - w0) / (w1 - w0)))) * 1000));
    }
    p95s.push(pct(d, 95)); maxs.push(Math.max(...d));
    console.log(`  ${ladder} run ${run + 1}: start spread ${f(starts[run])}ms, ` +
      `drift p95 ${f(pct(d, 95))}ms, max ${f(Math.max(...d))}ms`);
    await A.ctx.close(); await B.ctx.close();
  }
  out[`${ladder}_repeats`] = { starts, p95s, maxs };
  console.log(`  ${ladder} across 3 runs: start spread ${starts.map((x) => f(x)).join(' / ')}ms` +
    `   drift p95 ${p95s.map((x) => f(x)).join(' / ')}ms`);
}

await browser.close(); srv.close();
await writeFile(new URL('./results-pass2.json', import.meta.url), JSON.stringify(out, null, 2));
console.log('\nraw -> spikes/hls-sync/results-pass2.json');
