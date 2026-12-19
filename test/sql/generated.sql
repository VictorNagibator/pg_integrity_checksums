-- Generated columns.  A virtual one (PostgreSQL 18+) is not stored, and its
-- value must be computed: a table with a virtual column has the checksums of
-- the same table with a stored one.  Earlier releases compare stored with
-- stored, so that the output is the same.
SELECT CASE WHEN current_setting('server_version_num')::int >= 180000
            THEN 'VIRTUAL' ELSE 'STORED' END AS kind \gset
CREATE TABLE gen_v (id int PRIMARY KEY, a int,
    b int GENERATED ALWAYS AS (a * 2) :kind,
    c text GENERATED ALWAYS AS ('v' || repeat('x', a)) :kind);
CREATE TABLE gen_s (id int PRIMARY KEY, a int,
    b int GENERATED ALWAYS AS (a * 2) STORED,
    c text GENERATED ALWAYS AS ('v' || repeat('x', a)) STORED);
INSERT INTO gen_v (id, a) SELECT g, nullif(g % 50, 7) FROM generate_series(1, 5000) g;
INSERT INTO gen_s (id, a) SELECT id, a FROM gen_v;

SELECT bool_and(pg_table_logical_checksum('gen_v', a) =
                pg_table_logical_checksum('gen_s', a)) AS table_equal
FROM unnest(ARRAY['fnv32', 'fnv64', 'crc32c', 'xxh3']) a;
SET pg_integrity_checksums.workers = 2;
SELECT pg_table_logical_checksum('gen_v') = pg_table_logical_checksum('gen_s') AS parallel_equal;
RESET pg_integrity_checksums.workers;

-- Cells and tuples.
SELECT bool_and(pg_cell_checksum('gen_v', v.ctid, n) = pg_cell_checksum('gen_s', s.ctid, n)) AS cells_equal,
       bool_and(pg_tuple_logical_checksum('gen_v', v.ctid) =
                pg_tuple_logical_checksum('gen_s', s.ctid)) AS tuples_equal
FROM gen_v v JOIN gen_s s USING (id), generate_series(1, 4) n WHERE id <= 60;

-- Buckets and rows, also with a generated column as the key.
SELECT count(*) AS differing_buckets
FROM (SELECT * FROM pg_table_bucket_checksums('gen_v', 16, ARRAY['b', 'c'])
      EXCEPT
      SELECT * FROM pg_table_bucket_checksums('gen_s', 16, ARRAY['b', 'c'])) d;
SELECT count(*) FILTER (WHERE row_count > 0) > 1 AS key_spreads_rows
FROM pg_table_bucket_checksums('gen_v', 16, ARRAY['b']);

-- The database scan, which reads the table together with its index.
SELECT count(DISTINCT checksum) AS distinct_tables
FROM pg_database_logical_checksums(relations => ARRAY['gen_v', 'gen_s']::regclass[]);

-- The value counts.
CREATE TABLE gen_x (id int PRIMARY KEY, a int,
    b int GENERATED ALWAYS AS (a * 3) :kind,
    c text GENERATED ALWAYS AS ('v' || repeat('x', a)) :kind);
INSERT INTO gen_x (id, a) SELECT id, a FROM gen_v;
SELECT pg_table_logical_checksum('gen_x') <> pg_table_logical_checksum('gen_v') AS expression_counts;

-- Partitions: each computes its own columns.
CREATE TABLE gen_p (id int, a int, b int GENERATED ALWAYS AS (a * 2) :kind,
    c text GENERATED ALWAYS AS ('v' || repeat('x', a)) :kind) PARTITION BY RANGE (id);
CREATE TABLE gen_p1 PARTITION OF gen_p FOR VALUES FROM (0) TO (2500);
CREATE TABLE gen_p2 PARTITION OF gen_p FOR VALUES FROM (2500) TO (10000);
INSERT INTO gen_p (id, a) SELECT id, a FROM gen_v;
SELECT pg_table_logical_checksum('gen_p') = pg_table_logical_checksum('gen_s') AS partitioned_equal;

DROP TABLE gen_v, gen_s, gen_x, gen_p;
