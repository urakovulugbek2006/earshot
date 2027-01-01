'use client';

import Link from 'next/link';
import { Fragment, type ReactNode } from 'react';

import type { Artist } from './library';

/** A link among the small print of a row. */
export function QuietLink({ href, children }: { href: string; children: ReactNode }) {
  return (
    <Link
      href={href}
      // A link can be dragged by itself, and would be instead of the row it
      // is in.
      draggable={false}
      className="underline decoration-hair underline-offset-2 hover:decoration-current"
    >
      {children}
    </Link>
  );
}

/** Who made it, each leading to their page. Not for a room: that would be a way out of it. */
export function ArtistLinks({ of: { artists } }: { of: { artists: Artist[] } }) {
  return artists.map((a, i) => (
    <Fragment key={a.id}>
      {i > 0 && ', '}
      <QuietLink href={`/artists/${a.id}`}>{a.name}</QuietLink>
    </Fragment>
  ));
}
