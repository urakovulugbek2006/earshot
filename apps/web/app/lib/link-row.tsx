'use client';

import Link from 'next/link';
import type { ReactNode } from 'react';

/** A row of a list that leads somewhere. */
export function LinkRow({ href, title, children }: { href: string; title: string; children?: ReactNode }) {
  return (
    <li className="border-t border-hair first:border-t-0">
      <Link
        href={href}
        // Inside, since the panel cuts off whatever is outside it.
        className="flex items-center gap-3 px-4 py-3 focus-visible:outline-offset-[-2px]"
      >
        <span className="min-w-0 flex-1 truncate text-[12.5px]">{title}</span>
        {children}
      </Link>
    </li>
  );
}
