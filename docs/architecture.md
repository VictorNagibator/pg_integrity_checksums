# Architecture and internals

This page describes how checksums are computed, aggregated and parallelized.
It is intended for contributors and advanced users; start with
[Getting started](getting-started.md) and [Concepts](concepts.md) for usage.

## Scope

The extension exposes six levels of checksums, plus sequences:

| Level | Physical | Logical |
|---|---:|---:|
| Page | yes (PostgreSQL 16-bit page checksum) | — |
| Cell | — | yes |
| Tuple | yes | yes |
| Table | yes | yes |
| Index | yes | yes |
| Sequence | — | yes |
| Database | yes | yes |

Page checksums are PostgreSQL's built-in checksum and do not use the
extension's FNV paths.  The other levels use FNV-1a 32-bit by default and can
select FNV-1a 64-bit, CRC-32C or XXH3 through the generic overloads.  The
algorithm (`ChecksumAlgo`) is only used where bytes are hashed
(`hash_bytes_algo()`, `combine_hash()`); scans and aggregation only look at
its width (`checksum_algo_is32()`), so a new algorithm of an existing width
needs no change outside the hash primitives.

## Execution model

Table, index and database functions follow the same basic pipeline:

1. Open the relation or enumerate relations under `AccessShareLock`.
2. Obtain a snapshot from the active statement or the surrounding
   transaction.
3. Scan heap blocks (or index pages), validate page and tuple structure, and
   skip tuples that are not visible to the snapshot.
4. Canonicalize the selected values for logical checksums.
5. Fold each per-row or per-page value into an order-independent accumulator.
6. Finalize the accumulator and combine relation/storage metadata where the
   selected level requires it.

Table and index scans use the table access method and heap visibility rules.
Index logical checksums evaluate the index definition on visible heap rows
rather than reading index pages; index physical checksums read the index
pages directly.

Blocks are read through a buffer access strategy (`BAS_BULKREAD`), so a scan
does not evict the rest of shared buffers.  On PostgreSQL 17 and later they
come from a read stream, like a sequential scan: reads are issued ahead of
the block being hashed, combined into larger I/Os, and asynchronous on
PostgreSQL 18.  On older versions each block is read when it is needed.

## Canonical logical encoding

The goal is a value that is independent of relation OIDs, heap TIDs, tuple
headers and physical layout.  The `reg*` types are encoded as the
qualified name of the referenced object; only a plain `oid` column is hashed as
its number, since it has no other meaning.  The encoder:

- uses a type tag derived from the type name, not the type OID;
- uses the type's binary send function, or its output function when no send
  function exists;
- recursively encodes arrays, composites, domains, ranges and multiranges;
- hashes enum labels rather than enum OIDs;
- normalizes `numeric` with `numeric_normalize()`, so `1.0` and `1.00` match;
- canonicalizes NaN and negative zero for floating-point values;
- writes fixed-width shape/count integers in little-endian byte order.

These rules are shared by the 32-bit and 64-bit logical paths.  The only
difference is the hash width and finalizer.

### How the encoder stays fast

The logical checksum runs per value, so its overhead matters more than the
hash itself:

- **Type cache.**  Per-type metadata (tag hash, base type, structural kind and
  the `FmgrInfo` of the send or output function) is cached per backend.  An
  invalidation of `pg_type` or `pg_proc` only bumps a generation counter;
  entries are rebuilt in place on their next use and never move, so scans can
  hold pointers to them.
- **Direct encodings.**  For the common built-in types the bytes the send
  function would return are produced directly: network-order integers for
  `int2/int4/int8`, `oid`, `date`, `time`, `timestamp(tz)` and `money`, the
  IEEE bits for `float4/float8`, the fixed layouts of `timetz`, `interval` and
  `uuid`, and the raw bytes of `bytea` and of the text types.  `textsend()`
  converts to the client encoding, so the text types fall back to the real
  send function when that conversion would change the bytes.  The
  `fastpath` regression test compares every direct encoding with the
  real send function.
- **Row hashing.**  A scan deforms each row once, knows the live columns and
  their positions up front, keeps a per-column hint with the cache entry and
  the hashed type tag and position, and resets a per-row memory context.

## Physical encoding

Physical checksums include the information that identifies a particular
storage layout:

- block number and tuple offset;
- relation OID, relfilenode and tablespace;
- tuple bytes and optionally the tuple header;
- MVCC fields stored in the tuple header;
- index page bytes and page layout metadata for index physical checksums.

