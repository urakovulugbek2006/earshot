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

import { makeVerifier } from '../src/access-token.ts';
import { makeApp, type BffDeps } from '../src/app.ts';
import { httpCatalogClient } from '../src/catalog-client.ts';

const SECRET = 'test-secret-at-least-32-chars-long';
const USER = '11111111-1111-4111-8111-111111111111';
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
      res.writeHead(req.method === 'POST' ? 202 : 200, { 'content-type': 'application/json' });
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

  app = makeApp({
    catalog: httpCatalogClient(address(catalogue), 2000, IDLE),
    verifyAccessToken: makeVerifier(SECRET),
    secureCookies: true,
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

const send = (path: string, body: Buffer | string, headers: Record<string, string> = {}) =>
  fetch(new URL(`/api/v1${path}`, bff), {
    method: 'POST',
    headers: { authorization: `Bearer ${token}`, ...headers },
    body,
  });

describe('a file on its way to the catalogue', () => {
  it('arrives whole, with what was said about it and who sent it', async () => {
    // Past the megabyte Fastify takes of a body it reads itself.
    const file = Buffer.alloc(3 << 20, 7);
    const res = await send('/uploads?title=Q%26A&artist=Nazira&album=Yozgi+tun&position=2&genre=Folk&genre=Pop', file);
    assert.equal(res.status, 202);
    assert.equal(((await res.json()) as { id: string }).id, 'an-upload');
    const [one] = seen;
    assert.deepEqual(
      { bytes: one!.bytes, length: one!.length, user: one!.user },
      { bytes: file.length, length: String(file.length), user: USER }
    );
    assert.equal(one!.url.searchParams.get('title'), 'Q&A');
    assert.equal(one!.url.searchParams.get('position'), '2');
    assert.deepEqual(one!.url.searchParams.getAll('genre'), ['Folk', 'Pop']);
  });

  it('is a file whatever it says it is', async () => {
    for (const type of ['audio/wav', 'application/json', 'text/plain', '']) {
      const res = await send('/uploads?title=Qurultoy&artist=Nazira&genre=Folk', Buffer.from('{not json'), {
        'content-type': type,
      });
      assert.equal(res.status, 202, type);
    }
    assert.ok(seen.every((s) => s.bytes === 9));
    // One of something is not a list of them, and has to become one.
    assert.deepEqual(seen[0]!.url.searchParams.getAll('genre'), ['Folk']);
  });

  it('is not sent to a catalogue that does not want it', async () => {
    refuse = { status: 403, code: 'forbidden' };
    // And its sender hears why, once it has sent everything. The connection is
    // for this alone, as the one from Next's proxy is, and ends with the answer:
    // in the middle of the file the proxy finds it broken, and says 500.
    const answer = await new Promise<string>((done, fail) => {
      const sender = request(new URL('/api/v1/uploads?title=Qurultoy&artist=Nazira', bff), {
        method: 'POST',
        agent: false,
        headers: { authorization: `Bearer ${token}` },
      });
      sender.on('error', fail);
      let all = false;
      sender.on('finish', () => (all = true));
      sender.on('response', () => all || fail(new Error('answered before it had sent everything')));
      sender.on('response', (res) => void res.toArray().then((body) => done(`${res.statusCode} ${Buffer.concat(body)}`)));
      sender.end(Buffer.alloc(32 << 20));
    });
    assert.match(answer, /^403 .*forbidden/);
    assert.equal(seen[0]!.bytes, 0);
  });

  it('is not half a file that looks like a whole one', async () => {
    // Somebody closes the tab in the middle. Were the catalogue told that that
    // was all of it, it would publish as much of the song as there was.
    const told = new Promise<void>((done) => (noticed = done));
    const sender = request(new URL('/api/v1/uploads?title=Qurultoy&artist=Nazira', bff), {
      method: 'POST',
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
    const sender = request(new URL('/api/v1/uploads?title=Qurultoy&artist=Nazira', bff), {
      method: 'POST',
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
    assert.equal(await answered, 202);
    assert.equal(seen[0]!.bytes, 24);
  });

  it('needs somebody to be from, and a name', async () => {
    const stranger = await send('/uploads?title=Qurultoy&artist=Nazira', 'x', { authorization: 'Bearer no' });
    assert.equal(stranger.status, 401);
    for (const query of ['', '?title=Qurultoy', '?title=&artist=Nazira', '?title=a&artist=b&position=first']) {
      assert.equal((await send(`/uploads${query}`, 'x')).status, 422, query);
    }
    assert.equal(seen.length, 0);
  });
});

describe('what somebody uploaded', () => {
  it('is asked for and changed in their name', async () => {
    const headers = { authorization: `Bearer ${token}`, 'content-type': 'application/json' };
    const list = await fetch(new URL('/api/v1/me/uploads?limit=5&cursor=abc', bff), { headers });
    assert.equal(list.status, 200);
    const change = (body: object, as = headers) =>
      fetch(new URL(`/api/v1/uploads/${USER}`, bff), { method: 'PATCH', headers: as, body: JSON.stringify(body) });
    assert.equal((await change({ title: 'Qurultoy', withdrawn: true })).status, 200);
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
