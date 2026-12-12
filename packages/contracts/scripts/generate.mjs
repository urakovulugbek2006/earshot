/**
 * openapi/bff.yaml -> dist/bff.d.ts
 *
 * The types are generated, never written by hand and never committed: the
 * description is the source of truth, and a hand-edited copy of it would be a
 * second source of truth that silently disagrees.
 */
import { mkdirSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import openapiTS, { astToString } from 'openapi-typescript';

const here = fileURLToPath(new URL('.', import.meta.url));
const spec = new URL('../openapi/bff.yaml', import.meta.url);

const ast = await openapiTS(spec, { alphabetize: true });
const banner = `/**
 * GENERATED FROM openapi/bff.yaml — DO NOT EDIT.
 *
 * Regenerate with: pnpm --filter @earshot/contracts build
 */
`;

mkdirSync(new URL('../dist/', import.meta.url), { recursive: true });
writeFileSync(new URL('../dist/bff.d.ts', import.meta.url), banner + astToString(ast));
console.log('contracts: dist/bff.d.ts');
