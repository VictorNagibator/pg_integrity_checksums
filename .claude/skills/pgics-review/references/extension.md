# Extension checklist

Most items are bugs this project has already had (see `Changes`).
`docs/architecture.md` explains the design behind them.

## Checksum values

- Does any existing value change? If so, it must be intended, marked
  `Fix (changes values)` in `Changes`, listed in the table "Which upgrades
  change checksum values" of `docs/upgrading.md`, and the PR needs the
  `changes-values` label. The entry must name every affected function and
  algorithm.
- A **logical** value must not depend on:
  - session settings: `client_encoding`, `search_path`,
    `quote_all_identifiers`, `DateStyle`, `TimeZone`, `extra_float_digits`;
  - OIDs, attribute numbers, dropped columns, or the column order of a
    partition;
  - storage: TOAST, compression, VACUUM, dump and restore;
  - endianness, or the PostgreSQL version.
- Values that are equal in SQL hash the same: -0 and 0, every NaN, `1.0` and
  `1.00`, also inside arrays, composites, ranges and geometric types.
- Data that differs should hash differently: row moves between relations,
  duplicate rows, NULL against a value, array shape and bounds. NULL has a
  32-bit and a 64-bit marker.
- A **physical** value must not depend on what changes without a data change:
  page LSN, `pd_checksum`, `pd_flags`, `pd_prune_xid`, hint bits, `LP_DEAD`,
  garbage flags, the space between `pd_lower` and `pd_upper`. But metapages,
  BRIN range maps, bitmap and posting pages keep data where other pages have
  line pointers or free space, so masking depends on the page type.
- A new direct encoding equals the send function byte for byte and is in the
  `fastpath` test.
- Every `ChecksumAggregate` is initialized with the right kind. An
  uninitialized one once changed every physical index checksum while all the
  regression tests passed.
- No uninitialized bytes (padding, unused union members) are hashed.

## Buffers, locks and memory

- Under a buffer content lock only the page is read: no detoasting, type
  output or send functions, index expressions, catalog access or
  `CHECK_FOR_INTERRUPTS()`. Logical hashing runs with the buffer only pinned.
- A tuple pointer is not used after its pin is released.
- Page headers, line pointers and tuple lengths are validated before they are
  dereferenced. A corrupt page gives `DATA_CORRUPTED`, not a crash or an
  assertion failure.
- A table is locked before its indexes, as PostgreSQL does. Database scans
  release each lock when the relation is done.
- A concurrent DROP, TRUNCATE or failed lock is handled, both with strict on
  and off.
- Long loops check for interrupts. Per-row memory is in a context that is
  reset. Pointers into the type cache stay valid.
- Variables changed in `PG_TRY` and read in `PG_CATCH` are `volatile`.
  Subtransactions restore the memory context and resource owner; a caught
  error leaves no progress, lock or security context behind. Cancellation is
  never swallowed.

## Parallel scans

- Serial and parallel results are identical, for any number of workers,
  including zero workers launched.
- What workers need that is session state is passed or not needed.
- No parallelism for temporary tables, inside a worker, or for index
  expressions and predicates that are not `PARALLEL SAFE`. It also works when
  called from a statement that writes (`CREATE TABLE AS`).
- Shared memory has no pointers, its size is computed without overflow, and
  counters that several participants change are atomic.

## Visibility and privileges

- Invisible tuples are skipped, also in cell and tuple functions given a TID:
  the checksum of a short value can be guessed back to the value.
- `SELECT` is checked (for TOAST relations and their indexes, on the owning
  table), and relations with row-level security are rejected.
- Index expressions and predicates run as the table owner in a
  security-restricted operation (`pg_integrity_checksums_switch_to_owner`).
- SSI predicate locks are taken for what is read.
- Temporary tables of other sessions, other table access methods, unlogged
  relations on a standby and invalid indexes give a clear error or a skip.
- Strict mode fails and names the relation. Nothing is left out silently.

## PostgreSQL 12 to 19

- An API that changed between versions has a `PG_VERSION_NUM` guard, with the
  right version on both sides. Compiling on 12 and 19 does not cover the
  versions between them: for a guard at 13 to 18, build with `--pg <major>`.
- Expected output is the same on every version, or the test handles the
  difference.
- 32-bit and big-endian builds, macOS, FreeBSD and Windows: no assumption
  about alignment, `long`, or passing `int8` by value; format 64-bit values
  with `INT64_FORMAT` or `UINT64_FORMAT`.

## SQL scripts

- Scripts of a released version (it has a `vX.Y.Z` tag) are never edited. An
  API change goes into a new full install script and an upgrade script.
- Both scripts give the same objects: signatures, defaults, volatility,
  strictness, parallel safety, comments and privileges.
- `CREATE FUNCTION`, not `CREATE OR REPLACE`. A function that is dropped and
  created again loses its grants: `REVOKE ... FROM PUBLIC` is repeated and the
  loss is documented.
- The new library still works with the SQL objects of older versions, because
  it is replaced before `ALTER EXTENSION UPDATE` runs: a C symbol or its
  arguments that an old script uses must not go away.
- The `.control` file, `META.json` and `Changes` agree on the version.

## Performance

For a change on a per-row or per-page path, ask for `bench/run_bench.sh`
before and after. The `result` column must be identical.
