/**
 * Rules a generic OpenAPI linter cannot know about, because they are this
 * project's, not the specification's.
 *
 * Redocly already checks that the description is well formed. These check
 * that it says what we decided it would say.
 */
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { describe, it } from 'node:test';
import { parse } from 'yaml';

const spec = parse(readFileSync(new URL('../openapi/bff.yaml', import.meta.url), 'utf8'));

const METHODS = ['get', 'post', 'put', 'patch', 'delete'];
const operations = Object.entries(spec.paths).flatMap(([path, item]) =>
  METHODS.filter((m) => item[m]).map((method) => ({ path, method, op: item[method] }))
);

/** The handful of operations a signed-out browser is allowed to reach. */
const PUBLIC = new Set([
  'get /genres',
  'post /auth/register',
  'post /auth/login',
  'post /auth/refresh',
]);

describe('the public API description', () => {
  it('describes a useful number of operations', () => {
    assert.ok(operations.length >= 25, `only ${operations.length} operations`);
  });

  it('gives every operation a unique operationId', () => {
    const ids = operations.map(({ op }) => op.operationId);
    assert.ok(ids.every(Boolean), 'an operation has no operationId');
    assert.equal(new Set(ids).size, ids.length, 'two operations share an operationId');
  });

  it('tags every operation, so the generated client is not one flat namespace', () => {
    for (const { path, method, op } of operations) {
      assert.ok(op.tags?.length, `${method} ${path} has no tag`);
    }
  });

  it('returns problem+json for every failure, never plain json', () => {
    for (const { path, method, op } of operations) {
      for (const [status, res] of Object.entries(op.responses)) {
        if (!/^[45]/.test(status)) continue;
        const inline = res.content ? Object.keys(res.content) : null;
        // A $ref to the shared Problem response is the normal case; an inline
        // body has to declare the media type itself.
        if (inline === null) {
          assert.ok(res.$ref?.endsWith('/Problem'), `${method} ${path} ${status}: odd error response`);
          continue;
        }
        assert.deepEqual(
          inline,
          ['application/problem+json'],
          `${method} ${path} ${status} answers with ${inline.join(', ')}`
        );
      }
    }
  });

  it('leaves exactly the intended operations open to a signed-out browser', () => {
    // Drift here is a security change, not a documentation change: whatever
    // is listed with `security: []` is reachable without a token.
    const open = operations
      .filter(({ op }) => Array.isArray(op.security) && op.security.length === 0)
      .map(({ method, path }) => `${method} ${path}`)
      .sort();
    assert.deepEqual(open, [...PUBLIC].sort());
  });

  it('says which operations a token changes the answer of without being needed', () => {
    const optional = operations
      .filter(({ op }) => op.security?.some((s) => Object.keys(s).length === 0))
      .map(({ method, path }) => `${method} ${path}`);
    assert.deepEqual(optional.sort(), [
      'get /albums/{albumId}',
      'get /artists/{artistId}',
      'get /artists/{artistId}/albums',
      'get /artists/{artistId}/tracks',
      'get /search',
      'get /tracks',
      'get /tracks/{trackId}',
    ]);
  });

  it('never puts a refresh token in a response body', () => {
    // It lives in an httpOnly cookie precisely so that page JavaScript cannot
    // read it. A field called refreshToken anywhere in here would undo that.
    const text = JSON.stringify(spec.components.schemas);
    assert.doesNotMatch(text, /"refreshToken"/i);
  });

  it('keeps every problem code machine-stable and lowercase', () => {
    for (const code of spec.components.schemas.Problem.properties.code.enum) {
      assert.match(code, /^[a-z][a-z0-9_]*$/, `${code} is not a stable identifier`);
    }
  });

  it('declares every path parameter it uses in the URL', () => {
    for (const [path, item] of Object.entries(spec.paths)) {
      const inUrl = [...path.matchAll(/\{(\w+)\}/g)].map((m) => m[1]);
      for (const method of METHODS.filter((m) => item[m])) {
        const declared = (item[method].parameters ?? [])
          .map((p) => p.$ref?.split('/').pop() ?? p.name)
          .map((n) => n.charAt(0).toLowerCase() + n.slice(1));
        for (const name of inUrl) {
          assert.ok(
            declared.includes(name),
            `${method} ${path} uses {${name}} but does not declare it`
          );
        }
      }
    }
  });
});
