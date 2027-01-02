/**
 * How much is too much, in this process and in a real Redis, which comes and
 * goes. Without REDIS_URL the second half is left out.
 */
import assert from 'node:assert/strict';
import { subscribe } from 'node:diagnostics_channel';
import { readFileSync } from 'node:fs';
import { connect, createServer, type AddressInfo, type Server, type Socket } from 'node:net';
import { after, before, beforeEach, describe, it } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';

import type { FastifyInstance, LightMyRequestResponse, RouteOptions } from 'fastify';
import { parse } from 'yaml';

import { makeAccessTokenMinter } from '@earshot/identity';

import { makeVerifier } from '../src/access-token.ts';
import { makeApp, type BffDeps } from '../src/app.ts';
import { guesses, localLimiter, networkOf, redisLimiter, type Limiter } from '../src/limits.ts';

const REDIS = process.env['REDIS_URL'];
const three = { key: 'k', most: 3, everyMs: 100 };

function counts(name: string, make: () => { limiter: Limiter; pass: (ms: number) => Promise<void> | void }) {
  describe(name, () => {
    let limiter: Limiter;
    let pass: (ms: number) => Promise<void> | void;
    before(() => void ({ limiter, pass } = make()));
    after(() => limiter.close());
    const take = (key: string, more = {}) => limiter.take([{ ...three, key, ...more }]);

    it('gives as many as there are, and then one at a time', async () => {
      await pass(0);
      const first = [];
      for (let i = 0; i < 3; i++) first.push(await take('a'));
      assert.deepEqual(first, [0, 0, 0]);
      const wait = await take('a');
      assert.ok(wait > 50 && wait <= 100, `to wait ${wait} ms`);
      assert.equal(await take('b'), 0, 'somebody else is somebody else');
      await pass(wait + 5);
      assert.equal(await take('a'), 0);
      assert.ok((await take('a')) > 0);
    });

    it('takes nothing from one when another is empty', async () => {
      for (let i = 0; i < 3; i++) await take('full', { everyMs: 60_000 });
      const both = [{ ...three, key: 'full', everyMs: 60_000 }, { ...three, key: 'other', everyMs: 60_000 }];
      for (let i = 0; i < 9; i++) assert.ok((await limiter.take(both)) > 50_000);
      assert.equal(await take('other', { everyMs: 60_000 }), 0);
    });

    it('has back what is given back, and no more than there was', async () => {
      const slow = { ...three, key: 'back', everyMs: 60_000 };
      for (let i = 0; i < 20; i++) {
        assert.equal(await limiter.take([slow]), 0, `the ${i + 1}th`);
        await limiter.giveBack([slow]);
      }
      await limiter.giveBack([slow, slow]);
      let got = 0;
      while ((await limiter.take([slow])) === 0) got++;
      assert.equal(got, 3);
    });

    it('does not give one of them twice', async () => {
      const all = await Promise.all(Array.from({ length: 50 }, () => take('rush', { everyMs: 60_000 })));
      assert.equal(all.filter((wait) => wait === 0).length, 3);
    });
  });
}

let clock = 1_000_000;
counts('counted here', () => ({ limiter: localLimiter(() => clock), pass: (ms) => void (clock += ms) }));
const prefix = `test:${process.pid}:${Date.now()}:`;
// What Redis refuses is counted here instead, which would look like success.
const refused: string[] = [];
const log = (m: string) => void refused.push(m);
if (REDIS) {
  counts('counted in Redis', () => ({ limiter: redisLimiter(REDIS, { prefix, log }), pass: (ms) => sleep(ms || 100) }));
  it('and it was Redis that counted', () => assert.deepEqual(refused, []));
}

it('forgets whoever has not been here for a while', async () => {
  let now = 0;
  const limiter = localLimiter(() => now);
  for (let i = 0; i < 1000; i++) await limiter.take([{ ...three, key: String(i) }]);
  now = 120_000;
  await limiter.take([three]);
  assert.equal(limiter.size(), 1);
});

