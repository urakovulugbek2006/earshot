/**
 * What a person is called where other people can see them.
 *
 * Any script, and no uniqueness. What is refused is a name that would lie
 * about the text around it: a line break, a right-to-left override that
 * reorders the rest of the row, or nothing visible at all.
 */
import { InvalidDisplayName } from './errors.ts';

const MAX = 40;

/** Control and format characters, less the two joiners that Persian and
 *  family emoji are spelled with. */
const DISRUPTIVE = /(?![\u200c\u200d])[\p{Cc}\p{Cf}\p{Cs}\u2028\u2029]/u;
/** Invisible although Unicode files some of them under letters. */
const INVISIBLE = /[\p{Default_Ignorable_Code_Point}\u2800]/gu;

export class DisplayName {
  readonly #value: string;

  private constructor(value: string) {
    this.#value = value;
  }

  /** @throws InvalidDisplayName */
  static parse(raw: string): DisplayName {
    // Trimmed first: a newline pasted at the end is an accident, one in the
    // middle is not a name.
    const trimmed = raw.normalize('NFC').trim();
    if (DISRUPTIVE.test(trimmed)) {
      throw new InvalidDisplayName('a name cannot contain control characters');
    }
    const value = trimmed.replace(/\s+/gu, ' ');
    if (!/[\p{L}\p{N}\p{P}\p{S}]/u.test(value.replace(INVISIBLE, ''))) {
      throw new InvalidDisplayName('a name needs something in it that people can see');
    }
    // Code points, to agree with the column's char_length.
    if ([...value].length > MAX) {
      throw new InvalidDisplayName(`a name is at most ${MAX} characters`);
    }
    return new DisplayName(value);
  }

  toString(): string {
    return this.#value;
  }
}
