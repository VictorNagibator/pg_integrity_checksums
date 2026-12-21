#!/usr/bin/env python3
"""Fuzz the checksum functions with corrupted relation files.

    PG_CONFIG=/path/to/pg_config test/fuzz/corrupt_pages.py [--minutes N] [--seed N]

The extension has to report corruption, so it must not crash on it: an error
is a good answer to a damaged page, and so is a checksum; a backend that dies,
or that a statement timeout has to stop, is a bug.

Every round overwrites the files of a set of small tables and indexes with
damaged copies of their pages while the server is down, starts it, and calls
every checksum function that reads them.  Use a PostgreSQL and an extension
built with AddressSanitizer and UBSan, which turn a stray read into a crash
(see docs/testing.md).  Page checksums are off, or no damage would get past
PostgreSQL's own check.

The damage only depends on the seed, the round and the relation.  On a failure
the damaged file and the query are kept in --out, and the exit code is 1.
"""

import argparse
import os
import random
import re
import shutil
import struct
import subprocess
import sys
import tempfile
import time
from pathlib import Path

# Assertions of PostgreSQL that its own reading of a damaged tuple can break.
# Without assertions the same tuple is simply visible or not.
POSTGRES_ASSERTIONS = ("heapam_visibility.c",)

BLCKSZ = 8192
ITEM_ID_SIZE = 4
PAGE_HEADER_SIZE = 24
TUPLE_HEADER_SIZE = 23

SETUP = r"""
CREATE EXTENSION pg_integrity_checksums;
CREATE TYPE mood AS ENUM ('sad', 'ok', 'happy');
CREATE TYPE pair AS (n integer, s text);
CREATE FUNCTION rows_of(n integer) RETURNS TABLE(
    i integer, big bigint, small smallint, f float8, b boolean, d date,
    ts timestamptz, u uuid, t text, v varchar, n1 numeric, raw bytea, nul text)
LANGUAGE sql AS $$
    SELECT g, g * 1000003::bigint, (g % 100)::smallint, (g / 7.0)::float8, g % 3 = 0,
           '2026-01-01'::date + g, '2026-01-01 00:00+00'::timestamptz + g * interval '1 hour',
           md5(g::text)::uuid, repeat(md5(g::text), 1 + g % 5), 'v' || g,
           (g * 123456789::numeric) / 1000, decode(md5(g::text), 'hex'),
           CASE WHEN g % 2 = 0 THEN 'x' || g END
    FROM generate_series(1, $1) g
$$;

CREATE TABLE scalars AS SELECT * FROM rows_of(150);
CREATE INDEX scalars_btree ON scalars (i, t);
CREATE INDEX scalars_expr ON scalars (lower(t), (i + 1)) WHERE b;
CREATE INDEX scalars_hash ON scalars USING hash (t);
CREATE INDEX scalars_brin ON scalars USING brin (i, d);

CREATE TABLE nested AS
SELECT g AS id, ARRAY[g, NULL, g + 1] AS ia, ARRAY['a' || g, NULL, repeat('b', g)] AS ta,
       ROW(g, 'p' || g)::pair AS p, (ARRAY['sad', 'ok', 'happy'])[1 + g % 3]::mood AS m,
       int4range(g, g + 5) AS r, jsonb_build_object('k', g, 'l', ARRAY[g, g]) AS j,
       point(g, -g) AS pt, 'pg_class'::regclass AS rc, ARRAY[ROW(g, NULL)::pair] AS pa,
       ('a' || g || ' b' || g % 7)::tsvector AS tv
FROM generate_series(1, 60) g;
CREATE INDEX nested_gin ON nested USING gin (tv);
CREATE INDEX nested_gist ON nested USING gist (r);
CREATE INDEX nested_spgist ON nested USING spgist (pt);

CREATE TABLE toasted (id integer PRIMARY KEY, big text, tail integer);
ALTER TABLE toasted ALTER COLUMN big SET STORAGE EXTERNAL;
INSERT INTO toasted SELECT g, repeat(md5(g::text), 200), g FROM generate_series(1, 20) g;

-- Dead, locked, updated and HOT-chained tuples.
CREATE TABLE churned (id integer PRIMARY KEY, t text) WITH (fillfactor = 60);
INSERT INTO churned SELECT g, 'c' || g FROM generate_series(1, 200) g;
UPDATE churned SET t = t || 'u' WHERE id % 3 = 0;
DELETE FROM churned WHERE id % 7 = 0;
BEGIN; SELECT count(*) FROM (SELECT 1 FROM churned WHERE id < 20 FOR UPDATE) s; COMMIT;
CHECKPOINT;
"""

