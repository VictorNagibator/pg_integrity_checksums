-- Parallel checksum tests (table, index, and database levels)
-- Verifies that parallel computation produces identical, deterministic results.

CREATE TABLE test_parallel (
    id integer PRIMARY KEY,
    group_id integer NOT NULL,
    data text NOT NULL,
    padding char(200) DEFAULT 'x'
);

INSERT INTO test_parallel (id, group_id, data)
SELECT gs, gs % 10, 'data_' || gs FROM generate_series(1, 5000) gs;

CREATE INDEX idx_test_parallel_group ON test_parallel (group_id);
CREATE INDEX idx_test_parallel_data ON test_parallel (data);
CREATE INDEX idx_test_parallel_hash ON test_parallel USING hash (data);

-- Test A: parallel table physical checksum equals serial
DO $$
DECLARE
    serial_val bigint;
    parallel_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_table_physical_checksum('test_parallel'::regclass, false);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_table_physical_checksum('test_parallel'::regclass, false);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test A failed: parallel table physical checksum differs from serial';
    END IF;
END;
$$;

-- Test B: parallel table logical checksum equals serial
DO $$
DECLARE
    serial_val bigint;
    parallel_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_table_logical_checksum('test_parallel'::regclass);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_table_logical_checksum('test_parallel'::regclass);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test B failed: parallel table logical checksum differs from serial';
    END IF;
END;
$$;

-- Test C: parallel index physical checksum equals serial
DO $$
DECLARE
    serial_val integer;
    parallel_val integer;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_index_physical_checksum('idx_test_parallel_group'::regclass);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_index_physical_checksum('idx_test_parallel_group'::regclass);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test C failed: parallel index physical checksum differs from serial';
    END IF;
END;
$$;

-- Test D: parallel index logical checksum equals serial
DO $$
DECLARE
    serial_val integer;
    parallel_val integer;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_index_logical_checksum('idx_test_parallel_group'::regclass);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_index_logical_checksum('idx_test_parallel_group'::regclass);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test D failed: parallel index logical checksum differs from serial';
    END IF;
END;
$$;

-- Test D2: parallel Hash index logical checksum equals serial.  Hash index
-- descriptors store int4 hash codes, while FormIndexDatum returns the
-- original text value; this covers the original-input-type path in workers.
DO $$
DECLARE
    serial_val integer;
    parallel_val integer;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_index_logical_checksum('idx_test_parallel_hash'::regclass);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_index_logical_checksum('idx_test_parallel_hash'::regclass);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test D2 failed: parallel hash index logical checksum differs from serial';
    END IF;
END;
$$;

-- Test E: parallel database physical checksum equals serial
DO $$
DECLARE
    serial_val bigint;
    parallel_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_database_physical_checksum(false, false);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_database_physical_checksum(false, false);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test E failed: parallel database physical checksum differs from serial';
    END IF;
END;
$$;

-- Test F: parallel database logical checksum equals serial
DO $$
DECLARE
    serial_val bigint;
    parallel_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '0', true);
    serial_val := pg_database_logical_checksum(false, false);
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    parallel_val := pg_database_logical_checksum(false, false);
    IF serial_val IS NULL OR serial_val != parallel_val THEN
        RAISE EXCEPTION 'Test F failed: parallel database logical checksum differs from serial';
    END IF;
END;
$$;

-- Test G: parallel results are deterministic across repeated runs
DO $$
DECLARE
    first_val bigint;
    second_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    first_val := pg_table_physical_checksum('test_parallel'::regclass, false);
    second_val := pg_table_physical_checksum('test_parallel'::regclass, false);
    IF first_val != second_val THEN
        RAISE EXCEPTION 'Test G failed: parallel checksum is not deterministic';
    END IF;
END;
$$;

-- Test H: parallel physical and logical checksums are different
DO $$
DECLARE
    physical_val bigint;
    logical_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    physical_val := pg_table_physical_checksum('test_parallel'::regclass, false);
    logical_val := pg_table_logical_checksum('test_parallel'::regclass);
    IF physical_val = logical_val THEN
        RAISE EXCEPTION 'Test H failed: parallel physical and logical checksums should differ';
    END IF;
