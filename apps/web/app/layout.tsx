import type { Metadata } from 'next';
import { connection } from 'next/server';

import { PlayerProvider } from './lib/player';
import { SenderProvider } from './lib/sender';
import { SessionProvider } from './lib/session';
import './globals.css';

export const metadata: Metadata = {
  title: 'Earshot',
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
