import { NextResponse, type NextRequest } from 'next/server';

import { policy } from './app/lib/policy';

/**
 * What a page may run and whom it may talk to. Here and not in next.config.ts,
 * since a script that is ours is known by a number that is new for every page.
 */
export function middleware(request: NextRequest) {
  const nonce = btoa(crypto.randomUUID());
  const csp = policy(nonce, {
    media: process.env.MEDIA_URL ?? 'http://127.0.0.1:4002',
    rooms: process.env.SOCIAL_PUBLIC_URL ?? 'ws://127.0.0.1:4004',
    development: process.env.NODE_ENV === 'development',
  });
  // On the request as well, which is where Next looks for the number to put on
  // the scripts it writes into the page.
  const headers = new Headers(request.headers);
  headers.set('content-security-policy', csp);
  const response = NextResponse.next({ request: { headers } });
  response.headers.set('content-security-policy', csp);
  return response;
}

export const config = {
  // Or the two addresses would be those of wherever it was built.
  runtime: 'nodejs',
  matcher: '/((?!api/|_next/static/|_next/image).*)',
};
