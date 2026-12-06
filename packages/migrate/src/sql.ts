/**
 * The slice of a database client that both `pg` and PGlite provide.
 *
 * It lives here rather than in a service because it describes a *driver*, not
 * anything about identity or catalog. Every service writes its repositories
 * against this interface, so the same code runs against real Postgres in
 * production and against PGlite in tests — real SQL, real constraints, real
 * error codes, no server and no mocks.
 */
export interface Sql {
  query<R = Record<string, unknown>>(
    text: string,
    params?: unknown[]
  ): Promise<{ rows: R[] }>;

  /**
   * Run a script that contains several statements.
   *
   * `query` cannot be relied on for this. PGlite sends it over the extended
   * protocol, which permits exactly one statement and fails with "cannot
   * insert multiple commands into a prepared statement"; `pg` only gets away
   * with it because a parameterless query falls back to the simple protocol,
   * and stops getting away with it the moment a parameter is added.
   *
   * So multi-statement SQL — which in practice means migrations — goes
   * through here. PGlite provides it; for `pg`, `query` is the implementation.
   *
   * This was found by running one suite against both engines. A single-engine
   * suite would have shipped it.
   */
  exec?(text: string): Promise<unknown>;
}
