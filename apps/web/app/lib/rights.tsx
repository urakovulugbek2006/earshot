'use client';

import type { ReactNode } from 'react';

import { Field, Label, Select } from '@earshot/ui';

import { CC0, ccOf, meaningOf, RESERVED, type Rights, type RightsTyped } from './licences';

/** Out of here, and in a tab of its own: whoever follows it is listening to something. */
function Away({ href, label, rel = '', children }: { href: string; label?: string; rel?: string; children: ReactNode }) {
  return (
    <a
      href={href}
      target="_blank"
      // Uploaders write these addresses.
      rel={`noopener noreferrer nofollow ugc ${rel}`}
      aria-label={label}
      draggable={false}
      // As tall as a finger needs, in the smallest print there is.
      className="inline-block min-h-6 leading-6 underline decoration-hair underline-offset-2 hover:decoration-current"
    >
      {children}
    </a>
  );
}

/**
 * All of it, for where a track is being played. Never cut short to fit: who made
 * it and on what terms is what the licence asks to be there.
 */
export function RightsLine({ of }: { of: Rights | undefined }) {
  if (of === undefined) return null;
  return (
    <p className="text-[11px] leading-snug text-muted [overflow-wrap:anywhere]" data-testid="rights">
      {of.credit !== undefined && `${of.credit} · `}
      {of.url === undefined ? of.name : <Away href={of.url} rel="license">{of.name}</Away>}
      {of.source !== undefined && (
        <>
          {' · '}
          <Away href={of.source}>Source</Away>
        </>
      )}
    </p>
  );
}

/** For a list, where there is room for a word. The version is what the link is for. */
export function RightsMark({ of }: { of: Rights | undefined }) {
  if (of === undefined) return null;
  const { name, url } = of;
  return (
    <span className="whitespace-nowrap font-mono text-[10.5px] text-muted">
      {url === undefined ? (
        <span title={name}>
          <span aria-hidden>©</span>
          <span className="sr-only">{name}</span>
        </span>
      ) : (
        <Away href={url} label={name} rel="license">
          {name.replace(/ \d\.\d$/, '')}
        </Away>
      )}
    </span>
  );
}

export function RightsFields({
  id,
  value,
  onChange,
}: {
  id: string;
  value: RightsTyped;
  onChange: (typed: RightsTyped) => void;
}) {
  const { own, licence } = value;
  const whose = (theirs: boolean, words: string) => (
    <label className="flex items-center gap-2 text-[12.5px] leading-snug">
      <input
        type="radio"
        name={`${id}-whose`}
        required
        className="size-4 shrink-0 accent-accent"
        checked={own === !theirs}
        onChange={() =>
          onChange({ ...value, own: !theirs, licence: theirs && licence === RESERVED ? '' : licence })
        }
      />
      {words}
    </label>
  );
  return (
    <>
      <fieldset className="grid">
        <legend>
          <Label>Whose it is</Label>
        </legend>
        {whose(false, 'Mine, and I may publish it')}
        {whose(true, 'Somebody else’s, who lets everybody share it')}
      </fieldset>
      {own !== null && (
        <div>
          <Select
            id={`${id}-licence`}
            label="Licence"
            required
            aria-describedby={`${id}-meaning`}
            value={licence}
            onChange={(e) => onChange({ ...value, licence: e.target.value })}
          >
            <option value="">Choose one</option>
            {own && <option value={RESERVED}>All rights reserved</option>}
            <option value={CC0}>CC0</option>
            {ccOf('4.0').map(({ id, name }) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
            <optgroup label="Older">
              {ccOf('3.0').map(({ id, name }) => (
                <option key={id} value={id}>
                  {name}
                </option>
              ))}
            </optgroup>
          </Select>
          <p id={`${id}-meaning`} className="mt-1.5 text-[11px] leading-snug text-muted">
            {licence === ''
              ? own
                ? 'What others may do with it.'
                : 'The one its maker gave it, and no other.'
              : meaningOf(licence)}
            {own && licence !== '' && licence !== RESERVED && ' Whoever has it by then keeps that, also if you choose another later.'}
          </p>
        </div>
      )}
      {own === false && (
        <>
          <Field
            id={`${id}-source`}
            label="Where it is from"
            type="url"
            required
            maxLength={2000}
            pattern="https?://.+"
            placeholder="https://"
            hint="The page where its maker put it, with its licence."
            value={value.source}
            onChange={(e) => onChange({ ...value, source: e.target.value })}
          />
          <Field
            id={`${id}-credit`}
            label="Credit"
            maxLength={300}
            hint="If its maker asks to be named in some other way than as the artist."
            value={value.credit}
            onChange={(e) => onChange({ ...value, credit: e.target.value })}
          />
        </>
      )}
    </>
  );
}
