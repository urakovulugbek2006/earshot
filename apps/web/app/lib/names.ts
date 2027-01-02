/**
 * What to call the people in a room.
 *
 * The socket speaks in user ids and stays that way: social-svc does not own
 * names, and a copy of one in its messages would be a copy to keep fresh. The
 * page asks instead, which also names the author of a chat line who left
 * before this page arrived.
 */
export type Person = { id: string; displayName: string | null };

/** What the API answers in one go. */
const BATCH = 100;

export class Names {
  readonly #fetch: (ids: string[]) => Promise<Person[]>;
  readonly #on: (names: ReadonlyMap<string, string>) => void;
  readonly #retryMs: number;
  #names = new Map<string, string>();
  #asked = new Set<string>();
  #due = new Set<string>();
  #here = new Set<string>();
  #busy = false;
  #closed = false;
  #timer: ReturnType<typeof setTimeout> | undefined;

  constructor(
    fetch: (ids: string[]) => Promise<Person[]>,
    on: (names: ReadonlyMap<string, string>) => void,
    retryMs = 5000
  ) {
    this.#fetch = fetch;
    this.#on = on;
    this.#retryMs = retryMs;
  }

  /** Everybody in the room. Somebody who was not here a moment ago is asked
   *  about again: a name is changed outside the room, so walking back in is
   *  when a new one appears. */
  members(ids: string[]) {
    for (const id of ids) if (!this.#here.has(id)) this.#due.add(id);
    this.#here = new Set(ids);
    void this.#flush();
  }

  /** People only heard of, such as whoever wrote an old chat line. */
  mentioned(ids: string[]) {
    for (const id of ids) if (!this.#asked.has(id)) this.#due.add(id);
    void this.#flush();
  }

  close() {
    this.#closed = true;
    clearTimeout(this.#timer);
  }

  async #flush() {
    if (this.#busy || this.#closed || this.#due.size === 0) return;
    this.#busy = true;
    clearTimeout(this.#timer);
    const ids = [...this.#due].slice(0, BATCH);
    for (const id of ids) this.#due.delete(id);
    let failed = false;
    try {
      const people = await this.#fetch(ids);
      const names = new Map(this.#names);
      for (const { id, displayName } of people) {
        if (displayName === null) names.delete(id);
        else names.set(id, displayName);
      }
      for (const id of ids) this.#asked.add(id);
      this.#names = names;
      if (!this.#closed) this.#on(names);
    } catch {
      failed = true;
      for (const id of ids) this.#due.add(id);
    }
    this.#busy = false;
    if (this.#closed) return;
    // A room is often quiet, so nothing else may come along to try again.
    if (failed) this.#timer = setTimeout(() => void this.#flush(), this.#retryMs);
    else void this.#flush();
  }
}

const short = (id: string) => id.slice(0, 8);

/** Names that look alike count as alike: this is about what a reader can tell
 *  apart, not about what the strings contain. */
const fold = (name: string) => name.normalize('NFKC').toLowerCase();

/**
 * A label for each id, no two the same.
 *
 * Names are not unique, and one of them can be "you" or somebody else's id.
 * Whoever shares a label gets their id beside it, so nobody can speak as
 * another person in the room.
 */
export function labels(
  ids: string[],
  names: ReadonlyMap<string, string>,
  you: string
): Map<string, string> {
  const everybody = [...new Set(ids)].filter((id) => id !== you);
  const used = new Map([['you', 1]]);
  const own = names.get(you);
  if (own !== undefined) used.set(fold(own), 1);
  for (const id of everybody) {
    const name = fold(names.get(id) ?? short(id));
    used.set(name, (used.get(name) ?? 0) + 1);
  }
  const out = new Map([[you, 'you']]);
  for (const id of everybody) {
    const name = names.get(id);
    if (name === undefined) out.set(id, short(id));
    else out.set(id, used.get(fold(name)) === 1 ? name : `${name} · ${short(id)}`);
  }
  return out;
}
