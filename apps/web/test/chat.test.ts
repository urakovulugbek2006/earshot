/**
 * The parts of chat that a dropped connection can get wrong: saying something
 * twice, losing it, or putting what was missed in the wrong place.
 */
import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { ChatLog } from '../app/lib/chat.ts';

const from = (author: string, id: string, atMs: number) => ({ id, author, body: `${id}!`, atMs });
const shown = (log: ChatLog) => log.lines.map((l) => `${l.id}:${l.status}`);

describe('chat', () => {
  it('shows a message at once, and once', () => {
    const log = new ChatLog();
    log.add('m1', 'm1!');
    assert.deepEqual(shown(log), ['m1:sending']);
    log.heard([from('me', 'm1', 10)]);
    assert.deepEqual(shown(log), ['m1:sent']);
    assert.deepEqual(log.unconfirmed, []);
  });

  it('sends again only what was never confirmed, in the order it was written', () => {
    const log = new ChatLog();
    for (const id of ['m1', 'm2', 'm3']) log.add(id, id);
    log.heard([from('me', 'm1', 10)]);
    assert.deepEqual(log.unconfirmed.map((m) => m.id), ['m2', 'm3']);
  });

  it('puts what was said while it was away where it was said', () => {
    const log = new ChatLog();
    log.heard([from('a', 'one', 10)]);
    // Live, over the new connection, before the history got here.
    log.heard([from('a', 'four', 40)]);
    log.heard([from('a', 'one', 10), from('b', 'two', 20), from('b', 'three', 30), from('a', 'four', 40)]);
    assert.deepEqual(shown(log), ['one:sent', 'two:sent', 'three:sent', 'four:sent']);
  });

  it('keeps the order it was given when two were said in the same millisecond', () => {
    const log = new ChatLog();
    log.heard([from('a', 'z', 10), from('a', 'b', 10)]);
    assert.deepEqual(shown(log), ['z:sent', 'b:sent']);
  });

  it('drops the words of a removed message, and does not take them back from older news', () => {
    const log = new ChatLog();
    const line = from('a', 'one', 10);
    const gone = { ...line, body: '', removed: true };
    log.heard([line, from('a', 'two', 20)]);
    log.heard([gone]);
    log.heard([line]);
    assert.deepEqual(log.lines[0], { ...gone, status: 'sent' });
    assert.deepEqual(shown(log), ['one:sent', 'two:sent']);
  });

  it('stops sending a message that was removed before its author knew it had arrived', () => {
    const log = new ChatLog();
    log.add('m1', 'hello');
    log.heard([{ id: 'm1', author: 'me', body: '', atMs: 10, removed: true }]);
    assert.deepEqual(log.unconfirmed, []);
    assert.equal(log.lines.length, 1);
  });

  it('keeps a refused message, says why, and does not send it by itself', () => {
    const log = new ChatLog();
    log.add('m1', 'hello');
    assert.equal(log.refused('m1', 'too many'), true);
    assert.deepEqual(log.lines, [{ id: 'm1', body: 'hello', status: 'failed', reason: 'too many' }]);
    assert.deepEqual(log.unconfirmed, []);
    log.add('m1', 'hello'); // try again
    assert.deepEqual(shown(log), ['m1:sending']);
    assert.equal(log.refused('somebody-elses', 'x'), false);
  });
});
