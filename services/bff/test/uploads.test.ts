/**
 * A file on its way through the BFF, over real sockets: what goes wrong with a
 * large body is in how it is sent, and `inject()` does not send anything.
 *
 * The catalogue at the other end is a server of this file's, since what it is
 * asked and when is what is being looked at. The real one answers the browser
 * suite (apps/web/e2e/upload.mjs).
 */
import assert from 'node:assert/strict';
import { createServer, request, type IncomingMessage, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { after, before, beforeEach, describe, it } from 'node:test';
import type { FastifyInstance } from 'fastify';

import { makeAccessTokenMinter } from '@earshot/identity';

import { localLimiter, type Limiter } from '../src/limits.ts';
import { makeVerifier } from '../src/access-token.ts';
import { makeApp, type BffDeps } from '../src/app.ts';
import { httpCatalogClient } from '../src/catalog-client.ts';

const SECRET = 'test-secret-at-least-32-chars-long';
const USER = '11111111-1111-4111-8111-111111111111';
const UPLOAD = '22222222-2222-4222-8222-222222222222';
const IDLE = 300;

/** What the catalogue saw of one request. */
type Seen = { method: string; url: URL; user: unknown; length: unknown; bytes: number; whole: boolean };

let catalogue: Server;
let app: FastifyInstance;
let bff: URL;
let token: string;
let seen: Seen[];
let noticed: () => void;
/** Refuses before the file is asked for. */
let refuse: { status: number; code: string } | null;

const address = (s: Server) => `http://127.0.0.1:${(s.address() as AddressInfo).port}`;

before(async () => {
  const note = (req: IncomingMessage): Seen => {
    const one: Seen = {
      method: req.method!,
      url: new URL(req.url!, 'http://catalogue'),
      user: req.headers['x-earshot-user'],
      length: req.headers['content-length'],
      bytes: 0,
      whole: false,
    };
    seen.push(one);
    return one;
  };
  catalogue = createServer((req, res) => {
    const one = note(req);
    req.on('data', (chunk: Buffer) => (one.bytes += chunk.length));
    req.on('error', () => {});
    req.on('close', () => {
      one.whole = req.complete;
      noticed();
    });
    req.on('end', () => {
      res.writeHead(req.method === 'POST' ? 201 : 200, { 'content-type': 'application/json' });
      res.end(JSON.stringify({ id: 'an-upload', status: 'received' }));
    });
  });
  catalogue.on('checkContinue', (req, res) => {
    if (refuse === null) {
      res.writeContinue();
      catalogue.emit('request', req, res);
      return;
    }
    note(req);
    res.writeHead(refuse.status, { 'content-type': 'application/problem+json' });
    res.end(JSON.stringify({ title: 'No', status: refuse.status, code: refuse.code }));
  });
  await new Promise<void>((up) => catalogue.listen(0, '127.0.0.1', up));

  const limiter: Limiter = localLimiter();
  app = makeApp({
    catalog: httpCatalogClient(address(catalogue), 2000, IDLE),
    verifyAccessToken: makeVerifier(SECRET),
    secureCookies: true,
    limiter,
  } as BffDeps);
  bff = new URL(await app.listen({ port: 0, host: '127.0.0.1' }));
  ({ token } = await makeAccessTokenMinter(SECRET).mint(USER as never, new Date()));
});
beforeEach(() => {
  seen = [];
  refuse = null;
  noticed = () => {};
});
after(async () => {
  // Whatever a failed test left open, which closing politely would wait for.
  app.server.closeAllConnections();
  await app.close();
  catalogue.closeAllConnections();
  catalogue.close();
});

const PART = `/api/v1/uploads/${UPLOAD}/parts/2`;

const send = (body: Buffer | string, headers: Record<string, string> = {}) =>
  fetch(new URL(PART, bff), {
    method: 'PUT',
    headers: { authorization: `Bearer ${token}`, ...headers },
    body,
  });

/** On a connection for this alone, which is how Next's proxy has them. */
const answerTo = (body: Buffer, as = token) =>
  new Promise<string>((done, fail) => {
    const sender = request(new URL(PART, bff), {
      method: 'PUT',
      agent: false,
      headers: { authorization: `Bearer ${as}` },
    });
    sender.on('error', fail);
    let all = false;
    sender.on('finish', () => (all = true));
    sender.on('response', () => all || fail(new Error('answered before it had sent everything')));
    sender.on('response', (res) => void res.toArray().then((said) => done(`${res.statusCode} ${Buffer.concat(said)}`)));
    sender.end(body);
  });

describe('a part of a file on its way to the catalogue', () => {
  it('arrives whole, and says whose it is', async () => {
    // Past the megabyte Fastify takes of a body it reads itself.
    const file = Buffer.alloc(3 << 20, 7);
    const res = await send(file);
    assert.equal(res.status, 200);
    assert.equal(((await res.json()) as { id: string }).id, 'an-upload');
    assert.deepEqual(
      seen.map(({ method, url, bytes, length, user }) => ({ method, path: url.pathname, bytes, length, user })),
      [{ method: 'PUT', path: `/uploads/${UPLOAD}/parts/2`, bytes: file.length, length: String(file.length), user: USER }]
    );
  });

  it('is bytes, whatever it says it is', async () => {
    for (const type of ['audio/wav', 'application/json', 'text/plain', null]) {
      const said = type === null ? {} : { 'content-type': type };
      assert.equal((await send(Buffer.from('{not json'), said)).status, 200, String(type));
    }
    assert.ok(seen.every((s) => s.bytes === 9));
  });

  it('is not sent to a catalogue that does not want it, and its sender hears why', async () => {
    refuse = { status: 409, code: 'already_sent' };
    assert.match(await answerTo(Buffer.alloc(32 << 20)), /^409 .*already_sent/);
    assert.equal(seen[0]!.bytes, 0);
  });

  it('is told that the session is over, and not that the line broke', async () => {
    assert.match(await answerTo(Buffer.alloc(32 << 20), 'expired'), /^401 .*session_expired/);
    assert.equal(seen.length, 0);
  });

  it('is not half a part that looks like a whole one', async () => {
    // Somebody closes the tab in the middle. Were the catalogue told that that
    // was all of it, it would publish as much of the song as there was.
    const told = new Promise<void>((done) => (noticed = done));
    const sender = request(new URL(PART, bff), {
      method: 'PUT',
      // No length, which is when only the ending says that it ended.
      headers: { authorization: `Bearer ${token}`, 'transfer-encoding': 'chunked' },
    });
    sender.on('error', () => {});
    sender.write(Buffer.alloc(200_000));
    const giveUp = Date.now() + 5000;
    while ((seen[0]?.bytes ?? 0) < 200_000) {
      assert.ok(Date.now() < giveUp, 'the first half never arrived');
      await new Promise((soon) => setTimeout(soon, 10));
    }
    sender.destroy();
    await told;
    assert.equal(seen[0]!.whole, false);
  });

  it('can take its time, as long as it keeps coming', async () => {
    const sender = request(new URL(PART, bff), {
      method: 'PUT',
      headers: { authorization: `Bearer ${token}` },
    });
    const answered = new Promise<number>((done, fail) => {
      sender.on('response', (res) => done(res.statusCode!));
      sender.on('error', fail);
    });
    for (let i = 0; i < 6; i++) {
      sender.write('some');
      await new Promise((later) => setTimeout(later, IDLE / 2));
    }
    sender.end();
    assert.equal(await answered, 200);
    assert.equal(seen[0]!.bytes, 24);
  });
});

describe('what somebody uploaded', () => {
  it('is begun with a name and a size', async () => {
    const begin = (body: object, as = `Bearer ${token}`) =>
      fetch(new URL('/api/v1/uploads', bff), {
        method: 'POST',
        headers: { authorization: as, 'content-type': 'application/json' },
        body: JSON.stringify(body),
      });
    const rights = { licence: 'CC-BY-4.0', source: 'https://example.org/?a=1&b=2', credit: 'N.' };
    const about = { title: 'Q&A', artist: 'Nazira', size: 7_000_000, rights };
    assert.equal((await begin({ ...about, album: 'Yozgi tun', position: 2, genres: ['Folk', 'Pop'] })).status, 201);
    assert.deepEqual(
      { user: seen[0]!.user, said: [...seen[0]!.url.searchParams] },
      {
        user: USER,
        said: [
          ['title', 'Q&A'],
          ['artist', 'Nazira'],
          ['size', '7000000'],
          ['album', 'Yozgi tun'],
          ['position', '2'],
          ['licence', 'CC-BY-4.0'],
          ['source', 'https://example.org/?a=1&b=2'],
          ['credit', 'N.'],
          ['genre', 'Folk'],
          ['genre', 'Pop'],
        ],
      }
    );
    assert.equal((await begin(about, 'Bearer no')).status, 401);
    for (const wrong of [{ title: '' }, { rights: undefined }, { rights: {} }, { rights: { ...rights, url: 'x' } }, { artist: undefined }, { size: undefined }, { size: 0 }, { position: 'first' }, { id: UPLOAD }]) {
      assert.equal((await begin({ ...about, ...wrong })).status, 422, JSON.stringify(wrong));
    }
    assert.equal(seen.length, 1);
  });

  it('is given up in their name', async () => {
    const giveUp = (as: string) =>
      fetch(new URL(`/api/v1/uploads/${UPLOAD}`, bff), { method: 'DELETE', headers: { authorization: as } });
    assert.equal((await giveUp(`Bearer ${token}`)).status, 200);
    assert.deepEqual([seen[0]!.method, seen[0]!.url.pathname, seen[0]!.user], ['DELETE', `/uploads/${UPLOAD}`, USER]);
    assert.equal((await giveUp('Bearer no')).status, 401);
    assert.equal(seen.length, 1);
  });

  it('is asked for and changed in their name', async () => {
    const headers = { authorization: `Bearer ${token}`, 'content-type': 'application/json' };
    const list = await fetch(new URL('/api/v1/me/uploads?limit=5&cursor=abc', bff), { headers });
    assert.equal(list.status, 200);
    const change = (body: object, as = headers) =>
      fetch(new URL(`/api/v1/uploads/${USER}`, bff), { method: 'PATCH', headers: as, body: JSON.stringify(body) });
    assert.equal((await change({ title: 'Qurultoy', rights: { licence: 'CC0-1.0' }, withdrawn: true })).status, 200);
    assert.deepEqual(
      seen.map((s) => [s.method, s.url.pathname + s.url.search, s.user]),
      [
        ['GET', '/uploads?cursor=abc&limit=5', USER],
        ['PATCH', `/uploads/${USER}`, USER],
      ]
    );
    for (const nonsense of [{}, { uploadedBy: USER }, { withdrawn: 'yes' }, { genres: ['1', '2', '3', '4', '5', '6'] }]) {
      assert.equal((await change(nonsense)).status, 422, JSON.stringify(nonsense));
    }
    assert.equal((await change({ title: 'x' }, { ...headers, authorization: '' })).status, 401);
    assert.equal(seen.length, 2);
  });
});