END;
$$;

-- Test I: parallel checksum changes after data modification
DO $$
DECLARE
    before_val bigint;
    after_val bigint;
BEGIN
    PERFORM set_config('pg_integrity_checksums.workers', '4', true);
    before_val := pg_table_logical_checksum('test_parallel'::regclass);

    UPDATE test_parallel SET data = 'modified' WHERE id = 1;
    after_val := pg_table_logical_checksum('test_parallel'::regclass);
    UPDATE test_parallel SET data = 'data_1' WHERE id = 1;

    IF before_val = after_val THEN
        RAISE EXCEPTION 'Test I failed: parallel checksum should change after data modification';
    END IF;
END;
$$;

-- Test J: parallel bucket checksums equal serial ones, for both algorithms,
-- the primary key, chosen key columns and the whole row, and for a
-- partitioned table with a partition whose columns are in another order.
CREATE TABLE test_parallel_part (id integer, data text) PARTITION BY RANGE (id);
CREATE TABLE test_parallel_part_1 PARTITION OF test_parallel_part
    FOR VALUES FROM (0) TO (2500);
CREATE TABLE test_parallel_part_2 (data text, id integer);
ALTER TABLE test_parallel_part ATTACH PARTITION test_parallel_part_2
    FOR VALUES FROM (2500) TO (10000);
INSERT INTO test_parallel_part
    SELECT i, repeat('p' || i, 40) FROM generate_series(1, 5000) i;

CREATE FUNCTION test_parallel_buckets() RETURNS TABLE(
    rel text, algo text, keys text, bucket integer, row_count bigint,
    checksum bytea)
LANGUAGE sql AS $$
    SELECT r, a, coalesce(k.k::text, 'pk'), b.*
    FROM unnest(ARRAY['test_parallel', 'test_parallel_part']) r,
         unnest(ARRAY['fnv32', 'fnv64']) a,
         (VALUES (NULL::text[]), ('{data}'), ('{}')) k(k),
         pg_table_bucket_checksums(r::regclass, 37, k.k, a) b
$$;

SET pg_integrity_checksums.workers = 0;
CREATE TEMP TABLE test_parallel_buckets_serial AS
    SELECT * FROM test_parallel_buckets();
SET pg_integrity_checksums.workers = 4;
CREATE TEMP TABLE test_parallel_buckets_par AS
    SELECT * FROM test_parallel_buckets();
RESET pg_integrity_checksums.workers;
SELECT count(*) AS bucket_rows,
       count(*) FILTER (WHERE s IS DISTINCT FROM p) AS differing,
       sum(s.row_count) AS serial_rows
FROM test_parallel_buckets_serial s
FULL JOIN test_parallel_buckets_par p USING (rel, algo, keys, bucket);
DROP TABLE test_parallel_buckets_serial, test_parallel_buckets_par;
DROP FUNCTION test_parallel_buckets();

-- Test K: parallel row and block range checksums equal serial ones (2.10.0).
-- Parallel rows come in no particular order, so compare them as sets.
CREATE FUNCTION test_parallel_rows() RETURNS TABLE(
    rel text, algo text, keys text, only_buckets text, bucket integer,
    key_hash bytea, key text, row_checksum bytea, row_tid tid, row_table regclass)
LANGUAGE sql AS $$
    SELECT r, a, coalesce(k.k::text, 'pk'), coalesce(o.o::text, 'all'), x.*
    FROM unnest(ARRAY['test_parallel', 'test_parallel_part']) r,
         unnest(ARRAY['fnv32', 'xxh3']) a,
         (VALUES (NULL::text[]), ('{data}'), ('{}')) k(k),
         (VALUES (NULL::integer[]), ('{0,5,36}')) o(o),
         pg_table_row_checksums(r::regclass, 37, o.o, k.k, a) x
$$;
CREATE FUNCTION test_parallel_blocks() RETURNS TABLE(
    algo text, per_range integer, start_block bigint, end_block bigint,
    row_count bigint, checksum bytea)
