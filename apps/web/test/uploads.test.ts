import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { describe, it } from 'node:test';

import { meaningOf, saidIn, typedOf } from '../app/lib/licences.ts';
import { genresIn, readAgain, Refused, sendParts, shareThere, stateOf, type Sending, type Upload } from '../app/lib/uploads.ts';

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

describe('on what terms it is here', () => {
  const from = { licence: 'CC-BY-4.0', source: 'https://example.org/', credit: 'N.' };

  it('comes back out of the form as it went in', () => {
    for (const rights of [from, { licence: 'all-rights-reserved' }, { licence: 'CC-BY-4.0', source: 'https://example.org/' }]) {
      assert.deepEqual(saidIn(typedOf({ ...rights })), rights);
    }
    assert.equal(typedOf(undefined).own, null);
  });

  it('has nothing of the other maker once it is their own', () => {
    assert.deepEqual(saidIn({ ...typedOf(from), own: true }), { licence: 'CC-BY-4.0' });
  });

  it('is said in words', () => {
    assert.equal(
      meaningOf('CC-BY-NC-SA-4.0'),
      'Anybody may share it and change it, and has to say whose it is; not to make money; what they make of it has to have the same licence.'
    );
    assert.equal(meaningOf('CC-BY-ND-3.0'), 'Anybody may share it as it is, and has to say whose it is.');
  });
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

describe('what the state of one is called', () => {
  // Its uploader had hidden it before somebody took it down, and showing it is not
  // theirs any more.
  it('is not "Hidden" when it is not theirs to show', () => {
    const states = (['published', 'reviewing', 'taken_down'] as const).map((status) =>
      stateOf({ status, withdrawn: true } as Upload)
    );
    assert.deepEqual(states, ['Hidden', 'In review', 'Taken down']);
  });
});

describe('a file sent in parts', () => {
  const text = 'the first the other fifth';
  const file = new Blob([text]);
  const sum = (s: string) => createHash('sha256').update(s).digest('hex');
  const sending = (arrived: [number, string][] = []): Sending => ({
    size: 25,
    partSize: 10,
    arrived: arrived.map(([number, s]) => ({ number, sha256: sum(s) })),
  });

  /** Answers one after the other, and 200 when there are none left. `null` is a line that broke. */
  async function send(of: Sending, answers: (number | null)[] = [], stop = new AbortController(), what = file) {
    const sent: string[] = [];
    const shares: number[] = [];
    const pauses: number[] = [];
    const outcome = await sendParts(what, of, {
      signal: stop.signal,
      put: async (number, part, onSent) => {
        sent.push(`${number} ${await part.text()}`);
        onSent(0.5);
        const answer = answers.length === 0 ? 200 : answers.shift()!;
        if (answer === null) throw new Error('the connection was lost');
        return Response.json({ title: 'No' }, { status: answer });
      },
      onShare: (share) => shares.push(Math.round(share * 100)),
      pause: async (tries) => void (pauses.push(tries) === 20 && stop.abort()),
    }).then(
      () => 'sent',
      (err: unknown) => (err instanceof Refused ? err.message : (err as Error).name)
    );
    return { sent, shares, pauses, outcome };
  }

  it('goes in order, and says how much is there', async () => {
    const { sent, shares, outcome } = await send(sending());
    assert.deepEqual(sent, ['1 the first ', '2 the other ', '3 fifth']);
    assert.deepEqual(shares, [0, 20, 40, 60, 80, 90]);
    assert.equal(outcome, 'sent');
  });

  it('goes on with what is missing', async () => {
    const { sent, shares } = await send(sending([[1, 'the first '], [3, 'fifth']]));
    assert.deepEqual(sent, ['2 the other ']);
    assert.deepEqual(shares, [60, 80]);
  });

  it('replaces what is there of another file', async () => {
    const { sent } = await send(sending([[1, 'the worst '], [2, 'the other ']]));
    assert.deepEqual(sent, ['1 the first ', '3 fifth']);
  });

  it('sends the part again that did not get there, and no other', async () => {
    for (const broken of [null, 500, 502, 408, 429]) {
      const { sent, pauses, outcome } = await send(sending(), [200, broken, broken, 200]);
      assert.deepEqual(sent.map((s) => s[0]), ['1', '2', '2', '2', '3'], String(broken));
      assert.deepEqual(pauses, [0, 1]);
      assert.equal(outcome, 'sent');
    }
  });

  it('is done when the answer to the last part was lost', async () => {
    const { sent, outcome } = await send(sending([[1, 'the first '], [2, 'the other ']]), [null, 409]);
    assert.deepEqual(sent, ['3 fifth', '3 fifth']);
    assert.equal(outcome, 'sent');
  });

  it('stops when it is refused, or told to', async () => {
    assert.deepEqual(await send(sending(), [200, 404]).then((r) => [r.sent.length, r.pauses, r.outcome]), [2, [], 'No']);
    // Without end, if nothing stopped it.
    const never = await send(sending(), Array<null>(30).fill(null));
    assert.deepEqual([never.sent.length, never.outcome], [20, 'AbortError']);
  });

  it('knows how much was there before', () => {
    assert.equal(shareThere(sending([[1, 'x'], [3, 'x']])), 0.6);
  });
});
