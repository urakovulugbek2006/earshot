/**
 * How much one person, and one address, may ask for (ADR-0036).
 *
 * A bucket holds `most` and gets one back every `everyMs`. It is kept as the one
 * moment at which it will be full again, which says the same as a count and the
 * time of it, and disappears by itself when that moment has passed.
 */
import { createHash } from 'node:crypto';

import { createClient, defineScript } from 'redis';

export type Bucket = { key: string; most: number; everyMs: number };

export interface Limiter {
  /** Takes one out of each, or none at all. Says how many ms to wait: 0 is yes. */
  take(buckets: readonly Bucket[]): Promise<number>;
  /** For what turned out not to count. */
  giveBack(buckets: readonly Bucket[]): Promise<void>;
  close(): Promise<void>;
}

const perAddress = (kind: string, most: number, everyMs: number) => (address: string): Bucket => ({
  key: `${kind}:${networkOf(address)}`,
  most,
  everyMs,
});
const SECOND = 1000;
const MINUTE = 60 * SECOND;

/** Everything, for somebody who is signed in and for an address nobody is signed in from. */
export const anything = {
  account: (userId: string): Bucket => ({ key: `all:${userId}`, most: 300, everyMs: SECOND / 5 }),
  // More, since a whole town can be behind one.
  address: perAddress('all', 600, SECOND / 20),
};

/** Wrong passwords. A right one is given back, and so costs nobody behind the address. */
export const guesses = (address: string, email: string): Bucket[] => {
  // As identity reads it, or capital letters would be another bucket. Hashed, so
  // that Redis does not have a list of who signs in here.
  const who = createHash('sha256').update(email.trim().toLowerCase()).digest('base64url');
  return [
    perAddress('guess', 30, 10 * SECOND)(address),
    { key: `guess:${networkOf(address)}:${who}`, most: 10, everyMs: MINUTE },
    // From everywhere together. It gets back more than one address may use up, so
    // that it takes more than one of them to keep somebody else out.
    { key: `guess:${who}`, most: 100, everyMs: 36 * SECOND },
  ];
};

export const newAccounts = perAddress('register', 30, MINUTE);

const perAccount = (kind: string, most: number, everyMs: number) => (who: string): Bucket => ({
  key: `${kind}:${who}`,
  most,
  everyMs,
});
export const searches = perAccount('search', 60, SECOND);
/** As fast as anybody skips, and too slow to copy the catalogue. */
export const tickets = perAccount('play', 100, 6 * SECOND);
export const newUploads = perAccount('upload', 30, 2 * MINUTE);
export const newRooms = perAccount('room', 20, MINUTE);

/** Whoever has one IPv6 address has all of its /64, which is more than there are buckets. */
export function networkOf(address: string): string {
  const v4 = /^(?:::ffff:)?(\d+\.\d+\.\d+\.\d+)$/i.exec(address);
  if (v4) return v4[1]!;
  const [head, tail] = address.toLowerCase().split('::') as [string, string?];
  const groups = head === '' ? [] : head.split(':');
  if (tail !== undefined) {
    const after = tail === '' ? 0 : tail.split(':').length;
    while (groups.length + after < 8) groups.push('0');
    if (tail !== '') groups.push(...tail.split(':'));
  }
  return groups.slice(0, 4).map((g) => g.replace(/^0+(?=.)/, '')).join(':');
}

/** In this process only. What there is without Redis, and while it is away. */
export function localLimiter(now: () => number = Date.now): Limiter & { size(): number } {
  const full = new Map<string, number>();
  let sweepAt = 0;
  return {
    async take(buckets) {
      const t = now();
      if (t >= sweepAt) {
        for (const [key, at] of full) if (at <= t) full.delete(key);
        sweepAt = t + MINUTE;
      }
      const next = buckets.map((b) => Math.max(full.get(b.key) ?? 0, t) + b.everyMs);
      const wait = Math.max(0, ...buckets.map((b, i) => next[i]! - t - b.most * b.everyMs));
      if (wait === 0) buckets.forEach((b, i) => full.set(b.key, next[i]!));
      return wait;
    },
    async giveBack(buckets) {
      for (const b of buckets) {
        const at = full.get(b.key);
        if (at !== undefined) full.set(b.key, at - b.everyMs);
      }
    },
    async close() {},
    size: () => full.size,
  };
}

