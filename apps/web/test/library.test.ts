import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { moved, neighbours, nextPlayable, queueFrom, type Track } from '../app/lib/library.ts';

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
  it('is the first one again when it goes round', () => {
    const round = (id: string, list = items) => nextPlayable(list, (i) => i.id === id, true)?.id;
    assert.deepEqual([round('1'), round('3'), round('gone')], ['3', '1', undefined]);
    assert.equal(round('3', items.slice(1)), '3');
  });
});

describe('a long list made into a queue', () => {
  const list = Array.from({ length: 12 }, (_, i) => i);
  const from = (at: number) => {
    const { tracks, at: now } = queueFrom(list, at, 5);
    return [tracks[0], tracks.length, tracks[now]];
  };
  it('starts with the one that was pressed', () => assert.deepEqual(from(3), [3, 5, 3]));
  it('goes back rather than be shorter than it could be', () =>
    assert.deepEqual(from(11), [7, 5, 11]));
  it('is all of a list that fits', () =>
    assert.deepEqual(queueFrom([1, 2, 3], 2, 5), { tracks: [1, 2, 3], at: 2 }));
});
