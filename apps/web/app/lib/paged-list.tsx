'use client';

import type { ReactNode } from 'react';

import { Button } from '@earshot/ui';

/** The states of a list from `usePages`, around its rows. */
export function PagedList({
  of: { items, failed, more },
  empty,
  unreachable = 'Could not reach your library.',
  children,
}: {
  of: { items: unknown[] | null; failed: boolean; more: (() => void) | null };
  empty: string;
  unreachable?: string;
  children: ReactNode;
}) {
  return (
    <>
      {items === null && !failed && <p className="p-4 text-[11.5px] text-muted">Reading…</p>}
      {items?.length === 0 && <p className="p-4 text-[11.5px] text-muted">{empty}</p>}
      <ul>{children}</ul>
      {failed && (
        <p role="alert" className="p-4 text-[11.5px] text-error">
          {unreachable}
        </p>
      )}
      {more !== null && (
        <div className="border-t border-hair p-3">
          <Button variant="quiet" size="sm" onClick={more}>
            Show more
          </Button>
        </div>
      )}
    </>
  );
}
