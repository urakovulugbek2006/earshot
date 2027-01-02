import type { NextConfig } from 'next';

const config: NextConfig = {
  reactStrictMode: true,
  poweredByHeader: false,
  // @earshot/ui ships TypeScript source rather than a build output. One less
  // build step, and the app's own compiler is the single source of truth for
  // how the components are transpiled.
  transpilePackages: ['@earshot/ui'],

  /**
   * The browser talks to /api/v1 on its own origin, and Next forwards it to
   * the BFF. Two things fall out of that, both of them the point:
   *
   *   * The session cookie is SameSite=Strict, and same-origin requests
   *     carry it without the page asking. Calling the BFF on another origin
   *     would mean CORS, credentials:'include', and a cookie policy loosened
   *     to make it work.
   *   * It matches production, where Caddy serves the app and routes /api to
   *     the BFF behind one hostname. Development is not a different shape.
   */
  async rewrites() {
    const bff = process.env.BFF_URL ?? 'http://127.0.0.1:4000';
    return [{ source: '/api/v1/:path*', destination: `${bff}/api/v1/:path*` }];
  },

  // What does not change from page to page. The rest is in middleware.ts, and
  // the BFF has its own.
  async headers() {
    return [
      {
        source: '/((?!api/).*)',
        headers: [
          { key: 'X-Content-Type-Options', value: 'nosniff' },
          // A room's address is its invitation.
          { key: 'Referrer-Policy', value: 'strict-origin-when-cross-origin' },
          { key: 'Permissions-Policy', value: 'camera=(), microphone=(), geolocation=(), payment=(), usb=()' },
          { key: 'Cross-Origin-Opener-Policy', value: 'same-origin' },
        ],
      },
    ];
  },
};

export default config;