LANGUAGE sql AS $$
    SELECT a, n, x.*
    FROM unnest(ARRAY['fnv32', 'fnv64', 'crc32c']) a,
         unnest(ARRAY[1, 7, 64, 1000000]) n,
         pg_table_block_checksums('test_parallel', n, a) x
$$;

SET pg_integrity_checksums.workers = 0;
CREATE TEMP TABLE test_parallel_rows_serial AS SELECT * FROM test_parallel_rows();
CREATE TEMP TABLE test_parallel_blocks_serial AS SELECT * FROM test_parallel_blocks();
SET pg_integrity_checksums.workers = 4;
CREATE TEMP TABLE test_parallel_rows_par AS SELECT * FROM test_parallel_rows();
CREATE TEMP TABLE test_parallel_blocks_par AS SELECT * FROM test_parallel_blocks();
RESET pg_integrity_checksums.workers;

SELECT (SELECT count(*) FROM test_parallel_rows_serial) AS serial_rows,
       (SELECT count(*) FROM test_parallel_rows_par) AS parallel_rows,
       (SELECT count(*) FROM (SELECT * FROM test_parallel_rows_serial
                              EXCEPT ALL
                              SELECT * FROM test_parallel_rows_par) d) AS only_serial,
       (SELECT count(*) FROM (SELECT * FROM test_parallel_rows_par
                              EXCEPT ALL
                              SELECT * FROM test_parallel_rows_serial) d) AS only_parallel;
SELECT count(*) AS range_rows,
       count(*) FILTER (WHERE s IS DISTINCT FROM p) AS differing,
       count(DISTINCT s.per_range) AS range_sizes
FROM test_parallel_blocks_serial s
FULL JOIN test_parallel_blocks_par p USING (algo, per_range, start_block);
DROP TABLE test_parallel_rows_serial, test_parallel_rows_par,
           test_parallel_blocks_serial, test_parallel_blocks_par;
DROP FUNCTION test_parallel_rows();
DROP FUNCTION test_parallel_blocks();
DROP TABLE test_parallel_part;

-- Test L: a database scan splits the blocks of a large table and of its
-- indexes between the workers instead of giving them to one participant.
-- The checksums are those of a serial scan.
CREATE TABLE test_parallel_large (id integer, data text) WITH (fillfactor = 10);
INSERT INTO test_parallel_large
    SELECT i, repeat('x', 700) || i FROM generate_series(1, 5000) i;
CREATE INDEX test_parallel_large_idx ON test_parallel_large (id);
SELECT pg_relation_size('test_parallel_large') >= 4096 * 8192 AS is_large;

CREATE FUNCTION test_parallel_database() RETURNS TABLE(
    kind text, algo text, rel regclass, checksum bytea, status text)
LANGUAGE sql AS $$
    SELECT 'logical', a, x.relid, x.checksum, x.status
    FROM unnest(ARRAY['fnv32', 'xxh3']) a,
         pg_database_logical_checksums(relations => ARRAY['test_parallel_large',
             'test_parallel_large_idx', 'test_parallel', 'idx_test_parallel_group']::regclass[],
             algorithm => a) x
    UNION ALL
    SELECT 'physical', a, x.relid, x.checksum, x.status
    FROM unnest(ARRAY['fnv32', 'xxh3']) a,
         pg_database_physical_checksums(relations => ARRAY['test_parallel_large',
             'test_parallel_large_idx', 'test_parallel', 'idx_test_parallel_group']::regclass[],
             algorithm => a) x
$$;
SET pg_integrity_checksums.workers = 0;
CREATE TEMP TABLE test_parallel_database_serial AS SELECT * FROM test_parallel_database();
SELECT pg_database_logical_checksum() AS logical, pg_database_physical_checksum() AS physical \gset serial_
SET pg_integrity_checksums.workers = 4;
CREATE TEMP TABLE test_parallel_database_par AS SELECT * FROM test_parallel_database();
SELECT pg_database_logical_checksum() = :serial_logical AS logical_equal,
       pg_database_physical_checksum() = :serial_physical AS physical_equal;