Physical checksums deliberately omit state that changes without any change
to the stored data:

- tuple hashing leaves out the page LSN, `pd_checksum` and `pd_flags`, and
  masks the tuple's infomask hint bits;
- index pages and raw TOAST pages are hashed from a masked copy: the page LSN,
  `pd_checksum`, `pd_prune_xid` and the `pd_flags` hint bits are cleared, as
  are the hints index scans set under a share lock (`LP_DEAD` line pointers,
  the B-tree `BTP_HAS_GARBAGE`, hash `LH_PAGE_HAS_DEAD_TUPLES` and GiST
  `F_HAS_GARBAGE` flags) and the infomask hint bits of TOAST tuples.  The
  unused space between `pd_lower` and `pd_upper` is cleared too: compaction
  leaves stale bytes there and crash recovery zeroes them.  Pages that keep
  their data in that space are hashed as they are: BRIN range map pages, and
  metapages (and hash bitmap and GIN posting tree pages) written by old
  releases that did not set `pd_lower`.

The in-buffer `pd_checksum` matters even when nothing is modified:
PostgreSQL sets the checksum on the copy of the page it writes out, so the
value in shared buffers is stale until the page is evicted and read back.
Hashing it made physical checksums change across a server restart.

A physical checksum identifies one cluster's storage and is not a
replica-comparison value.

## Aggregation

Physical and index aggregates are order-independent.  Each 32-bit or 64-bit
value is passed through an avalanche mixer and combined with XOR, so the
result does not depend on scan order, worker boundaries or partition order.

Logical table, index and database aggregates use a sum plus count:

~~~text
sum   = sum + hash(value)
count = count + 1
final = mix(sum) XOR mix(count)
~~~

Addition is still commutative, while the count preserves duplicate rows that
a pure XOR would cancel.  The finalizer is `hash_mix32` for the default API
and `hash_mix64` for the 64-bit API.

## Parallel execution

Parallel scans use PostgreSQL's dynamic shared-memory parallel context:

- the leader publishes a `ChecksumParallelState` with the task type,
  relation OID, algorithm and an atomic work counter;
- workers claim block ranges (or relations) atomically; each participant
  reads all the ranges it claims through one read stream, so read-ahead
  continues from one range to the next;
- the snapshot is serialized once and restored by every worker;
- each worker returns a fixed-size partial aggregate and count;
- the leader merges partials with XOR (physical) or sum/count (logical).

The same worker implementation handles 32-bit and 64-bit scans.  Parallelism
is disabled when already inside a worker, because parallel workers cannot
start nested parallel workers.

## Logical database scans

A logical index checksum is computed from the heap, so computing a table and
each of its indexes separately reads the table once per relation.  A serial
`pg_database_logical_checksum` therefore groups every table with its indexes
and reads the heap once: each visible tuple is hashed as a table row and, for
every index, as that index's entry.  Each relation still gets its own
accumulator, so the per-relation results are the same as computing them one
at a time.  A group runs in one internal subtransaction; if anything in it
fails, the subtransaction is rolled back and the relations are computed one
by one, which keeps the warnings, strict-mode errors and skipped count of the
per-relation scan.

A parallel database scan leaves relations that exceed half of an even share
of the work to the leader, which scans them afterwards with workers of their
own (`take_leader_items()`).  Relations are taken from the largest down, and
the share is that of what is left.  The scan hands out the other relations
whole and keeps the per-relation split: grouping would give one worker a table
together with all of its indexes, and the work balances better without it.

## Snapshots, locks and privileges

A single SQL statement uses one snapshot.  Separate calls under `READ
COMMITTED` can see different states; use a `REPEATABLE READ READ ONLY`
transaction when several checksum calls must describe one point in time.
Long repeatable-read transactions hold an `xmin` horizon and can delay
`VACUUM`.

Scans take `AccessShareLock` on relations.  Table, page, cell, tuple and index
functions require `SELECT` and reject row-level-security relations because a
direct heap scan cannot apply RLS policies.  Database-level functions are not
executable by `PUBLIC`; a role granted `EXECUTE` is checked for `SELECT` (and
RLS) on each relation as the scan reaches it, after locking it.  Superusers
skip the check.