HEAP_PHYSICAL = [
    "SELECT pg_table_physical_checksum('{0}')",
    "SELECT pg_table_physical_checksum('{0}', true, 'xxh3')",
    "SELECT count(pg_tuple_physical_checksum('{0}', format('(%s,%s)', b, o)::tid, true))"
    " FROM generate_series(0, {1} - 1) b, generate_series(1, 5) o",
    "SELECT count(pg_page_checksum('{0}', b)) FROM generate_series(0, {1} - 1) b",
    "SELECT count(*) FROM pg_relation_page_checksum_status('{0}')",
]
HEAP_LOGICAL = [
    "SELECT pg_table_logical_checksum('{0}')",
    "SELECT pg_table_logical_checksum('{0}', 'xxh3')",
    "SELECT count(*) FROM pg_table_bucket_checksums('{0}', 16)",
    "SELECT count(*) FROM pg_table_row_checksums('{0}', 4)",
    "SELECT count(*) FROM pg_table_block_checksums('{0}')",
    "SELECT count(pg_tuple_logical_checksum('{0}', format('(%s,%s)', b, o)::tid))"
    " FROM generate_series(0, {1} - 1) b, generate_series(1, 5) o",
    "SELECT count(pg_cell_checksum('{0}', format('(%s,%s)', b, o)::tid, c))"
    " FROM generate_series(0, {1} - 1) b, generate_series(1, 3) o, generate_series(1, 13) c",
]
INDEX_PHYSICAL = [
    "SELECT pg_index_physical_checksum('{0}')",
    "SELECT pg_index_physical_checksum('{0}', 'fnv64')",
]


