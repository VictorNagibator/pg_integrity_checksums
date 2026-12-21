# Verifying a major upgrade or a migration

This recipe proves that a database holds the same data after `pg_upgrade`, after
`pg_dump` and `pg_restore`, or on another operating system or CPU.  It captures
a [logical](concepts.md) baseline before the move and verifies it afterwards.
Logical checksums do not depend on the PostgreSQL version, OIDs or row
positions.  Physical ones do, and a physical baseline is refused on another
cluster.

The output is from an upgrade of PostgreSQL 12 to 19 with extension 2.10.0.  To
move with logical replication, follow [Verifying a logical
replica](logical-replica.md) instead.

## 1. Prepare both servers

- Install the **same version** of the extension on the old and the new server.
  `pg_upgrade` stops when the new installation lacks the library.
- In every database of the old server, run `ALTER EXTENSION
  pg_integrity_checksums UPDATE` **before** the capture.  Some releases [change
  checksum values](upgrading.md#which-upgrades-change-checksum-values), so do not
  update the extension between the capture and the verification.
- Keep the **server encoding**.  Text is hashed as stored, so a dump restored
  into another encoding gives other checksums for text that is not ASCII.
- PostgreSQL 18 and later enable data checksums in `initdb`, and `pg_upgrade`
  needs the same setting in both clusters.  For an old cluster without them, run
  `initdb --no-data-checksums`.

## 2. Capture the baseline

Stop the writes first: a row that changes after the capture is a difference
later.  Then, for every database:

```bash
pg_integrity_checksums capture --hash fnv64 \
  --db "host=old-server dbname=app user=postgres" --output before.json
```

Tables, indexes and sequences are captured in one snapshot.  Keep the file
outside the server.  The capture reads the whole database, so measure it on a
copy or a standby to plan the downtime, and raise `--workers`.

## 3. Move the database

With `pg_upgrade`:

```bash
pg_upgrade -b "$OLD_BIN" -B "$NEW_BIN" -d "$OLD_DATA" -D "$NEW_DATA" --check
pg_upgrade -b "$OLD_BIN" -B "$NEW_BIN" -d "$OLD_DATA" -D "$NEW_DATA"
```

or with a dump, made by the `pg_dump` of the new version:

```bash
pg_dump -Fc -h old-server -f app.dump app
createdb -h new-server app
pg_restore -h new-server -d app --exit-on-error app.dump
```

Do not delete the old cluster yet.  With `pg_upgrade --link` it must not be
started once the new one has been.

## 4. Verify

Before the application may write again:

```bash
pg_integrity_checksums verify --allow-version-mismatch \
  --db "host=new-server dbname=app user=postgres" --baseline before.json
```

```text
no changes
checked=7 ok=7 changed=0 schema_changed=0 new=0 missing=0 skipped=0
```

The exit code is 0.  Without `--allow-version-mismatch`, `verify` refuses a
baseline of another major version.  A table that lost or changed a row is
reported with exit code 1:

```text
CHANGED        table public.orders expected=1084804996755548056 actual=-4444332622494831332
checked=7 ok=6 changed=1 schema_changed=0 new=0 missing=0 skipped=0
```

While both servers run, [`compare`](cli.md#compare) finds the rows that differ:

```bash
pg_integrity_checksums compare --table public.orders \
  --source "host=old-server dbname=app user=postgres" \
  --target "host=new-server dbname=app user=postgres"
```

When everything is equal, let the application in, and capture a new baseline on
the new server for later checks.

## What this does not check

- **The pages of indexes.**  The logical checksum of an index is computed from
  its definition and the table, so it does not notice a damaged index.  After a
  move to another operating system or C library, text may sort in another order,
  and B-tree indexes copied with the data files are then wrong.  Check them with
  `amcheck` (`pg_amcheck --heapallindexed`) or rebuild them with `REINDEX`.
- **Everything that is not a table, an index or a sequence**: roles, privileges,
  functions, views, triggers and settings.  Compare `pg_dump --schema-only` and
  `pg_dumpall --globals-only` of both servers.
- **Large objects**, which are in a system table, and the rows behind foreign
  tables; see [Object scope](cli.md#object-scope).
