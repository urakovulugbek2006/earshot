import assert from 'node:assert/strict';
import { it } from 'node:test';

import { policy } from '../app/lib/policy.ts';

const where = { media: 'https://media.example/files/?a=1', rooms: 'wss://rooms.example:444/x', development: false };
const of = (what: string, csp: string) => csp.split('; ').find((d) => d.startsWith(`${what} `));

it('a page talks to where the music and the rooms are, and to nobody else', () => {
  assert.equal(of('connect-src', policy('n', where)), "connect-src 'self' https://media.example wss://rooms.example:444");
});

it('what makes scripts out of text is for development', () => {
  assert.equal(of('script-src', policy('n', where)), "script-src 'self' 'nonce-n'");
  assert.match(of('script-src', policy('n', { ...where, development: true }))!, /unsafe-eval/);
});
