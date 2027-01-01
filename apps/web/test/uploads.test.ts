import assert from 'node:assert/strict';
import { describe, it } from 'node:test';

import { genresIn, readAgain, type Upload } from '../app/lib/uploads.ts';

describe('genres as they are typed', () => {
  for (const [typed, want] of [
    ['', []],
    [' , ,', []],
    ['Folk', ['Folk']],
    ['folk, Hip  hop ,,FOLK', ['folk', 'Hip hop']],
  ] as const) {
    it(JSON.stringify(typed), () => assert.deepEqual(genresIn(typed), want));
  }
});

describe('the list read again', () => {
  const upload = (id: string, status: Upload['status'] = 'received') => ({ id, status }) as Upload;

  it('has the news, and what was further down', () => {
    const now = readAgain(
      [upload('b'), upload('a'), upload('old', 'published')],
      [upload('c'), upload('b', 'published'), upload('a')]
    );
    assert.deepEqual(
      now.map((u) => `${u.id} ${u.status}`),
      ['c received', 'b published', 'a received', 'old published']
    );
  });
});
