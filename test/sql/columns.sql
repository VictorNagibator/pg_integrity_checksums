-- Logical checksums of chosen columns (2.11.0): pg_table_columns_checksum()
-- and the columns argument of the bucket and row functions.

CREATE TABLE col_a (id integer PRIMARY KEY, v text, n numeric, updated_at timestamptz);
INSERT INTO col_a SELECT g, 'v' || g, g / 4.0, '2026-01-01' FROM generate_series(1, 3000) g;

-- The same data with another column order, another updated_at, a dropped and
-- an additional column.
CREATE TABLE col_b (gone integer, updated_at timestamptz, n numeric, extra text,
                    id integer PRIMARY KEY, v text);
INSERT INTO col_b SELECT 1, '2026-02-02', n, 'x', id, v FROM col_a ORDER BY id DESC;
ALTER TABLE col_b DROP COLUMN gone;

-- Every column in table order is the table checksum, for every algorithm.
SELECT a.algo,
       pg_table_columns_checksum('col_a', '{id,v,n,updated_at}', a.algo) =
       pg_table_logical_checksum('col_a', a.algo) AS eq_table
FROM (VALUES ('fnv32'), ('fnv64'), ('crc32c'), ('xxh3')) AS a(algo);

-- A list of columns is the checksum of a table that has only them.
CREATE TABLE col_vn AS SELECT v, n FROM col_a;
SELECT pg_table_columns_checksum('col_a', '{v,n}') =
       pg_table_logical_checksum('col_vn', 'fnv64') AS eq_projection;

-- Columns are matched by name, whatever their place in the table.
SELECT pg_table_columns_checksum('col_a', '{id,v,n}') =
       pg_table_columns_checksum('col_b', '{id,v,n}') AS same_data,
       pg_table_columns_checksum('col_a', '{id,updated_at}') =
       pg_table_columns_checksum('col_b', '{id,updated_at}') AS same_updated_at,
       pg_table_columns_checksum('col_a', '{id,v}') =
       pg_table_columns_checksum('col_a', '{v,id}') AS same_in_other_order;

-- The value is portable.
SELECT pg_table_columns_checksum('col_a', '{id,v,n}') AS checksum;

-- Buckets and rows of chosen columns find the row that differs in them, and
-- not the updated_at that differs in every row.
UPDATE col_b SET v = 'changed' WHERE id = 1234;
CREATE TEMP TABLE col_buckets AS
SELECT bucket
FROM pg_table_bucket_checksums('col_a', 64, columns => '{id,v,n}') a
JOIN pg_table_bucket_checksums('col_b', 64, columns => '{id,v,n}') b USING (bucket)
WHERE a.checksum <> b.checksum;
SELECT count(*) AS buckets FROM col_buckets;
SELECT key
FROM pg_table_row_checksums('col_a', 64, (SELECT array_agg(bucket) FROM col_buckets), columns => '{id,v,n}') a
JOIN pg_table_row_checksums('col_b', 64, (SELECT array_agg(bucket) FROM col_buckets), columns => '{id,v,n}') b USING (key_hash, key)
WHERE a.row_checksum <> b.row_checksum;

-- The key does not have to be among the columns; the buckets stay the same.
SELECT bool_and(a.row_count = b.row_count) AS same_buckets
FROM pg_table_bucket_checksums('col_a', 16) a
JOIN pg_table_bucket_checksums('col_a', 16, columns => '{v}') b USING (bucket);

-- With the whole row as the key, the key is made of the chosen columns.
SELECT key FROM pg_table_row_checksums('col_a', key_columns => '{}', columns => '{v,id}')
WHERE key LIKE '(v7,%';
SELECT count(*) AS differing
FROM pg_table_bucket_checksums('col_a', 16, '{}', columns => '{v,n}') a
JOIN pg_table_bucket_checksums('col_vn', 16) b USING (bucket)
WHERE a.checksum <> b.checksum OR a.row_count <> b.row_count;