describe('Redis that comes and goes', { skip: !REDIS }, () => {
  const behind = new URL(REDIS ?? 'redis://none');
  const open = new Set<Socket>();
  const logged: string[] = [];
  let silent = false;
  let door: Server;
  let limiter: Limiter;
  const start = (port: number) =>
    new Promise<void>((up) => {
      door = createServer((from) => {
        const to = connect(Number(behind.port || 6379), behind.hostname);
        for (const s of [from, to]) open.add(s.on('error', () => {}).on('close', () => (from.destroy(), to.destroy())));
        from.on('data', (d) => silent || to.write(d));
        to.on('data', (d) => silent || from.write(d));
      }).listen(port, '127.0.0.1', up);
    });
  const until = async (so: () => boolean) => {
    for (let i = 0; i < 100 && !so(); i++) await sleep(50);
    assert.ok(so(), logged.join('; '));
  };
  before(async () => {
    await start(0);
    limiter = redisLimiter(`redis://127.0.0.1:${(door.address() as AddressInfo).port}`, {
      prefix: `${prefix}door:`,
      patienceMs: 100,
      log: (m) => void logged.push(m),
    });
  });
  after(async () => {
    await limiter.close();
    for (const s of open) s.destroy();
    door.close();
  });

  it('turns nobody away, goes on counting, and is used again when it is back', async () => {
    const { port } = door.address() as AddressInfo;
    const slow = { ...three, key: 'x', everyMs: 60_000 };
    await sleep(200);
    door.close();
    for (const s of open) s.destroy();
    await until(() => logged.length === 1);
    const waits = [];
    for (let i = 0; i < 4; i++) waits.push(await limiter.take([slow]));
    assert.ok(waits.slice(0, 3).every((w) => w === 0) && waits[3]! > 0, String(waits));
    await start(port);
    await until(() => logged.length === 2);
    assert.match(logged[1]!, /again/);
    assert.equal(await limiter.take([slow]), 0, 'which is another count');
  });

  it('is not waited for again and again when it says nothing', async () => {
    silent = true;
    const began = performance.now();
    for (let i = 0; i < 50; i++) await limiter.take([{ ...three, key: `s${i}` }]);
    const took = performance.now() - began;
    assert.ok(took < 400, `fifty took ${took} ms`);
  });
});

describe('an address', () => {
  for (const [given, network] of [
    ['203.0.113.9', '203.0.113.9'],
    ['::ffff:203.0.113.9', '203.0.113.9'],
    ['2001:db8:1:2:3:4:5:6', '2001:db8:1:2'],
    ['2001:DB8:0001:2::1', '2001:db8:1:2'],
    ['2001:db8::1', '2001:db8:0:0'],
    ['::1', '0:0:0:0'],
  ] as const) {
    it(given, () => assert.equal(networkOf(given), network));
  }
});

it('nobody can keep somebody out of their account from one address', () => {
  const [, here, everywhere] = guesses('203.0.113.9', 'a@example.com');
  assert.ok(here!.everyMs > everywhere!.everyMs && here!.most < everywhere!.most);
});

const SECRET = 'test-secret-at-least-32-chars-long';
const json = { 'content-type': 'application/json' };
const routes: RouteOptions[] = [];
subscribe('fastify.initialization', (made) => {
  (made as { fastify: FastifyInstance }).fastify.addHook('onRoute', (route) => void routes.push(route));
});