class Fuzzer:
    def __init__(self, args):
        self.args = args
        self.bindir = Path(
            subprocess.check_output([args.pg_config, "--bindir"], text=True).strip()
        )
        self.work = Path(tempfile.mkdtemp(prefix="pgics-fuzz."))
        self.data = self.work / "data"
        self.log = self.work / "server.log"
        self.env = dict(
            os.environ,
            PGHOST=str(self.work),
            PGPORT="5432",
            PGUSER="postgres",
            PGDATABASE="postgres",
            PGOPTIONS="-c statement_timeout=30s",
        )
        self.env.setdefault("ASAN_OPTIONS", "detect_leaks=0:abort_on_error=1")
        self.env.setdefault("UBSAN_OPTIONS", "halt_on_error=1:print_stacktrace=1")
        self.failures = 0
        self.ignored = 0

    def run(self, program, *args, **kwargs):
        return subprocess.run(
            [str(self.bindir / program), *args], env=self.env, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, check=True, **kwargs
        ).stdout

    def start(self):
        # Not captured: the server would keep the pipe open.
        subprocess.run(
            [str(self.bindir / "pg_ctl"), "-D", str(self.data), "-l", str(self.log),
             "-w", "-s", "start"],
            env=self.env, check=True, stdout=subprocess.DEVNULL,
        )

    def stop(self, mode="fast"):
        subprocess.run(
            [str(self.bindir / "pg_ctl"), "-D", str(self.data), "-m", mode, "-w", "-s", "stop"],
            env=self.env, check=True, stdout=subprocess.DEVNULL,
        )

    def psql(self, sql):
        """Run sql with an error per statement allowed; return code and output."""
        p = subprocess.run(
            [str(self.bindir / "psql"), "-XAtq", "-f", "-"],
            env=self.env, input=sql, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
            encoding="utf-8", errors="replace",
        )
        return p.returncode, p.stdout

    def setup(self):
        initdb = ["-D", str(self.data), "-U", "postgres", "-A", "trust", "--no-sync"]
        if "--no-data-checksums" in self.run("initdb", "--help"):
            initdb.append("--no-data-checksums")
        self.run("initdb", *initdb)
        with open(self.data / "postgresql.conf", "a") as conf:
            conf.write(
                "listen_addresses = ''\n"
                f"unix_socket_directories = '{self.work}'\n"
                # Nothing else may read the damaged files.
                "autovacuum = off\nfsync = off\nfull_page_writes = off\n"
                "restart_after_crash = on\nlog_min_messages = log\n"
            )
        self.start()
        self.run("psql", "-Xq", "-v", "ON_ERROR_STOP=1", "-c", "SELECT 1")
        code, out = self.psql("\\set ON_ERROR_STOP on\n" + SETUP)
        if code != 0:
            sys.exit(f"setup failed:\n{out}")
        _, out = self.psql(
            "SELECT c.relname, c.relkind, pg_relation_filepath(c.oid) FROM pg_class c"
            " WHERE c.relnamespace = 'public'::regnamespace AND c.relkind IN ('r', 'i')"
            " ORDER BY 1;"
        )
        self.stop()
        self.relations = []
        for line in out.splitlines():
            name, kind, path = line.split("|")
            pages = (self.data / path).read_bytes()
            if not pages or len(pages) % BLCKSZ:
                sys.exit(f"unexpected size of {name}: {len(pages)}")
            self.relations.append((name, kind, self.data / path, pages))

    def close(self):
        if (self.data / "postmaster.pid").exists():
            self.stop("immediate")
        shutil.rmtree(self.work)

    # Damage ---------------------------------------------------------------

    def damage(self, rng, original, heap):
        """Return damaged pages, and whether the content of a value may be."""
        pages = bytearray(original)
        nblocks = len(pages) // BLCKSZ
        in_values = False
        for _ in range(rng.choice([1, 1, 1, 2, 4])):
            page = rng.randrange(nblocks) * BLCKSZ
            lower, upper, special = struct.unpack_from("<HHH", pages, page + 12)
            nitems = max(0, (min(lower, BLCKSZ) - PAGE_HEADER_SIZE) // ITEM_ID_SIZE)
            what = rng.random()
            if nitems and what < 0.35:
                at = page + PAGE_HEADER_SIZE + rng.randrange(nitems) * ITEM_ID_SIZE
                self.damage_item(rng, pages, at, page, nitems)
            elif heap and nitems and what < 0.75:
                item, = struct.unpack_from(
                    "<I", pages, page + PAGE_HEADER_SIZE + rng.randrange(nitems) * ITEM_ID_SIZE)
                offset, length = item & 0x7FFF, item >> 17
                if length < TUPLE_HEADER_SIZE or offset + length > BLCKSZ:
                    continue
                self.damage_tuple(rng, pages, page + offset, length)
            elif what < 0.85:
                self.damage_number(rng, pages, page + rng.choice([10, 12, 14, 16, 18]), 2)
            elif not heap and special < BLCKSZ and what < 0.93:
                self.damage_number(rng, pages, page + rng.randrange(special, BLCKSZ - 1), 2)
            else:
                in_values = True
                size = rng.choice([1, 1, 2, 4, 8, 64, 512])
                at = page + rng.randrange(BLCKSZ - size + 1)
                kind = rng.randrange(4)
                if kind == 0:
                    pages[at:at + size] = bytes(size)
                elif kind == 1:
                    pages[at:at + size] = b"\xff" * size
                elif kind == 2:
                    pages[at:at + size] = rng.randbytes(size)
                else:
                    source = rng.randrange(len(pages) - size + 1)
                    pages[at:at + size] = pages[source:source + size]
        return bytes(pages), in_values

    @staticmethod
    def damage_number(rng, pages, at, size):
        """Replace a little-endian number by a flipped, near or extreme one."""
        value = int.from_bytes(pages[at:at + size], "little")
        top = 1 << (8 * size)
        value = rng.choice([
            value ^ (1 << rng.randrange(8 * size)), value + 1, value - 1, 0, 1, top - 1,
            top // 2, rng.randrange(top), rng.randrange(256),
        ])
        pages[at:at + size] = (value % top).to_bytes(size, "little")

    @staticmethod
    def damage_item(rng, pages, at, page, nitems):
        item, = struct.unpack_from("<I", pages, at)
        offset, flags, length = item & 0x7FFF, item >> 15 & 3, item >> 17
        kind = rng.randrange(5)
        if kind == 0:
            offset = rng.choice([0, 1, 24, offset + 1, offset + 4, 8191, 8192, 0x7FFF,
                                 rng.randrange(0x8000)])
        elif kind == 1:
            length = rng.choice([0, 1, 22, 23, 24, length + 1, length + 64, length // 2,
                                 0x7FFF, rng.randrange(0x8000)])
        elif kind == 2:
            flags = rng.randrange(4)
        elif kind == 3:
            other = page + PAGE_HEADER_SIZE + rng.randrange(nitems) * ITEM_ID_SIZE
            pages[at:at + 4] = pages[other:other + 4]
            return
        else:
            flags, offset = 2, rng.choice([0, 1, nitems, nitems + 1, rng.randrange(0x8000)])
        struct.pack_into("<I", pages, at,
                         offset & 0x7FFF | flags << 15 | (length & 0x7FFF) << 17)

    def damage_tuple(self, rng, pages, at, length):
        # xmin, xmax, cid, ctid, infomask2, infomask, hoff, null bitmap
        field, size = rng.choice([
            (0, 4), (4, 4), (8, 4), (12, 4), (16, 2), (18, 2), (18, 2), (18, 2), (20, 2),
            (20, 2), (20, 2), (22, 1), (22, 1), (22, 1), (23, 1),
        ])
        if field + size <= length:
            self.damage_number(rng, pages, at + field, size)

    # Rounds ---------------------------------------------------------------

    def queries(self, name, kind, nblocks, in_values):
        if kind == "i":
            return [q.format(name, nblocks) for q in INDEX_PHYSICAL]
        queries = list(HEAP_PHYSICAL)
        # A damaged value goes to the type's send function in PostgreSQL,
        # which trusts it, as any SELECT does.
        if not in_values:
            queries += HEAP_LOGICAL
        return [q.format(name, nblocks) for q in queries]

    def round(self, number):
        damaged = []
        for name, kind, path, original in self.relations:
            rng = random.Random(f"{self.args.seed}:{number}:{name}")
            pages, in_values = self.damage(rng, original, kind == "r")
            path.write_bytes(pages)
            damaged.append((name, kind, len(pages) // BLCKSZ, in_values, pages))
        self.start()
        errors = checks = 0
        for name, kind, nblocks, in_values, pages in damaged:
            queries = self.queries(name, kind, nblocks, in_values)
            code, out = self.psql(";\n".join(queries) + ";\n")
            checks += len(queries)
            errors += len(re.findall(r"ERROR:", out))
            if code != 0 or "statement timeout" in out:
                self.failure(number, name, queries, pages)
        self.stop()
        return checks, errors

    def failure(self, number, name, queries, pages):
        for query in queries:
            self.wait_ready()
            start = self.log.stat().st_size
            code, out = self.psql(query + ";\n")
            if code != 0 or "statement timeout" in out:
                break
        self.wait_ready()
        with open(self.log, errors="replace") as log:
            log.seek(start)
            report = log.read()
        trap = re.search(r'^TRAP: .*File: "([^"]*)"', report, re.M)
        if trap and trap.group(1) in POSTGRES_ASSERTIONS:
            self.ignored += 1
            return
        self.failures += 1
        out = Path(self.args.out)
        out.mkdir(parents=True, exist_ok=True)
        base = out / f"seed{self.args.seed}-round{number}-{name}"
        base.with_suffix(".pages").write_bytes(pages)
        base.with_suffix(".log").write_text(f"{query};\n\n{report}")
        frames = re.findall(r"^\s+#\d+ \S+ in (\S+)", report, re.M)[:12]
        print(f"FAILED seed {self.args.seed} round {number} {name}: {query}\n"
              f"  {' < '.join(frames) or report[:600]}\n  kept {base}.*", flush=True)

    def wait_ready(self):
        for _ in range(300):
            if self.psql("SELECT 1;")[0] == 0:
                return
            time.sleep(0.1)
        sys.exit(f"the server did not come back:\n{self.log.read_text(errors='replace')[-3000:]}")


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--pg-config", default=os.environ.get("PG_CONFIG", "pg_config"))
    parser.add_argument("--minutes", type=float, default=1)
    parser.add_argument("--rounds", type=int, help="stop after this many rounds instead")
    parser.add_argument("--first-round", type=int, default=0, help="to repeat a failure")
    parser.add_argument("--seed", type=int, default=random.randrange(1 << 32))
    parser.add_argument("--out", default="fuzz-failures")
    args = parser.parse_args()

    fuzzer = Fuzzer(args)
    print(f"seed {args.seed}", flush=True)
    deadline = time.monotonic() + args.minutes * 60
    number, checks, errors = args.first_round, 0, 0
    try:
        fuzzer.setup()
        while (number - args.first_round < args.rounds if args.rounds
               else time.monotonic() < deadline):
            c, e = fuzzer.round(number)
            checks, errors, number = checks + c, errors + e, number + 1
    finally:
        fuzzer.close()
    print(f"{number - args.first_round} rounds, {checks} calls, {errors} errors reported, "
          f"{fuzzer.ignored} assertions of PostgreSQL ignored, {fuzzer.failures} failures")
    return 1 if fuzzer.failures else 0


if __name__ == "__main__":
    sys.exit(main())
