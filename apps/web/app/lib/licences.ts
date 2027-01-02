/** On what terms a track is here: what there is to choose, and what it means. */
export type RightsSaid = {
  licence: string;
  /** The page it was taken from. Without one it is the uploader's own. */
  source?: string;
  credit?: string;
};
export type Rights = RightsSaid & { name: string; url?: string };

export const RESERVED = 'all-rights-reserved';
export const CC0 = 'CC0-1.0';
const KINDS = ['BY', 'BY-SA', 'BY-ND', 'BY-NC', 'BY-NC-SA', 'BY-NC-ND'];
/** catalog-svc's list. It refuses anything else. */
export const ccOf = (version: '4.0' | '3.0') =>
  KINDS.map((kind) => ({ id: `CC-${kind}-${version}`, name: `CC ${kind} ${version}` }));

/** What others may do with it. Whoever chooses one should not have to know it by its letters. */
export function meaningOf(licence: string): string {
  if (licence === RESERVED) return 'People can listen to it here, and that is all.';
  if (licence === CC0) return 'Anybody may do anything with it, and need not say whose it is.';
  const parts = licence.split('-');
  return [
    `Anybody may share it${parts.includes('ND') ? ' as it is' : ' and change it'}, and has to say whose it is`,
    parts.includes('NC') && 'not to make money',
    parts.includes('SA') && 'what they make of it has to have the same licence',
  ]
    .filter(Boolean)
    .join('; ')
    .concat('.');
}

/** The form, which is not filled in yet. Whose it is has no default: it is a statement. */
export type RightsTyped = { own: boolean | null; licence: string; source: string; credit: string };

export const typedOf = (rights: RightsSaid | undefined): RightsTyped => ({
  own: rights === undefined ? null : rights.source === undefined,
  licence: rights?.licence ?? '',
  source: rights?.source ?? '',
  credit: rights?.credit ?? '',
});

export function saidIn({ own, licence, source, credit }: RightsTyped): RightsSaid {
  if (own) return { licence };
  return { licence, source: source.trim(), ...(credit.trim() === '' ? {} : { credit: credit.trim() }) };
}