describe('the door', () => {
  let app: FastifyInstance;
  let asked: string[];
  let login: () => Promise<unknown>;
  const answered = (of: string) => async () => {
    asked.push(of);
    return { ok: true, status: 200, body: { items: [], tracks: [], artists: [], albums: [] } };
  };
  /** Every method there could be, answering with nothing in particular. */
  const anything = (of: string) => new Proxy({}, { get: (_, name) => answered(`${of}.${String(name)}`) });

  beforeEach(async () => {
    asked = [];
    routes.length = 0;
    login = async () => ({ ok: false, status: 401, problem: { code: 'invalid_credentials' } });
    app = makeApp({
      identity: new Proxy({}, { get: (_, name) => (name === 'login' ? () => login() : answered(`identity.${String(name)}`)) }),
      catalog: anything('catalog'),
      social: anything('social'),
      library: anything('library'),
      playback: anything('playback'),
      analytics: anything('analytics'),
      verifyAccessToken: makeVerifier(SECRET),
      secureCookies: true,
      limiter: localLimiter(),
      trustProxy: '127.0.0.1',
    } as unknown as BffDeps);
    await app.ready();
  });

  const as = async (user: string) => ({
    authorization: `Bearer ${(await makeAccessTokenMinter(SECRET).mint(user as never, new Date())).token}`,
  });
  const ids = ['11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222'];
  /** How many are let through before one is not, and that one. */
  async function untilRefused(ask: () => Promise<LightMyRequestResponse>, atMost = 1000) {
    for (let n = 0; n < atMost; n++) {
      const res = await ask();
      if (res.statusCode === 429) return { n, res };
    }
    return assert.fail(`not in ${atMost}`);
  }
  const guess = (email: string, from = '203.0.113.9') =>
    app.inject({
      method: 'POST',
      url: '/api/v1/auth/login',
      headers: { 'x-forwarded-for': from },
      payload: { email, password: 'correct horse battery' },
    });

  it('asks who it is of everything that the contract does not leave open', async () => {
    const contract = parse(readFileSync(new URL('../../../packages/contracts/openapi/bff.yaml', import.meta.url), 'utf8'));
    const openTo = new Set<string>(['GET /api/v1/health']);
    for (const [path, of] of Object.entries<Record<string, { security?: unknown[] }>>(contract.paths)) {
      for (const [method, op] of Object.entries(of)) {
        if (op.security) openTo.add(`${method.toUpperCase()} /api/v1${path.replace(/\{(\w+)\}/g, ':$1')}`);
      }
    }
    let closed = 0;
    for (const { method, url } of routes) {
      for (const verb of [method].flat()) {
        if (verb === 'HEAD' || openTo.has(`${verb} ${url}`)) continue;
        for (const headers of [{}, { authorization: 'Bearer no' }]) {
          const res: LightMyRequestResponse = await app.inject({
            method: verb as 'GET',
            url: url.replace(/:\w+/g, ids[0]!),
            headers: { ...headers, 'x-forwarded-for': `198.51.100.${closed % 250}` },
          });
          assert.equal(res.statusCode, 401, `${verb} ${url}`);
        }
        closed++;
      }
    }
    assert.ok(closed > 30, `only ${closed} routes were looked at`);
    assert.deepEqual(asked, [], 'and nobody behind it hears of a stranger');
  });

  it('lets somebody guess ten times, and other people from there go on', async () => {
    const { n, res } = await untilRefused(() => guess('a@example.com'));
    assert.equal(n, 10);
    assert.equal(res.json().code, 'rate_limited');
    assert.ok(Number(res.headers['retry-after']) >= 1 && Number(res.headers['retry-after']) <= 60);
    assert.equal((await guess(' A@Example.com ')).statusCode, 429, 'the same address in capitals');
    assert.equal((await guess('b@example.com')).statusCode, 401);
    assert.equal((await guess('a@example.com', '198.51.100.7')).statusCode, 401, 'its owner, at home');
  });

  it('counts guesses at a list of people, and those at one from everywhere', async () => {
    let i = 0;
    assert.equal((await untilRefused(() => guess(`p${i++}@example.com`))).n, 30);
    const far = await untilRefused(() => guess('c@example.com', `10.0.${i >> 8}.${i++ & 255}`));
    assert.equal(far.n, 100);
  });

  it('does not count those who know their password', async () => {
    login = async () => ({ ok: true, status: 200, body: { refreshExpiresAt: new Date().toISOString(), refreshToken: 'x' } });
    for (let i = 0; i < 60; i++) assert.equal((await guess('a@example.com')).statusCode, 200);
  });

  it('believes only its own proxy about where somebody is', async () => {
    let i = 0;
    const from = () =>
      app.inject({ url: '/api/v1/genres', remoteAddress: '203.0.113.50', headers: { 'x-forwarded-for': `10.1.0.${i++ % 250}` } });
    const { n } = await untilRefused(from);
    assert.ok(n >= 600 && n < 620, String(n));
  });

  it('counts an account wherever it is, and not against its neighbours', async () => {
    const [mine, other] = [await as(ids[0]!), await as(ids[1]!)];
    let i = 0;
    const ask = (headers: object) => () =>
      app.inject({ url: '/api/v1/me', headers: { ...headers, 'x-forwarded-for': `10.2.0.${i++ % 250}` } });
    const { n } = await untilRefused(ask(mine));
    assert.ok(n >= 300 && n < 310, String(n));
    assert.equal((await ask(other)()).statusCode, 200);
    assert.equal((await app.inject('/api/v1/health')).statusCode, 200);
  });

  it('is narrower where it costs more', async () => {
    const headers = await as(ids[0]!);
    const id = ids[1];
    const cases: [number, () => Promise<LightMyRequestResponse>][] = [
      [60, () => app.inject({ url: '/api/v1/search?q=a', headers })],
      [100, () => app.inject({ url: `/api/v1/tracks/${id}/playback`, headers })],
      [20, () => app.inject({ method: 'POST', url: '/api/v1/rooms', headers, payload: { name: 'a' } })],
      [30, () => app.inject({ method: 'POST', url: '/api/v1/uploads', headers, payload: { title: 'a', artist: 'b', size: 1, rights: { licence: 'x' } } })],
    ];
    for (const [most, ask] of cases) {
      const before = asked.length;
      const { n } = await untilRefused(ask);
      assert.ok(n >= most && n <= most + 1, `${n}, and not ${most}`);
      await sleep(5);
      assert.ok(asked.length - before <= n * 2, 'and what is refused goes no further');
    }
    assert.equal(
      (await untilRefused(() => app.inject({ method: 'POST', url: '/api/v1/auth/register', headers: { 'x-forwarded-for': '203.0.113.9' }, payload: { email: 'a@example.com', password: 'correct horse battery' } }))).n,
      30
    );
  });

  it('says that what it cannot read is the sender’s doing', async () => {
    const send = (payload: string, type = 'application/json') =>
      app.inject({ method: 'POST', url: '/api/v1/auth/login', headers: { ...json, 'content-type': type }, payload });
    assert.equal((await send('{not json')).statusCode, 400);
    assert.equal((await send('x'.repeat(2 << 20))).statusCode, 413);
    assert.equal((await send('<a/>', 'text/xml')).statusCode, 415);
  });

  it('keeps somebody signed in when identity has a bad moment', async () => {
    for (const [status, cleared] of [[503, false], [401, true]] as const) {
      const broken = makeApp({
        identity: { refresh: async () => ({ ok: false, status, problem: null }) },
        limiter: localLimiter(),
        secureCookies: true,
      } as unknown as BffDeps);
      const res = await broken.inject({ method: 'POST', url: '/api/v1/auth/refresh', cookies: { earshot_refresh: 'x' } });
      assert.equal(res.statusCode, status);
      assert.equal(res.headers['set-cookie'] !== undefined, cleared, String(status));
    }
  });
});
