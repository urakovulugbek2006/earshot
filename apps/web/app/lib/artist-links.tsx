'use client';

import Link from 'next/link';
import { Fragment } from 'react';

import type { Track } from './library';

/** Who made it, each leading to their page. Not for a room: that would be a way out of it. */
export function ArtistLinks({ of: { artists } }: { of: Track }) {
  return artists.map((a, i) => (
    <Fragment key={a.id}>
      {i > 0 && ', '}
      <Link
        href={`/artists/${a.id}`}
        // A link can be dragged by itself, and would be instead of the row it
        // is in.
        draggable={false}
        className="underline decoration-hair underline-offset-2 hover:decoration-current"
      >
        {a.name}
      </Link>
    </Fragment>
  ));
}
