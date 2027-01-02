#!/usr/bin/env node
/**
 * The BFF, listening. The only process in the system with a public port.
 */
import { makeVerifier } from '../access-token.ts';
import { httpAnalyticsClient } from '../analytics-client.ts';
import { httpCatalogClient } from '../catalog-client.ts';
import { httpIdentityClient } from '../identity-client.ts';
import { httpPlaybackClient } from '../playback-client.ts';
import { httpLibraryClient, httpSocialClient } from '../social-client.ts';
import { makeApp } from '../app.ts';
import { localLimiter, redisLimiter } from '../limits.ts';

const need = (name: string): string => {
  const v = process.env[name];
  if (!v) {
    console.error(`${name} is not set. See docs/10-local-setup.md`);
    process.exit(1);
  }
  return v;
};

const redis = process.env['REDIS_URL'];

const app = makeApp({
  identity: httpIdentityClient(need('IDENTITY_URL')),
  catalog: httpCatalogClient(need('CATALOG_URL')),
  social: httpSocialClient(need('SOCIAL_URL')),
  library: httpLibraryClient(need('SOCIAL_URL')),
  playback: httpPlaybackClient(need('PLAYBACK_URL')),
  analytics: httpAnalyticsClient(need('ANALYTICS_URL')),
  verifyAccessToken: makeVerifier(need('ACCESS_TOKEN_SECRET')),
  // Secure cookies need TLS; development runs on plain http and the browser
  // would silently drop them.
  secureCookies: process.env['NODE_ENV'] === 'production',
  // Without it each bff counts on its own, which is right while there is one.
  limiter: redis ? redisLimiter(redis) : localLimiter(),
  trustProxy: process.env['TRUST_PROXY'] || undefined,
});

const port = Number(process.env['PORT'] ?? 4000);
await app.listen({ port, host: '0.0.0.0' });
console.log(`bff listening on :${port}`);
