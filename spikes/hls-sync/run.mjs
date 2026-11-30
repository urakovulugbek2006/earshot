/**
 * Does a 2-second HLS ladder actually permit sub-250 ms room sync, and is seek
 * granularity really "bounded by segment duration" as ADR-0006 claims?
 *
 * Measured against two ladders built from one source file, so the comparison is
 * of the decision rather than of the current choice.
 */
import { createRequire } from 'node:module';
import { createServer } from 'node:http';

/* Playwright is installed globally here and reachable through NODE_PATH, which
   ESM bare-specifier resolution ignores. CJS resolution honours it. */
const { chromium } = createRequire(import.meta.url)('playwright');
import { readFile } from 'node:fs/promises';
import { extname, join } from 'node:path';

const MEDIA = new URL('./media/', import.meta.url).pathname;
const TYPES = { '.html': 'text/html', '.js': 'text/javascript',
  '.m3u8': 'application/vnd.apple.mpegurl', '.ts': 'video/mp2t', '.wav': 'audio/wav' };

const srv = createServer(async (req, res) => {
  try {
    const p = join(MEDIA, decodeURIComponent(req.url.split('?')[0]));
    const body = await readFile(p);
    res.writeHead(200, { 'content-type': TYPES[extname(p)] ?? 'application/octet-stream',
      'cache-control': 'no-store', 'access-control-allow-origin': '*' });
    res.end(body);
  } catch { res.writeHead(404).end('no'); }
});
await new Promise((r) => srv.listen(0, '127.0.0.1', r));
const BASE = `http://127.0.0.1:${srv.address().port}`;

/* ── statistics ──────────────────────────────────────────────────────────── */
const pct = (xs, p) => { const s = [...xs].sort((a, b) => a - b);
  return s[Math.min(s.length - 1, Math.floor(p / 100 * s.length))]; };
const max = (xs) => Math.max(...xs);
const mean = (xs) => xs.reduce((a, b) => a + b, 0) / xs.length;
const f = (n, d = 1) => n.toFixed(d);

/** currentTime of series B interpolated onto the wall-clock times of series A. */
function drift(A, B) {
  const out = [];
  let j = 0;
  for (const [w, ctA] of A) {
    while (j < B.length - 2 && B[j + 1][0] < w) j++;
    const [w0, c0] = B[j], [w1, c1] = B[j + 1] ?? B[j];
    if (w < w0 || w > w1 || w1 === w0) continue;
    const ctB = c0 + (c1 - c0) * ((w - w0) / (w1 - w0));
    out.push({ w, ms: (ctA - ctB) * 1000 });
  }
  return out;
}

const browser = await chromium.launch({
  args: ['--no-sandbox', '--autoplay-policy=no-user-gesture-required'],
});

async function page(ladder) {
  const ctx = await browser.newContext();
  const pg = await ctx.newPage();
  pg.on('pageerror', (e) => console.error('  [page error]', e.message));
  await pg.goto(`${BASE}/harness.html`);
  const info = await pg.evaluate((u) => window.H.load(u), `${BASE}/${ladder}/index.m3u8`);
  return { ctx, pg, info };
}

const report = {};

