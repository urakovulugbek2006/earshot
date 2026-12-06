#!/usr/bin/env node
/**
 * Apply one service's migrations, or every service's.
 *
 *   pnpm migrate identity
 *   pnpm migrate all
 *
 * Order between services does not matter, and that is not luck: no schema
 * holds a foreign key into another one (ADR-0005), so there is nothing for
 * catalog to wait on. The thirteen columns that cross a boundary are plain
 * uuids the database does not check — see docs/15-logical-model.md Part 3.
 */
import { existsSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { join } from 'node:path';
import pg from 'pg';
import { migrate } from './migrate.ts';
import type { Sql } from './sql.ts';

const ROOT = fileURLToPath(new URL('../../..', import.meta.url));
const SERVICES = join(ROOT, 'services');

const url = process.env['DATABASE_URL'];
if (!url) {
  console.error('DATABASE_URL is not set.\nFor local development: see docs/10-local-setup.md');
  process.exit(1);
}

const all = readdirSync(SERVICES).filter((s) =>
  existsSync(join(SERVICES, s, 'migrations'))
).sort();

const arg = process.argv[2];
if (!arg) {
  console.error(`usage: pnpm migrate <service|all>\nservices with migrations: ${all.join(', ')}`);
  process.exit(1);
}

const targets = arg === 'all' ? all : [arg];
for (const t of targets) {
  if (!all.includes(t)) {
    console.error(`no migrations directory for "${t}".\nknown: ${all.join(', ')}`);
    process.exit(1);
  }
}

const client = new pg.Client({ connectionString: url });
await client.connect();

let failed = false;
try {
  for (const service of targets) {
    const dir = join(SERVICES, service, 'migrations');
    try {
      const { applied, skipped } = await migrate(
        client as unknown as Sql,
        dir,
        (m) => console.log(`  ${m}`),
        service
      );
      console.log(
        applied.length === 0
          ? `${service}: up to date (${skipped.length} already applied)`
          : `${service}: applied ${applied.length}, skipped ${skipped.length}`
      );
    } catch (err) {
      failed = true;
      console.error(`${service}: ${(err as Error).message}`);
      // Keep going: the schemas are independent, so one service's bad
      // migration says nothing about the others, and seeing every failure at
      // once beats discovering them one run at a time.
    }
  }
} finally {
  await client.end();
}
process.exit(failed ? 1 : 0);
