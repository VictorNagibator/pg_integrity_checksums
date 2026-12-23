---
template: home.html
title: Check that two copies of a PostgreSQL table hold the same data
hide:
  - navigation
  - toc
---

<section class="band hero" markdown>
<div class="lead" markdown>

# Check that two copies of a PostgreSQL table hold the same data

<div markdown>

One checksum for a table, an index or a whole database.  It ignores where rows
are stored, so it survives a restore, a migration or logical replication.

[Install the extension](#install){ .md-button .md-button--primary }
[Getting started](getting-started.md)
[All documentation](#documentation)

</div>
</div>

<div id="replica-demo">
<noscript><img src="assets/demo.gif" alt="The same table checksum on a database and its restored backup; after one value changes in the copy the checksum differs, and row checksums show the changed row"></noscript>
</div>
</section>

<section class="band" markdown>

## A replica can lose rows and still pass every page check

Page checksums and `amcheck` look for damage inside one cluster.  This extension
compares content between clusters.  Run them together: see
[Compared with other tools](concepts.md#compared-with-other-tools).

<div class="tools" markdown>
<div markdown>

`pg_integrity_checksums`

### Do two copies hold the same data?

- Compares live databases, or one against a saved baseline
- Runs online, in one MVCC snapshot
- Finds the differing rows, no primary key needed

</div>
<div markdown>

`pg_checksums`

### Is a page damaged on disk?

- One cluster
- The tool needs a stopped cluster; `data_checksums` works on read

</div>
<div markdown>

`amcheck`

### Are a table and its indexes structurally valid?

- One cluster
- Runs online

</div>
<div markdown>

`pg_comparator`

### Which rows differ between two tables?

- Both databases online at once
- Needs a primary key, and can sync the rows

</div>
</div>
</section>

<section class="band zone" markdown>

## Go from “something differs” to the exact row

Here order 4 has a different amount on the replica.  Each query runs on both
servers, and the table is never copied between them: see
[Finding differing rows](functions.md#finding-differing-rows).

<div class="steps" markdown>
<div markdown>

### Compare the table

One number per side tells you whether to look further.

~~~sql
SELECT pg_table_logical_checksum(
  'orders'::regclass);
~~~

<pre class="out">source   2845814488
replica  <mark>1958599353</mark></pre>

</div>
<div markdown>

### Compare buckets

Rows are split by key hash, the same way on every server.

~~~sql
SELECT bucket, checksum
FROM pg_table_bucket_checksums(
  'orders', 4);
~~~

<pre class="out">   source            replica
0  34e921ed70e11724  34e921ed70e11724
1  ab8de737e4d3b330  ab8de737e4d3b330
2  66042a66a75094e6  <mark>7bbdac12cde3db7f</mark>
3  2ca5061e8c764d7f  2ca5061e8c764d7f</pre>

</div>
<div markdown>

### List one bucket

Only the rows of bucket 2 are listed, with their keys.

~~~sql
SELECT key, row_checksum
FROM pg_table_row_checksums(
  'orders', 4, ARRAY[2]);
~~~

<pre class="out">     source            replica
(2)  26e274172226f7a2  26e274172226f7a2
(3)  834d851d4ff9dffb  834d851d4ff9dffb
(4)  42ffb50957d7c3aa  <mark>84a3219e33feac10</mark>
(7)  32c3a0ff6e8d048a  32c3a0ff6e8d048a</pre>

</div>
</div>
</section>

<section class="band split" markdown>
<div markdown>

## Faster than hashing rows in SQL

Measured on `pgbench_accounts` with PostgreSQL 18.7 and extension 2.9.1 on a
Ryzen 5 5600 with an NVMe SSD, under WSL2; medians of three runs.
See [Benchmarks](benchmarks.md) for the method and all results.

On a busy server, limit the read rate with
[`pg_integrity_checksums.max_read_rate`](operations.md#limiting-the-read-rate).

</div>
<div markdown>

### 1 GB, in memory

With four workers and the data in memory, a table checksum takes about as
long as reading the table.

<div class="bars">
<div><b>Read the table only</b><span style="--w:6.1">0.21 s, 4 workers</span><span class="serial" style="--w:8.8">0.30 s, serial</span></div>
<div class="own"><b>Logical, xxh3</b><span style="--w:5.9">0.20 s, 4 workers</span><span class="serial" style="--w:22.5">0.77 s, serial</span></div>
<div class="own"><b>Logical, fnv32 (default)</b><span style="--w:7.4">0.25 s, 4 workers</span><span class="serial" style="--w:31.6">1.08 s, serial</span></div>
<div><b>Hash row::text in SQL</b><span style="--w:24.6">0.84 s, 4 workers</span><span class="serial" style="--w:100.0">3.41 s, serial</span></div>
</div>

### 10 GB, from disk

From disk, a table checksum takes three to four times as long as reading
the table, with or without workers.

<div class="bars">
<div><b>Read the table only</b><span style="--w:5.6">1.99 s, 4 workers</span><span class="serial" style="--w:8.5">3.05 s, serial</span></div>
<div class="own"><b>Logical, xxh3</b><span style="--w:17.5">6.28 s, 4 workers</span><span class="serial" style="--w:24.5">8.78 s, serial</span></div>
<div class="own"><b>Logical, fnv32 (default)</b><span style="--w:20.4">7.30 s, 4 workers</span><span class="serial" style="--w:29.8">10.7 s, serial</span></div>
<div><b>Hash row::text in SQL</b><span style="--w:30.0">10.7 s, 4 workers</span><span class="serial" style="--w:100.0">35.8 s, serial</span></div>
</div>

</div>
</section>

<section class="band zone split" markdown>
<div markdown>

## Install

PostgreSQL 12 to 19; replace `16` with your version.  See
[Installation](installation.md) for the other packages.

The [companion CLI](cli.md) saves baselines, verifies databases against them and
reports to CI in text, JSON and JUnit.

</div>
<div markdown>

=== "Docker"

    ~~~bash
    docker run --rm -d --name pg-integrity \
      -e POSTGRES_PASSWORD=secret \
      ghcr.io/victornagibator/pg_integrity_checksums:pg16

    # once it has started: the image creates the extension itself
    docker exec pg-integrity psql -U postgres \
      -c "SELECT pg_table_logical_checksum('pg_class'::regclass)"
    ~~~

=== "APT"

    ~~~bash
    # with the PIGSTY repository configured
    sudo apt install postgresql-16-pg-integrity-checksums

    psql -d your_database -c "CREATE EXTENSION pg_integrity_checksums"
    ~~~

=== "PGXN"

    ~~~bash
    pgxn install pg_integrity_checksums

    psql -d your_database -c "CREATE EXTENSION pg_integrity_checksums"
    ~~~

=== "Source"

    ~~~bash
    git clone https://github.com/VictorNagibator/pg_integrity_checksums.git
    cd pg_integrity_checksums && make && sudo make install

    psql -d your_database -c "CREATE EXTENSION pg_integrity_checksums"
    ~~~

</div>
</section>

<section class="band" markdown>

## Documentation

<div class="map" markdown>
<div markdown>

### Start

- [Getting started](getting-started.md)
- [Installation](installation.md)
- [Concepts](concepts.md)
- [Upgrading](upgrading.md)

</div>
<div markdown>

### Guides

- [Verifying a logical replica](logical-replica.md)
- [Verifying an upgrade or migration](migration.md)
- [Operations](operations.md)
- [Troubleshooting](troubleshooting.md)

</div>
<div markdown>

### Reference

- [Functions](functions.md)
- [CLI](cli.md)

</div>
<div markdown>

### Internals

- [Architecture](architecture.md)
- [Benchmarks](benchmarks.md)
- [Testing and releases](testing.md)

</div>
</div>

Checksums find accidental differences.  FNV-1a, the default hash, is **not
cryptographic**: it does not prove that nobody tampered with the data.
Checksums do not replace backups.
{ .limits }

</section>
