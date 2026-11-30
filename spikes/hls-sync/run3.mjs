/**
 * Pass 3. Pass 2 hinted that at playbackRate 1.0 the media clock advanced
 * 1.00123x the wall clock -- which would be ~74 ms of drift per minute and
 * would eat the whole 250 ms budget on its own. A 4-second window cannot tell
 * that apart from noise, so: 90 seconds, 2 Hz, least-squares fit, two players
 * at once to see whether they skew together or independently.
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
  try { const p = join(MEDIA, decodeURIComponent(req.url.split('?')[0]));
    const b = await readFile(p);
    res.writeHead(200, { 'content-type': TYPES[extname(p)] ?? 'application/octet-stream',
      'cache-control': 'no-store' }); res.end(b);
  } catch { res.writeHead(404).end('no'); }
});
await new Promise((r) => srv.listen(0, '127.0.0.1', r));
const BASE = `http://127.0.0.1:${srv.address().port}`;
const f = (n, d = 1) => Number(n).toFixed(d);

/** Least-squares slope of currentTime against wall clock. 1.0 = perfect. */
function slope(samples) {
  const w0 = samples[0][0];
  const xs = samples.map(([w]) => (w - w0) / 1000), ys = samples.map(([, c]) => c);
  const n = xs.length, mx = xs.reduce((a, b) => a + b) / n, my = ys.reduce((a, b) => a + b) / n;
  let num = 0, den = 0;
  for (let i = 0; i < n; i++) { num += (xs[i] - mx) * (ys[i] - my); den += (xs[i] - mx) ** 2; }
  const m = num / den, b = my - m * mx;
  const resid = xs.map((x, i) => (ys[i] - (m * x + b)) * 1000);
  return { slope: m, maxResidMs: Math.max(...resid.map(Math.abs)), spanS: xs[n - 1] };
}

const browser = await chromium.launch({
  args: ['--no-sandbox', '--autoplay-policy=no-user-gesture-required'] });
const mk = async () => {
  const ctx = await browser.newContext(); const pg = await ctx.newPage();
  await pg.goto(`${BASE}/harness.html`);
  await pg.evaluate((u) => window.H.load(u), `${BASE}/seg2s/index.m3u8`);
  return { ctx, pg };
};

const A = await mk(), B = await mk();
const at = Date.now() + 400;
await Promise.all([A.pg.evaluate((w) => window.H.startAt(w), at),
                   B.pg.evaluate((w) => window.H.startAt(w), at)]);
await Promise.all([A.pg.evaluate(() => window.H.startSampling(2)),
                   B.pg.evaluate(() => window.H.startSampling(2))]);
console.log('sampling 90s at 2 Hz, playbackRate 1.0 throughout...');
await new Promise((r) => setTimeout(r, 90_000));
const [as, bs] = await Promise.all([A.pg.evaluate(() => window.H.stopSampling()),
                                    B.pg.evaluate(() => window.H.stopSampling())]);
const sa = slope(as), sb = slope(bs);

console.log(`\n${'='.repeat(66)}\nmedia clock vs system clock, playbackRate 1.0\n${'='.repeat(66)}`);
for (const [name, s] of [['player A', sa], ['player B', sb]]) {
  const ppm = (s.slope - 1) * 1e6;
  console.log(`  ${name}: slope ${f(s.slope, 7)}  (${f(ppm, 0)} ppm, ` +
    `${f((s.slope - 1) * 60_000, 1)}ms drift per minute of playback)`);
  console.log(`    fit over ${f(s.spanS, 1)}s, worst residual ${f(s.maxResidMs, 1)}ms`);
}
const rel = (sa.slope - sb.slope) * 60_000;
console.log(`\n  A relative to B: ${f(rel, 2)}ms per minute`);
console.log(rel === 0 || Math.abs(rel) < 1
  ? '  -> the two players share one clock, as two contexts on one machine must.\n' +
    '     Inter-machine skew is NOT measurable in this environment.'
  : '  -> the two players skew independently.');
await browser.close(); srv.close();
await writeFile(new URL('./results-pass3.json', import.meta.url),
  JSON.stringify({ A: sa, B: sb, relativeMsPerMin: rel }, null, 2));