-- Partitions, one of them with its columns in another order.
CREATE TABLE col_part (id integer, v text, n numeric, updated_at timestamptz)
    PARTITION BY RANGE (id);
CREATE TABLE col_part1 PARTITION OF col_part FOR VALUES FROM (0) TO (1000);
CREATE TABLE col_part2 (updated_at timestamptz, n numeric, id integer, v text);
ALTER TABLE col_part ATTACH PARTITION col_part2 FOR VALUES FROM (1000) TO (4000);
INSERT INTO col_part SELECT * FROM col_a;
SELECT pg_table_columns_checksum('col_part', '{n,id}') =
       pg_table_columns_checksum('col_a', '{n,id}') AS partitioned;

-- Parallel scans return the same values.  The low fillfactor gives the
-- partition many chunks of blocks, so that the workers get some of them and
-- not only the leader; its columns are in another order.
CREATE TABLE col_big (id integer, v text, n numeric) PARTITION BY RANGE (id);
CREATE TABLE col_big1 (n numeric, id integer, v text) WITH (fillfactor = 10);
ALTER TABLE col_big ATTACH PARTITION col_big1 FOR VALUES FROM (0) TO (100000);
INSERT INTO col_big SELECT g, 'v' || g, g / 4.0 FROM generate_series(1, 20000) g;
CREATE TEMP TABLE col_serial AS
SELECT 'table' AS what, pg_table_columns_checksum('col_big', '{v,id}') AS checksum
UNION ALL
SELECT 'bucket ' || bucket, checksum
FROM pg_table_bucket_checksums('col_big', 8, '{v,id}', columns => '{n,v}')
UNION ALL
SELECT 'row ' || key, row_checksum
FROM pg_table_row_checksums('col_big', key_columns => '{id}', columns => '{n,v}');
SET pg_integrity_checksums.workers = 2;
SELECT count(*) AS compared, count(*) FILTER (WHERE s.checksum IS DISTINCT FROM p.checksum) AS differing
FROM col_serial s
FULL JOIN (
    SELECT 'table' AS what, pg_table_columns_checksum('col_big', '{v,id}') AS checksum
    UNION ALL
    SELECT 'bucket ' || bucket, checksum
    FROM pg_table_bucket_checksums('col_big', 8, '{v,id}', columns => '{n,v}')
    UNION ALL
    SELECT 'row ' || key, row_checksum
    FROM pg_table_row_checksums('col_big', key_columns => '{id}', columns => '{n,v}')) p USING (what);
RESET pg_integrity_checksums.workers;

-- An empty table, and NULL arguments.
CREATE TABLE col_empty (a integer, b integer);
SELECT pg_table_columns_checksum('col_empty', '{b}') =
       pg_table_logical_checksum('col_empty', 'fnv64') AS empty,
       pg_table_columns_checksum(NULL, '{b}') IS NULL AS null_table,
       pg_table_columns_checksum('col_empty', NULL) IS NULL AS null_columns;

-- Errors.
SELECT pg_table_columns_checksum('col_a', '{}');
SELECT pg_table_columns_checksum('col_a', '{nope}');
SELECT pg_table_columns_checksum('col_b', '{gone}');
SELECT pg_table_columns_checksum('col_a', '{id,id}');
SELECT pg_table_columns_checksum('col_a', '{id,NULL}');
SELECT pg_table_columns_checksum('col_a', '{{id}}');
SELECT pg_table_columns_checksum('col_a', '{id}', 'md5');
SELECT * FROM pg_table_bucket_checksums('col_a', 4, columns => '{}');
SELECT * FROM pg_table_row_checksums('col_a', columns => '{nope}');

-- SELECT on the table is required.
CREATE ROLE regress_columns_reader;
SET ROLE regress_columns_reader;
SELECT pg_table_columns_checksum('col_a', '{id}');
RESET ROLE;

DROP TABLE col_a, col_b, col_vn, col_part, col_big, col_empty;
DROP ROLE regress_columns_reader;
