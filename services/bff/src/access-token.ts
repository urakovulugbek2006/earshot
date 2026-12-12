/**
 * Verifying the access token identity-svc minted.
 *
 * This is deliberately a second implementation rather than a shared package,
 * and the reason is worth stating so nobody "fixes" it later:
 *
 *   * The Go services will need a third implementation whatever happens, so a
 *     shared TypeScript module would serve two callers out of five.
 *   * What must not diverge is not the code, it is the *claims*: algorithm,
 *     issuer, audience. Those are three constants.
 *
 * So the guard is a test, not a package. `test/bff.test.ts` mints a token
 * with identity-svc's real minter and verifies it here. If anyone changes
 * either side's issuer or algorithm, that test goes red immediately —
 * which a shared module would also have achieved, at the cost of pretending
 * five services can share one.
 */
import { jwtVerify } from 'jose';

const ALG = 'HS256';
const ISSUER = 'earshot/identity';
const AUDIENCE = 'earshot/api';

export type Verifier = (token: string, now?: Date) => Promise<{ userId: string }>;

export function makeVerifier(secret: string): Verifier {
  const key = new TextEncoder().encode(secret);
  return async (token, now = new Date()) => {
    const { payload } = await jwtVerify(token, key, {
      // Naming the algorithm is the point. Without it a forged header saying
      // `alg: none` is a token anyone can write.
      algorithms: [ALG],
      issuer: ISSUER,
      audience: AUDIENCE,
      currentDate: now,
    });
    if (typeof payload.sub !== 'string' || payload.sub.length === 0) {
      throw new Error('access token has no subject');
    }
    return { userId: payload.sub };
  };
}
