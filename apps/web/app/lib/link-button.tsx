import Link from 'next/link';
import type { ReactNode } from 'react';

import { buttonClass, type ButtonLook } from '@earshot/ui';

/** Leads somewhere, and looks like what it is next to. */
export function LinkButton({ href, children, ...look }: ButtonLook & { href: string; children: ReactNode }) {
  return (
    <Link href={href} className={buttonClass(look)}>
      {children}
    </Link>
  );
}
