# Upgrading

## How to upgrade

An upgrade has two parts: install the new release on the server, then update
the extension in **every database** that has it.  Installing a package or
running `make install` alone changes nothing inside a database.

1. Install the new release the same way as the old one (package, PGXN or
   `make install`; see [Installation](installation.md)).
2. In each database:

    ~~~sql
    ALTER EXTENSION pg_integrity_checksums UPDATE;

    SELECT extversion
    FROM pg_extension
    WHERE extname = 'pg_integrity_checksums';
    ~~~

    `UPDATE` without `TO` goes to the newest installed version, applying the
    upgrade scripts in between.  Upgrades never require dropping the extension.

3. New sessions load the new library.  Reconnect long-lived clients
   (connection poolers, monitoring agents) so they stop using the old one.
4. Read the notes below for every release you skip.  If an upgrade changes the
   checksum values you store, capture new baselines from data you trust.

The CLI is released separately (`cli-v*` tags) and can be upgraded on its own;
see [CLI installation](cli.md#installation).

## Which upgrades change checksum values

A stored checksum or CLI baseline only stays comparable while the values it
contains do not change.  Releases not listed here kept every value.

| Release | Values that change | What to do |
|---|---|---|
| 2.11.0 | Logical checksums of tables with virtual generated columns (PostgreSQL 18+), which were hashed as NULL | Recompute logical checksums of such tables; re-capture their baselines |
| 2.11.0 | `pg_database_physical_checksum` with `include_toast = true` and `include_system = false`: the TOAST relations of system tables are no longer included.  Per-relation checksums do not change | Recompute stored values of such calls |
| 2.11.0 | Logical checksums of rows with a geometric value (`point`, `lseg`, `box`, `line`, `path`, `polygon`, `circle`) that holds `-0`, or a NaN other than the one `'NaN'` gives | Recompute logical checksums of tables with such values |
| 2.11.0 | Logical checksum of a materialized view that is not populated (`WITH NO DATA`), and of its indexes: NULL instead of the checksum of an empty table.  `pg_database_logical_checksum` leaves them out, so its value changes in a database that has one | Recompute stored values of such databases |
| 2.11.0 | Logical checksums of tables with a `regdatabase` column (PostgreSQL 19) | Recompute logical checksums of such tables |
| 2.10.0 | Logical checksums computed with `fnv64` or `xxh3` of anything that contains a NULL (cells, rows, tables, indexes with nullable keys, databases, bucket/row/block checksums), at the top level or inside arrays, composites and ranges; CLI v2 baselines of such tables.  `fnv32` and `crc32c` values and physical checksums do not change | Re-capture v2 baselines and recompute stored 64-bit logical checksums |
| 2.9.2 | Logical checksums of `xml` values in databases whose encoding is neither UTF8 nor SQL_ASCII, when computed by a session whose `client_encoding` equals the server encoding | Recompute logical checksums of `xml` columns in such databases |
| 2.9.2 | Physical checksums of BRIN indexes, of indexes upgraded with `pg_upgrade` from PostgreSQL 10 or older, and the database physical checksums that include them: the BRIN range map and pre-11 metapages are now hashed instead of cleared as unused space | Re-capture physical baselines |
| 2.9 | `pg_database_logical_checksum` and `pg_database_physical_checksum` with `include_system = false` (the default) in every database: `information_schema` tables are no longer included.  Table, index, sequence and per-relation checksums do not change | Recompute stored database checksums; CLI baselines are not affected (the CLI already left `information_schema` out) |
| 2.8 | Logical checksums of tables with `reg*` columns (`regclass`, `regtype`, ..., and arrays of them); of partitioned tables whose partitions declare their columns in another order; of text values hashed with a `client_encoding` other than the server encoding; physical checksums of indexes and TOAST tables whose pages hold stale bytes between `pd_lower` and `pd_upper`.  The new per-relation, bucket, row and block range functions change no values | Recompute the affected values; re-capture affected baselines |
| 2.7 | `pg_database_logical_checksum` (every database: relations are now identified by `schema.relname`); physical checksums of mapped catalogs (`pg_class`, `pg_type`, `pg_proc`, `pg_attribute`, shared catalogs) and of indexes with metapages or non-B-tree page layouts, and the database physical checksums that include them; table and index logical checksums do not change | Recompute stored database logical checksums; re-capture physical baselines |
| 2.6 | Physical checksums of indexes and TOAST relations | Re-capture physical baselines (`capture --kind physical`) |
| 2.4 | Logical checksums of tables with dropped columns or composite types with dropped attributes; user types when the baseline was taken with a non-default `search_path`; physical tuple and table checksums with `include_header = true` | Recompute the affected values and compare; recreate baselines that differ |
| 2.1 | Logical checksums on big-endian systems only (now equal to little-endian) | Recreate logical baselines taken on big-endian servers |
| 2.0.1 | Logical checksums involving Hash indexes; database logical checksums with `include_system = true` | Recreate the affected index and database baselines |

## Release notes

The complete history is in
[Changes](https://github.com/VictorNagibator/pg_integrity_checksums/blob/main/Changes).
These notes cover what to check when upgrading.

### 2.11.0

- **Checksums of chosen columns.**  `pg_table_columns_checksum` is new, and
  `pg_table_bucket_checksums` and `pg_table_row_checksums` take an optional
  `columns` argument.  Values do not change unless you pass it.
- **The update re-creates these two functions.**  A view or function that
  depends on them makes the update fail; drop it first and re-create it
  afterwards.  Privileges changed on them are lost: `PUBLIC` can execute them
  again, as by default.
- **Some checksum values change.**  Logical checksums of tables with virtual
  generated columns (PostgreSQL 18+), `regdatabase` columns (PostgreSQL 19),
  or geometric values that hold `-0` or an unusual NaN; of materialized views
  that are not populated; and physical database checksums with
  `include_toast = true` and `include_system = false`.  All other values stay
  the same (see
  [Which upgrades change checksum values](#which-upgrades-change-checksum-values)).
- **Limiting the read rate.**  `pg_integrity_checksums.max_read_rate` limits
  how fast scans read from storage.  The default is no limit, as before.
- **Damaged tuples are an error.**  A logical checksum of a tuple with a wrong
  value length, column count or flag could crash the server; it now fails and
  names the block and offset.

Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.11.0';
```

### 2.10.0

- **Parallel row and block range checksums.**  With
  `pg_integrity_checksums.workers` above zero, `pg_table_row_checksums`
  returns its rows in no particular order; add `ORDER BY` if you relied on
  the physical order.
- **Progress of long scans.**  `pg_integrity_checksums_progress()` shows the
  relation, blocks and relations of the checksum scans running now (see
  [Progress of Running Scans](functions.md#progress-of-running-scans)).
- **NULL in 64-bit logical checksums.**  With `fnv64` and `xxh3` a NULL was
  hashed as `0x00000000FFFFFFFF`, the 32-bit marker zero-extended, while
  non-NULL values are only kept away from the 64-bit marker
  `0xFFFFFFFFFFFFFFFF`, so a value could hash like a NULL.  A NULL now hashes
  as `0xFFFFFFFFFFFFFFFF`: `pg_cell_checksum(..., 'fnv64')` returns
  `\xffffffffffffffff` for a NULL cell, and 64-bit logical checksums of
  anything that contains a NULL change.  Re-capture CLI v2 baselines.
- **Database functions without superuser.**  `EXECUTE` on the database-level
  functions stays revoked from `PUBLIC`, but a superuser can now grant it: the
  role then needs `SELECT` on every relation the scan reads (see
  [Database Level Functions](functions.md#database-level-functions)).
  Superusers are not affected.
- **Sequences in database checksums, opt-in.**  `pg_database_logical_checksum`
  (both overloads) and `pg_database_logical_checksums` take
  `include_sequences` (default `false`).  Values do not change unless you pass
  it.
- **The update re-creates these functions.**  An argument cannot be added in
  place, so `ALTER EXTENSION pg_integrity_checksums UPDATE` drops and creates
  them again.  `EXECUTE` granted on them is lost: grant it again, now with the
  new signatures (for example
  `pg_database_logical_checksum(boolean, boolean, boolean)`).  A view or
  function that depends on them makes the update fail; drop it first and
  re-create it afterwards.

Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.10.0';
```

### 2.9.2

2.9.2 fixes two checksums that missed data, so some stored values change
(see [Which upgrades change checksum values](#which-upgrades-change-checksum-values)):

- **xml, logical.**  In a database whose encoding is neither UTF8 nor
  SQL_ASCII, the logical checksum of an `xml` value depended on the session's
  `client_encoding`.  Recompute logical checksums of tables, indexes and
  databases with `xml` columns in such databases.  UTF8 and SQL_ASCII
  databases are not affected.
- **BRIN and old indexes, physical.**  Physical index checksums ignored the
  BRIN range map and, on indexes upgraded with `pg_upgrade` from PostgreSQL
  10 or older, the metapage contents.  Re-capture physical baselines that
  include such indexes.  Logical checksums do not change.

It also fixes an assertion failure in `pg_page_checksum_status()` and
`pg_relation_page_checksum_status()` on corrupt page headers (only on
servers built with `--enable-cassert`), and the project is now distributed
under the PostgreSQL License.  There are no SQL changes.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.9.2';
```

### 2.9.1

2.9.1 makes scans faster on PostgreSQL 17 and later: table, index, bucket
and database checksums read blocks through a read stream, like a sequential
scan, so reads are issued ahead and combined (asynchronous on PostgreSQL 18).
A serial scan of data on disk takes about half as long as in 2.9.0; see
[Benchmarks](benchmarks.md#before-the-read-stream).
There are no SQL changes and no checksum value changes.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.9.1';
```

### 2.9

2.9 adds `pg_relation_page_checksum_status()`, which verifies every page of a
relation (all forks, or one) against its stored `pd_checksum` in one call,
instead of calling `pg_page_checksum_status()` for each block (see
[Page Level Functions](functions.md#page-level-functions-physical-only)), and
two algorithms for the generic (`algorithm`) functions: `crc32c` (4 bytes)
and `xxh3` (8 bytes); see [CRC-32C and XXH3](functions.md#crc-32c-and-xxh3).
Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.9.0';
```

What changes:

- **Database checksums without `include_system` change.**  They used to
  include the tables of `information_schema`, which initdb fills with the
  server version (`sql_implementation_info`) and the features of the release
  (`sql_features`).  The same data therefore had a different database
  checksum on clusters of different PostgreSQL versions, which defeated
  comparing a database before and after a migration.  `information_schema`
  is now a system schema like `pg_catalog`: only `include_system = true`
  includes it.  Recompute stored values of `pg_database_logical_checksum` and
  `pg_database_physical_checksum`.  Table, index and sequence checksums,
  `fnv32`/`fnv64` values and CLI baselines do not change; `crc32c` and
  `xxh3` are new values, not comparable with them.
- `pg_sequence_logical_checksum()` checksums a sequence's definition and
  `last_value`/`is_called` (see
  [Sequence Level Functions](functions.md#sequence-level-functions-logical-only)).
  Database checksums still do not include sequences, so their values do not
  change.  The CLI captures sequences in new logical baselines; baselines
  captured before do not cover them until they are captured again.
- The new algorithms need the 2.9 library; with an older one the generic
  functions reject them as unknown.  CLI 0.7.0 captures `crc32c` and `xxh3`
  baselines (`capture --hash xxh3`) and refuses to on an older extension.
- An unknown algorithm name now also gets a hint listing the supported ones.
- `pg_page_checksum_status()` on a temporary table reads the page from the
  table's file, like for other relations.  It used to compare the local buffer,
  whose `pd_checksum` is only set when the page is written out, so a modified
  page of a temporary table was reported as `mismatch`; such a page is now
  `new` (not written yet) or `ok`.  Temporary tables of other sessions are
  rejected.

### 2.8

2.8 adds functions that show *where* two databases or two copies of a
table differ: `pg_database_logical_checksums()` and
`pg_database_physical_checksums()` return the checksum of every relation of a
database scan (see
[Database Level Functions](functions.md#database-level-functions)),
and `pg_table_bucket_checksums()`, `pg_table_row_checksums()` and
`pg_table_block_checksums()` split a logical table checksum by key bucket or
block range down to single rows (see
[Finding differing rows](functions.md#finding-differing-rows) and
[Locating differing rows between two servers](operations.md#7-locating-differing-rows-between-two-servers)).
Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.8.0';
```

What changes:

- **Logical checksums of tables with `reg*` columns change.**  `regclass`,
  `regtype`, `regproc`, `regprocedure`, `regoper`, `regoperator`,
  `regconfig`, `regdictionary`, `regnamespace`, `regrole` and `regcollation`
  values were hashed as OIDs and did not survive a dump and restore; they are
  hashed by the qualified object name now.
- **Logical checksums of some partitioned tables change**: those with a
  partition that declares its columns in another order than the parent.  Leaf
  rows are hashed in the parent's column order, matched by name.
- **Logical checksums no longer depend on `client_encoding`.**  Values
  computed with the default (equal to the server encoding) or `SQL_ASCII` do
  not change; values computed with another client encoding now match them.
- **Physical checksums of indexes and TOAST tables can change once**: the
  free space between `pd_lower` and `pd_upper` is masked, so they no longer
  change after crash recovery.  Re-capture physical baselines.
- Tables that use a table access method other than heap are rejected with an
  error instead of being misread.
- Table and index checksums work on temporary tables with
  `pg_integrity_checksums.workers > 0`, and database checksums release each
  relation's lock when done, so large databases no longer run out of lock
  table space.

The CLI 0.6 that ships alongside records `schema_hash_version 3` in new
baselines (columns are numbered among live columns, so a dropped column no
longer makes `schema_changed` appear after a dump and restore): re-capture
baselines (`update --yes`) to compare the schema again; until then `verify`
compares data only and warns.

### 2.7

2.7 is a fix and security release; it also makes logical checksums 2-5x
faster without changing their values.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.7.0';
```

The upgrade script changes no SQL objects; everything is in the C library, so
reconnect clients after installing the package.

What changes:

- **`pg_database_logical_checksum` values change for every database.**  The
  per-relation checksums are now combined with each relation's qualified name,
  so moving rows between two tables of the same structure changes the result.
  Renaming a relation or moving it to another schema now changes it as well.
  Table and index logical checksums, and therefore logical CLI baselines, do
  not change.
- **Some physical checksums change.**  Mapped catalogs are read through their
  actual file number, and the LP_DEAD masking of index pages is limited to
  pages that hold index tuples.  Re-capture physical baselines
  (`pg_integrity_checksums capture --kind physical`) after the upgrade.
- **Security.**  Tuple and cell checksums return `NULL` for a tuple the query
  cannot see (deleted, old or uncommitted versions) instead of a checksum of
  its data, and `pg_tuple_physical_checksum` returns `NULL` instead of `0` for
  a TID without a tuple.  Index expressions and partial-index predicates are
  evaluated as the table owner in a security-restricted operation, as
  `REINDEX` does, so a user who can create an index can no longer run SQL as
  the role computing a checksum.
- In `SERIALIZABLE` transactions the checksum functions now take predicate
  locks like a sequential scan, so write skew through a checksum is detected.
- A relation dropped while a database checksum runs is left out with a
  `NOTICE` instead of failing the whole check, in strict mode too.

### 2.6

2.6 fixes physical index and TOAST checksums that changed without any change
to the data (after a plain `SELECT` through an index, or after a server
restart with data checksums enabled).  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.6.0';
```

What changes:

- **Physical index and TOAST checksum values differ from 2.5.**  Re-capture
  physical baselines (`pg_integrity_checksums capture --kind physical`) after
  the upgrade; a verify against an older physical baseline reports every
  index as changed.  Logical checksums and physical heap (table) checksums do
  not change, so logical baselines stay valid.
- Logical checksums no longer run type I/O functions and index expressions
  under a buffer content lock, so long calls can be cancelled with
  `statement_timeout` or `pg_cancel_backend()`.
- The pure utility functions (`pg_data_checksum`, `pg_text_checksum` and
  their algorithm overloads, `pg_checksum_bigint`) are `IMMUTABLE` and
  `PARALLEL SAFE`, so they can be used in index expressions, generated
  columns and parallel queries.  The `ALTER EXTENSION` step applies this.

### 2.5

2.5 changes one default: `pg_integrity_checksums.strict` is now `on`.  A
database checksum (`pg_database_physical_checksum`,
`pg_database_logical_checksum`) fails when a relation cannot be checksummed,
instead of skipping it with a warning.  Checksum values do not change.
Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.5.0';
```

The new default is picked up when the new library is loaded (new sessions
after the package upgrade).  Jobs that relied on the old behavior, for example
a scheduled check that ran with an invalid index left over from a failed
`CREATE INDEX CONCURRENTLY`, with a third-party index access method, or on a
standby that holds unlogged tables, will now fail.  Fix the underlying problem
(`DROP` or `REINDEX` the invalid index), or keep skipping explicitly:

```sql
ALTER ROLE monitor SET pg_integrity_checksums.strict = off;
```

See [Strict mode](operations.md#strict-mode).

### 2.4

2.4 fixes three cases where a logical or physical checksum depended on
something other than the stored data.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.4.0';
```

Checksum values change, and old baselines no longer match, only in these
cases:

- **Dropped columns.**  Tables with dropped columns, and composite types with
  dropped attributes, used to hash the physical attribute number.  They now
  hash the position among the live columns, so the checksum equals that of an
  identical table without the dropped columns (for example after a
  dump/restore).  Tables without dropped columns are unchanged.
- **search_path.**  A user-defined type used to be named with its schema when
  the schema was not on the session's `search_path`.  It is now always
  identified by its unqualified name.  Baselines taken from a session with the
  default `search_path` (types in `public`) are unchanged; baselines taken with
  another `search_path` must be recreated.
- **`include_header = true`.**  Physical tuple and table checksums that include
  the tuple header now ignore the xmin/xmax hint bits, which are set lazily
  by whichever session reads a tuple first.  Checksums with
  `include_header = false` (the default) are unchanged.

To check whether an existing baseline is affected, recompute it after the
upgrade and compare.  If it differs, recreate it from the current data; the
earlier value reflected the old, less stable computation.

The 2.4 upgrade also revokes `EXECUTE` from `PUBLIC` on the generic
`pg_database_*_checksum(boolean, boolean, text)` functions.  They already
required a superuser.

### 2.3

2.3 adds `pg_page_checksum_status(regclass, integer)`, which verifies a page
against the checksum stored in its header and reports `data_checksums = off`
as `checksums_disabled`.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.3.0';
```

The 2.3 upgrade also refreshes the `pg_cell_checksum` and `pg_page_checksum`
comments for installations coming from 2.2.0.

### 2.2

2.2 adds generic algorithm overloads for FNV-1a 32-bit and 64-bit digests.
Existing SQL functions and their 32-bit values are unchanged; PostgreSQL page
checksums remain 16-bit.  Upgrade with:

```sql
ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.2.0';
```

Older CLI releases cannot read v2 baselines created with `--hash fnv64`; the
0.4 CLI reads both v1 (fnv32) and v2 (fnv64).


## From pg_checksums 1.x

The extension was renamed in 2.0.0 to avoid confusion with PostgreSQL's core
`pg_checksums` utility.  PostgreSQL has no `ALTER EXTENSION ... RENAME`, so
migrate by dropping the old extension, creating the new one and updating the
GUC prefix.

Before you start:

- Take a backup or make sure the database can be restored.
- Update any scripts that install or configure the extension.
- Update `pg_checksums.workers` and `pg_checksums.strict` settings to
  `pg_integrity_checksums.workers` and `pg_integrity_checksums.strict`.
- Check for objects that depend on the extension functions before dropping it.

Then reinstall:

```sql
DROP EXTENSION pg_checksums;
CREATE EXTENSION pg_integrity_checksums;
```

```sql
-- old settings
SET pg_checksums.workers = 4;
SET pg_checksums.strict = on;

-- new settings
SET pg_integrity_checksums.workers = 4;
SET pg_integrity_checksums.strict = on;
```

SQL function names and checksum values are unchanged, so existing logical and
physical baselines remain valid.  If `DROP EXTENSION` fails because of
dependent objects, remove or recreate those dependencies explicitly rather
than using `CASCADE` without review.

Both extensions define the same SQL function names, so they cannot coexist in
the same database and schema.  After the migration, check the installed
version with:

```sql
SELECT extversion
FROM pg_extension
WHERE extname = 'pg_integrity_checksums';
```

The old `pg_checksums` 1.3.x release remains available from its previous PGXN
release and git tag for users that still need the old extension name.
