import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';

import { labels, Names, type Person } from '../app/lib/names.ts';

const A = 'aaaaaaaa-0000-4000-8000-000000000000';
const B = 'bbbbbbbb-0000-4000-8000-000000000000';
const YOU = 'cccccccc-0000-4000-8000-000000000000';

/** identity, as a map somebody can edit while the room is open. */
function directory(people: Record<string, string | null>) {
  const asked: string[][] = [];
  const fetch = async (ids: string[]): Promise<Person[]> => {
    asked.push(ids);
    return ids.filter((id) => id in people).map((id) => ({ id, displayName: people[id]! }));
  };
  return { people, asked, fetch };
}

describe('Names', () => {
  it('asks once about somebody who stays, however often the list is repeated', async () => {
    const dir = directory({ [A]: 'Nazira', [B]: null });
    const names = new Names(dir.fetch, () => {});
    names.members([A, B]);
    names.members([A, B]);
    await sleep(1);
    names.mentioned([A, B]);
    names.members([A, B]);
    await sleep(1);
    assert.equal(dir.asked.flat().length, 2);
  });

  it('shows the new name of somebody who left, changed it and came back', async () => {
    const dir = directory({ [A]: 'Nazira' });
    let seen: ReadonlyMap<string, string> = new Map();
    const names = new Names(dir.fetch, (n) => (seen = n));
    names.members([A]);
    await sleep(1);
    names.members([]);
    dir.people[A] = 'DJ Nazira';
    names.members([A]);
    await sleep(1);
    assert.equal(seen.get(A), 'DJ Nazira');
  });

  it('names somebody who wrote and left before this page came', async () => {
    const dir = directory({ [A]: 'Nazira' });
    let seen: ReadonlyMap<string, string> = new Map();
    new Names(dir.fetch, (n) => (seen = n)).mentioned([A]);
    await sleep(1);
    assert.equal(seen.get(A), 'Nazira');
  });

  it('tries again by itself after a failure, in a room where nothing else happens', async () => {
    const dir = directory({ [A]: 'Nazira' });
    let down = true;
    let seen: ReadonlyMap<string, string> = new Map();
    const names = new Names(
      (ids) => (down ? Promise.reject(new Error('down')) : dir.fetch(ids)),
      (n) => (seen = n),
      5
    );
    names.members([A]);
    await sleep(2);
    down = false;
    await sleep(30);
    assert.equal(seen.get(A), 'Nazira');
  });

  it('never asks for more than the API answers at once', async () => {
    const dir = directory({});
    const ids = Array.from({ length: 230 }, (_, i) => `id-${i}`);
    new Names(dir.fetch, () => {}).members(ids);
    await sleep(5);
    assert.ok(dir.asked.every((batch) => batch.length <= 100));
    assert.equal(new Set(dir.asked.flat()).size, 230);
  });
});

describe('labels', () => {
  it('uses the name, and the short id for somebody without one', () => {
    const out = labels([A, B, YOU], new Map([[A, 'Nazira']]), YOU);
    assert.deepEqual([out.get(A), out.get(B), out.get(YOU)], ['Nazira', 'bbbbbbbb', 'you']);
  });

  it('tells two people with one name apart, however they typed it', () => {
    const out = labels([A, B], new Map([[A, 'Nazira'], [B, 'ＮＡＺＩＲＡ']]), YOU);
    assert.equal(out.get(A), 'Nazira · aaaaaaaa');
    assert.equal(out.get(B), 'ＮＡＺＩＲＡ · bbbbbbbb');
  });

  it('lets nobody pass for the reader, or for somebody who has no name', () => {
    const as = (name: string) => labels([A, B], new Map([[A, name], [YOU, 'Sardor']]), YOU).get(A);
    assert.equal(as('You'), 'You · aaaaaaaa');
    assert.equal(as('sardor'), 'sardor · aaaaaaaa');
    assert.equal(as('bbbbbbbb'), 'bbbbbbbb · aaaaaaaa');
  });
});
