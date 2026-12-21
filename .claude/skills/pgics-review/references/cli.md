# CLI checklist

Most items are bugs this project has already had (see `cli/Changes`).

## A check that passes without checking

The worst bug in this tool is exit code 0 when nothing was verified.

- A filter that matches nothing, a malformed pattern, an unknown config key or
  an empty baseline is an error.
- An object that was in the baseline and is now missing, skipped or without a
  checksum is reported as a difference.
- Every error is returned, also from writing and closing reports.
- Exit codes: 0 clean, 1 differences, 2 operational error, 3 invalid baseline,
  4 refused without `--yes`. The table in `docs/cli.md` still holds.
- An incremental path (`--changed-since`) never reuses a stale checksum:
  statistics are read before the snapshot is taken.

## Baselines

- Existing v1 (fnv32) and v2 (fnv64) files still load. A format change needs
  the schemas in `cli/docs/` and, for `schema_hash`, a new
  `schema_hash_version`.
- `schema_hash` and `baseline_id` are the same after a dump and restore, and
  do not depend on OIDs, `attnum`, `search_path`, `quote_all_identifiers` or
  statistics.
- Objects are identified by kind, schema and name separately, never by a
  joined string: `"a.b"."c"` is not `"a"."b.c"`.
- Files are replaced only once there is complete output, through symbolic
  links, and with their permissions kept. A report never overwrites a
  baseline.

## Database access

- One baseline is computed in one snapshot, read only.
- The extension's schema comes from `pg_extension` and qualifies every call.
  Identifiers are quoted and values are parameters.
- It works with PostgreSQL 12 to 19, on a standby, and without superuser. An
  older extension version gives a clear error.
- Timeouts and cancellation reach the server; rows and connections are closed.

## Output and secrets

- stdout is data only; progress, warnings and errors go to stderr. The `mcp`
  command speaks its protocol on stdout, so a stray print breaks it.
- No password in output, errors, config or reports, in any DSN form (URL,
  key/value, `sslpassword`, one that cannot be parsed).
- JSON and JUnit output stay compatible: fields are added, not renamed.
- A new flag is also in the config file, completion, the help text,
  `docs/cli.md`, and the `mcp` command and `cli/action.yml` where it applies.
- `compare`, `verify` and `mcp` share logic (`internal/compare`,
  `internal/pgdb`, `internal/tablediff`): a fix in one reaches the others.

## Tests

- Code that talks to a server has an integration test (`TestIntegration...`),
  which skips without `PGICS_TEST_DSN`. A skipped test proves nothing.