for (const ladder of ['seg2s', 'seg6s']) {
  const segDur = ladder === 'seg2s' ? 2.005 : 6.0;
  const R = (report[ladder] = {});
  console.log(`\n${'='.repeat(64)}\n${ladder}  (nominal segment ${segDur}s)\n${'='.repeat(64)}`);

  /* ── E1: seek accuracy and seek cost ─────────────────────────────────── */
  {
    const { ctx, pg, info } = await page(ladder);
    console.log(`loaded: duration ${f(info.duration, 3)}s, ${info.levels} level(s)`);
    await pg.evaluate((w) => window.H.startAt(w), Date.now() + 100);
    const targets = [10.37, 23.91, 45.13, 61.77, 88.44,
      segDur * 5 + 0.01, segDur * 7 - 0.01];
    const rows = [];
    for (const t of targets) rows.push(await pg.evaluate((x) => window.H.seek(x), t));
    R.seek = rows;
    console.log('\n  target      landed    error      seeked    audible-again');
    for (const r of rows) {
      console.log(`  ${f(r.target, 3).padStart(7)}s  ${f(r.landed, 3).padStart(8)}s  ` +
        `${f(r.errorMs, 1).padStart(7)}ms  ${f(r.seekedMs, 0).padStart(6)}ms  ` +
        `${r.resumeMs === null ? '     n/a' : f(r.resumeMs, 0).padStart(6) + 'ms'}`);
    }
    const errs = rows.map((r) => Math.abs(r.errorMs));
    R.seekMaxErr = max(errs);
    console.log(`\n  |error|  max ${f(max(errs))}ms   mean ${f(mean(errs))}ms`);
    console.log(`  audible-again  max ${f(max(rows.map((r) => r.resumeMs ?? 0)), 0)}ms`);
    await ctx.close();
  }

  /* ── E2/E5: coordinated start, then free-running drift ───────────────── */
  {
    const A = await page(ladder), B = await page(ladder);
    const at = Date.now() + 400;
    const [sa, sb] = await Promise.all([
      A.pg.evaluate((w) => window.H.startAt(w), at),
      B.pg.evaluate((w) => window.H.startAt(w), at),
    ]);
    R.start = { aLate: sa.lateBy, bLate: sb.lateBy, spread: Math.abs(sa.lateBy - sb.lateBy) };
    console.log(`\n  coordinated start: A late ${f(sa.lateBy, 1)}ms, ` +
      `B late ${f(sb.lateBy, 1)}ms, spread ${f(R.start.spread, 1)}ms`);

    await Promise.all([A.pg.evaluate(() => window.H.startSampling(20)),
      B.pg.evaluate(() => window.H.startSampling(20))]);
    const RUN = 45_000;
    await new Promise((r) => setTimeout(r, RUN));
    const [as, bs] = await Promise.all([A.pg.evaluate(() => window.H.stopSampling()),
      B.pg.evaluate(() => window.H.stopSampling())]);
    const d = drift(as, bs).map((x) => Math.abs(x.ms));
    R.drift = { n: d.length, max: max(d), p95: pct(d, 95), mean: mean(d) };
    console.log(`  free-running drift over ${RUN / 1000}s, no correction (${d.length} samples):`);
    console.log(`    max ${f(R.drift.max)}ms   p95 ${f(R.drift.p95)}ms   mean ${f(R.drift.mean)}ms`);
    await A.ctx.close(); await B.ctx.close();
  }

  /* ── E3: does playbackRate give us the correction authority doc 04 assumes? */
  {
    const { ctx, pg } = await page(ladder);
    await pg.evaluate((w) => window.H.startAt(w), Date.now() + 100);
    await new Promise((r) => setTimeout(r, 1500));
    const rates = [];
    for (const rate of [1.02, 0.98, 1.0]) {
      const t0 = await pg.evaluate((x) => window.H.setRate(x), rate);
      await new Promise((r) => setTimeout(r, 4000));
      const t1 = await pg.evaluate(() => window.H.now());
      const observed = (t1.ct - t0.ct) / ((t1.wall - t0.wall) / 1000);
      rates.push({ asked: rate, observed });
      console.log(`\n  playbackRate ${rate}: media advanced ${f(observed, 4)}× wall clock ` +
        `(error ${f((observed - rate) * 100, 2)}%)`);
    }
    R.rates = rates;
    await ctx.close();
  }

  /* ── E4: stalls, and whether they cluster on segment boundaries ──────── */
  {
    const { ctx, pg } = await page(ladder);
    await pg.evaluate((w) => window.H.startAt(w), Date.now() + 100);
    const frames = await pg.evaluate(() => window.H.sampleFrames(25_000));
    const stalls = [];
    for (let i = 1; i < frames.length; i++) {
      const dw = frames[i][0] - frames[i - 1][0];
      const dc = (frames[i][1] - frames[i - 1][1]) * 1000;
      if (dw > 30 && dc < dw * 0.25) stalls.push({ at: frames[i - 1][1], gapMs: dw, advancedMs: dc });
    }
    R.stalls = stalls;
    console.log(`\n  ${frames.length} animation-frame samples over 25s, ` +
      `${stalls.length} stall(s) where media advanced <25% of wall time`);
    for (const s of stalls.slice(0, 8)) {
      console.log(`    at ${f(s.at, 3)}s (${f(s.at % segDur, 3)}s into a segment): ` +
        `${f(s.gapMs, 0)}ms wall, ${f(s.advancedMs, 0)}ms media`);
    }
    await ctx.close();
  }
}

await browser.close();
srv.close();
console.log(`\n${'='.repeat(64)}`);
console.log('summary');
console.log('='.repeat(64));
for (const [k, v] of Object.entries(report)) {
  console.log(`${k}: seek |err| max ${f(v.seekMaxErr)}ms · start spread ${f(v.start.spread)}ms · ` +
    `drift p95 ${f(v.drift.p95)}ms max ${f(v.drift.max)}ms · stalls ${v.stalls.length}`);
}
await (await import('node:fs/promises')).writeFile(
  new URL('./results.json', import.meta.url), JSON.stringify(report, null, 2));
console.log('\nraw results -> spikes/hls-sync/results.json');
