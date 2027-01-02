import type { ReactNode } from 'react';

/**
 * What every page has: a name for the browser's tab and for whoever is told
 * where a link has led, a heading, and the ways out of here.
 */
export function PageFrame({
  title,
  heading = title,
  intro,
  beside,
  actions,
  width = 'max-w-2xl',
  children,
}: {
  title: string;
  heading?: string;
  intro?: ReactNode;
  /** In one line with the heading. */
  beside?: ReactNode;
  actions?: ReactNode;
  width?: 'max-w-sm' | 'max-w-xl' | 'max-w-2xl';
  children: ReactNode;
}) {
  return (
    // For the link that passes the player by, which needs somewhere to lead.
    <main id="main" tabIndex={-1} className="min-h-dvh bg-base px-4 py-12 text-primary outline-none">
      <title>{`${title} · Earshot`}</title>
      <div className={`mx-auto w-full ${width}`}>
        <header className="mb-8 flex flex-wrap items-end justify-between gap-4">
          <div className="min-w-0">
            <div className="flex items-center gap-3">
              <h1 className="truncate text-[22px] font-semibold tracking-tight">{heading}</h1>
              {beside}
            </div>
            {intro != null && intro !== false && <p className="mt-1 text-[11.5px] text-muted">{intro}</p>}
          </div>
          {actions != null && <div className="flex flex-wrap gap-2">{actions}</div>}
        </header>
        {children}
      </div>
    </main>
  );
}
