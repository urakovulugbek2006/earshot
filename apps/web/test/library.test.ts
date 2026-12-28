import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { moved, neighbours, nextPlayable, type Track } from '../app/lib/library.ts';

const list = ['a', 'b', 'c', 'd'].map((id) => ({ id }));
const after = (from: number, to: number) => {
  const next = moved(list, from, to);
  return [next.map((i) => i.id).join(''), neighbours(next, list[from]!.id)];
};

describe('moving something in a list', () => {
  it('puts it at the place asked for, whichever way it went', () => {
    assert.deepEqual(after(0, 2), ['bcad', { after: 'c', before: 'd' }]);
    assert.deepEqual(after(3, 1), ['adbc', { after: 'a', before: 'b' }]);
  });
  it('has nobody on one side at either end', () => {
    assert.deepEqual(after(2, 0), ['cabd', { after: null, before: 'a' }]);
    assert.deepEqual(after(0, 3), ['bcda', { after: 'd', before: null }]);
  });
  it('leaves the list it was given alone', () => {
    moved(list, 0, 3);
    assert.equal(list[0]!.id, 'a');
  });
});

describe('what plays next', () => {
  const track = {} as Track;
  const items = [
    { id: '1', track },
    { id: '2', track: null },
    { id: '3', track },
  ];
  const next = (id: string) => nextPlayable(items, (i) => i.id === id)?.id;
  it('passes over a track that was withdrawn', () => assert.equal(next('1'), '3'));
  it('is nothing after the last one', () => assert.equal(next('3'), undefined));
  it('is nothing when what was playing has been taken off the list', () =>
    assert.equal(next('gone'), undefined));
});