Pages are validated and tuple visibility is checked under a buffer share
lock.  Logical checksums then hash the visible tuples with the buffer only
pinned, like a page-at-a-time sequential scan: canonicalization detoasts
values, calls type send functions and evaluates index expressions, and none
of that may run under a buffer content lock (interrupts are held off, so the
call could not be cancelled, and reading other buffers or the catalogs under
the lock risks an undetectable lock-ordering deadlock).  Physical tuple
hashing only reads the page and stays under the share lock, because it
includes header fields such as `xmax` that concurrent backends change.

## Error handling

Corrupt page headers and line pointers are validated before dereference and
raise `DATA_CORRUPTED`.  Database scans run each relation in an internal
subtransaction where PostgreSQL permits it, so one unsupported or
concurrently dropped relation does not abort the whole scan.  Cancellation
and statement timeout are propagated instead of returning a partial result.

## Page checksums

`pg_page_checksum` calculates PostgreSQL's built-in **16-bit** page checksum.
It does not compare the result with the stored `pd_checksum` and returns `0`
for a new page.  `pg_page_checksum_status` performs the comparison and reports
`ok`, `mismatch`, `new` or `checksums_disabled`; it is the verification API.
`pg_relation_page_checksum_status` runs the same check for every block of
every fork of a relation.

## Source layout

The implementation is split into a small set of translation units in `src/`; install and upgrade scripts are in `sql/`, tests in `test/` (`test/sql` + `test/expected` for regression, `test/t` for TAP).

| File | Responsibility |
|---|---|
| `pg_integrity_checksums.c` | module entry point, GUCs and shared worker/snapshot helpers |
| `checksum_hash.c` | SQL hash entry points and accumulator finalizers; the FNV-1a, CRC-32C and combination primitives are inline functions in `checksum_hash.h`; XXH3 is compiled here from the vendored `third_party/xxhash/xxhash.h` |
| `checksum_types.c` | canonical encoding for scalar, array, composite, range and multirange values |
| `checksum_validation.c` | relation, page, line-pointer and tuple validation |
| `checksum_page.c` | page checksum verification and canonical cell checksums |
| `checksum_tuple.c` | physical and logical tuple checksums |
| `checksum_scan.c` | block sources and readers (a read stream on PostgreSQL 17+), heap and index block scans |
| `checksum_table.c` | table checksums and partition helpers |
| `checksum_index.c` | physical/logical index checksums and index scans |
| `checksum_parallel.c` | dynamic shared-memory parallel execution |
| `checksum_database.c` | database enumeration, aggregation and database SQL entry points (aggregate and per-relation) |
| `checksum_database_relation.c` | one relation of a database scan: locking, errors and skipped relations; dispatch of a range of relations (also used by parallel workers) |
| `checksum_database_group.c` | grouped logical database scan: a table and its indexes in one heap pass, and the ordering that forms the groups |
| `checksum_utility.c` | generic data/text checksum helpers |
| `checksum_diff.c` | checksums of chosen columns; key bucket, row and block range checksums for locating differing rows |
| `checksum_sequence.c` | logical sequence checksums (definition plus `last_value`/`is_called`) |
| `checksum_progress.c` | progress of running scans in the backend status, and `pg_integrity_checksums_progress()` |
| `checksum_throttle.c` | read rate limit (`pg_integrity_checksums.max_read_rate`) of block readers and page verification |
| `checksum_internal.h` | core definitions every module uses: algorithms, accumulators, database scan items, PostgreSQL 12 compatibility, backend helpers |
| `checksum_hash.h` | inline byte hashing, hash combination and accumulator steps |
| `checksum_types.h` | canonical value encoding and per-column hashing hints |
| `checksum_validation.h` | relation, page and tuple validation; page masking |
| `checksum_tuple.h` | tuple lookup by TID and tuple/row hashing |
| `checksum_parallel.h` | shared-memory state and entry points of parallel scans |
| `checksum_progress.h` | progress reporting of block readers and database scans |
| `checksum_throttle.h` | read rate limit |
| `checksum_scan.h` | block sources and readers, heap and index block scans |
| `checksum_relation.h` | table, index and database checksums shared between modules |
| `checksum_database.h` | interfaces private to the three `checksum_database*.c` files |

The split is a maintainability refactor, not a behavioral change.

## Related documentation

- [Concepts](concepts.md) — logical vs physical and API selection.
- [Function reference](functions.md) — signatures and return types.
- [Operations](operations.md) — limits, snapshots, performance.
