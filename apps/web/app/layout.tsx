import type { Metadata } from 'next';
import { connection } from 'next/server';

import { PlayerProvider } from './lib/player';
import { SenderProvider } from './lib/sender';
import { SessionProvider } from './lib/session';
import './globals.css';

export const metadata: Metadata = {
  // Without a title: every page says its own (PageFrame).
  description: 'A music streaming service built around synchronized social listening.',
};

export default async function RootLayout({ children }: { children: React.ReactNode }) {
  // Written for whoever asks and not once for all, because the number on its
  // scripts is good for one page (middleware.ts).
  await connection();
  // Night is the default theme (ADR-0012), so no data-theme attribute is set
  // here. The light theme applies under [data-theme="light"] or when the OS
  // asks for light and no explicit choice has been made.
  return (
    <html lang="en">
      <body>
        {/* The player comes before every page and has a dozen stops. */}
        <a
          href="#main"
          className="sr-only z-20 items-center bg-raised px-4 text-[12.5px] underline focus:not-sr-only focus:fixed focus:top-1 focus:left-1 focus:inline-flex"
        >
          Skip to the page
        </a>
        {/* Above the router on purpose. A provider mounted inside a page
            unmounts on navigation, which would drop the access token, stop the
            audio and break off an upload. */}
        <SessionProvider>
          <SenderProvider>
            <PlayerProvider>{children}</PlayerProvider>
          </SenderProvider>
        </SessionProvider>
      </body>
    </html>
  );
}