RESET pg_integrity_checksums.workers;
SELECT count(*) AS relations,
       count(*) FILTER (WHERE s.status = 'ok') AS ok,
       count(*) FILTER (WHERE s IS DISTINCT FROM p) AS differing
FROM test_parallel_database_serial s
FULL JOIN test_parallel_database_par p USING (kind, algo, rel);
DROP TABLE test_parallel_database_serial, test_parallel_database_par;
DROP FUNCTION test_parallel_database();
DROP TABLE test_parallel_large;

-- Temporary relations cannot be read by parallel workers: they are scanned
-- serially, whatever the worker setting.
CREATE TEMP TABLE test_parallel_temp AS
    SELECT i AS id, 'data_' || i AS data FROM generate_series(1, 5000) i;
CREATE INDEX test_parallel_temp_idx ON test_parallel_temp (id);
SET pg_integrity_checksums.workers = 2;
SELECT pg_table_physical_checksum('test_parallel_temp') IS NOT NULL AS temp_table_physical;
SELECT pg_table_logical_checksum('test_parallel_temp') IS NOT NULL AS temp_table_logical;
SELECT pg_index_physical_checksum('test_parallel_temp_idx') IS NOT NULL AS temp_index_physical;
SELECT pg_index_logical_checksum('test_parallel_temp_idx') IS NOT NULL AS temp_index_logical;
SELECT sum(row_count) AS temp_bucket_rows
FROM pg_table_bucket_checksums('test_parallel_temp', 8);
RESET pg_integrity_checksums.workers;
DROP TABLE test_parallel_temp;

-- A table with few heap blocks and large TOAST values is divided between the
-- participants block by block: every value must still be read once.
CREATE TABLE test_parallel_toast (id integer PRIMARY KEY, v text, pad char(500) DEFAULT 'x');
ALTER TABLE test_parallel_toast ALTER COLUMN v SET STORAGE EXTERNAL;
INSERT INTO test_parallel_toast SELECT i, repeat(md5(i::text), 1000) FROM generate_series(1, 200) i;
SELECT pg_relation_size('test_parallel_toast') / current_setting('block_size')::integer < 64 AS below_one_chunk,
       pg_table_size('test_parallel_toast') > 20 * pg_relation_size('test_parallel_toast') AS mostly_toast;
SET pg_integrity_checksums.workers = 0;
CREATE TEMP TABLE test_parallel_toast_serial AS
SELECT pg_table_logical_checksum('test_parallel_toast'::regclass, 'fnv64') AS table_sum,
       pg_table_columns_checksum('test_parallel_toast', '{id,v}') AS columns_sum,
       (SELECT string_agg(b::text, ',' ORDER BY b.bucket)
        FROM pg_table_bucket_checksums('test_parallel_toast', 8) b) AS buckets,
       (SELECT string_agg(b::text, ',' ORDER BY b.start_block)
        FROM pg_table_block_checksums('test_parallel_toast', 3) b) AS blocks;
SET pg_integrity_checksums.workers = 4;
SELECT pg_table_logical_checksum('test_parallel_toast'::regclass, 'fnv64') = table_sum AS table_equal,
       pg_table_columns_checksum('test_parallel_toast', '{id,v}') = columns_sum AS columns_equal,
       (SELECT string_agg(b::text, ',' ORDER BY b.bucket)
        FROM pg_table_bucket_checksums('test_parallel_toast', 8) b) = buckets AS buckets_equal,
       (SELECT string_agg(b::text, ',' ORDER BY b.start_block)
        FROM pg_table_block_checksums('test_parallel_toast', 3) b) = blocks AS blocks_equal
FROM test_parallel_toast_serial;
RESET pg_integrity_checksums.workers;
DROP TABLE test_parallel_toast_serial, test_parallel_toast;

-- Clean up
DROP INDEX idx_test_parallel_group;
DROP INDEX idx_test_parallel_data;
DROP TABLE test_parallel;
