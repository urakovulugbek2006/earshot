/** How the BFF reaches analytics-svc: how many times things were played. */
import type { Answer } from './identity-client.ts';
import { caller } from './social-client.ts';

export interface AnalyticsClient {
  /** By track. One that nobody has played is not in it. */
  plays(trackIds: string[]): Promise<Answer<{ plays: Record<string, number> }>>;
}

// Less time than the others get. A page waits for this, and is as good without.
export function httpAnalyticsClient(baseUrl: string, timeoutMs = 500): AnalyticsClient {
  const call = caller(baseUrl, timeoutMs);
  return { plays: (trackIds) => call(`/plays?tracks=${trackIds.join(',')}`) };
}