// By Redis's clock, and not by those of however many of us there are.
const NOW = `local t = redis.call('TIME') local now = t[1] * 1000 + math.floor(t[2] / 1000)`;

const TAKE = `${NOW}
local wait, next = 0, {}
for i, key in ipairs(KEYS) do
  local most, every = tonumber(ARGV[2 * i - 1]), tonumber(ARGV[2 * i])
  next[i] = math.max(tonumber(redis.call('GET', key) or 0), now) + every
  wait = math.max(wait, next[i] - now - most * every)
end
if wait == 0 then
  for i, key in ipairs(KEYS) do
    redis.call('SET', key, string.format('%.0f', next[i]), 'PX', next[i] - now)
  end
end
return wait`;

const GIVE_BACK = `${NOW}
for i, key in ipairs(KEYS) do
  local at = tonumber(redis.call('GET', key) or 0) - tonumber(ARGV[2 * i])
  if at > now then
    redis.call('SET', key, string.format('%.0f', at), 'PX', at - now)
  else
    redis.call('DEL', key)
  end
end
return 0`;

const script = (SCRIPT: string) =>
  defineScript({
    SCRIPT,
    parseCommand(parser, prefix: string, buckets: readonly Bucket[]) {
      parser.push(String(buckets.length));
      for (const b of buckets) parser.pushKey(prefix + b.key);
      for (const b of buckets) parser.push(String(b.most), String(b.everyMs));
    },
    transformReply: (reply: unknown) => Number(reply),
  });

/**
 * In Redis, so that two of us count together. Nobody is turned away because
 * Redis is: meanwhile each counts on its own, which lets through at most as many
 * times more as there are of us.
 */
export function redisLimiter(
  url: string,
  { prefix = 'earshot:limit:', patienceMs = 200, log = (m: string) => console.error(m) } = {}
): Limiter {
  const local = localLimiter();
  const client = createClient({
    url,
    // Or whatever is asked while it is away waits for it to come back.
    disableOfflineQueue: true,
    scripts: { take: script(TAKE), giveBack: script(GIVE_BACK) },
  });
  let away = false;
  // Without a listener an error ends the process. The client dials again by itself.
  client.on('error', (err: Error) => gone(err));
  client.on('ready', back);
  void client.connect().catch(gone);

  function gone(err: unknown) {
    if (!away) log(`bff: Redis does not answer, so each bff counts on its own: ${(err as Error).message}`);
    away = true;
  }
  function back() {
    if (away) log('bff: counting in Redis again');
    away = false;
  }

  // One that is there and says nothing would cost every request all of the
  // patience, so after one of those it is left alone for a moment.
  let askAgainAt = 0;
  const ask = async <T>(question: () => Promise<T>, otherwise: () => Promise<T>): Promise<T> => {
    if (!client.isReady || Date.now() < askAgainAt) return otherwise();
    let timer: ReturnType<typeof setTimeout>;
    const silence = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error('it took too long')), patienceMs);
    });
    try {
      const answer = await Promise.race([question(), silence]);
      back();
      return answer;
    } catch (err) {
      askAgainAt = Date.now() + SECOND;
      gone(err);
      return otherwise();
    } finally {
      clearTimeout(timer!);
    }
  };

  return {
    take: (buckets) => ask(() => client.take(prefix, buckets), () => local.take(buckets)),
    giveBack: (buckets) =>
      ask(
        async () => void (await client.giveBack(prefix, buckets)),
        () => local.giveBack(buckets)
      ),
    async close() {
      client.destroy();
    },
  };
}
