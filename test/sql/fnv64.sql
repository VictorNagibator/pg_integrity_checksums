-- Generic checksum API and FNV-1a 64-bit primitives.

SELECT encode(pg_data_checksum('hello'::bytea, 0, 'fnv32'), 'hex') = '4f9f2cab' AS fnv32_ok;

SELECT encode(pg_data_checksum('hello'::bytea, 0, 'fnv64'), 'hex') = 'a430d84680aabd0b' AS fnv64_ok;

SELECT pg_checksum_bigint(pg_data_checksum('hello'::bytea, 0, 'fnv64')) = -6615550055289275125 AS bigint_ok;

SELECT pg_checksum_bigint(pg_data_checksum('hello'::bytea, 0, 'fnv32')) = pg_data_checksum('hello'::bytea, 0) AS legacy_ok;

SELECT length(pg_data_checksum('hello'::bytea, 0, 'fnv32')) = 4 AND length(pg_data_checksum('hello'::bytea, 0, 'fnv64')) = 8 AS lengths_ok;

SELECT encode(pg_text_checksum('hello', 0, 'fnv64'), 'hex') = encode(pg_data_checksum('hello'::bytea, 0, 'fnv64'), 'hex') AS text_ok;

-- Logical table/index digests are selectable and stay compatible with the
-- legacy 32-bit wrappers.
CREATE TABLE fnv64_a (id integer PRIMARY KEY, value text);
INSERT INTO fnv64_a SELECT i, 'v' || i FROM generate_series(1, 20) i;
CREATE TABLE fnv64_b (id integer PRIMARY KEY, value text);
INSERT INTO fnv64_b SELECT i, 'v' || i FROM generate_series(20, 1, -1) i;

SELECT length(pg_table_logical_checksum('fnv64_a'::regclass, 'fnv64')) = 8 AS table64_len;
SELECT pg_table_logical_checksum('fnv64_a'::regclass, 'fnv64') = pg_table_logical_checksum('fnv64_b'::regclass, 'fnv64') AS table64_order_ok;
SELECT length(pg_index_logical_checksum('fnv64_a_pkey'::regclass, 'fnv64')) = 8 AS index64_len;
SELECT length(pg_table_physical_checksum('fnv64_a'::regclass, false, 'fnv64')) = 8 AS table_physical64_len;
SELECT pg_checksum_bigint(pg_table_physical_checksum('fnv64_a'::regclass, false, 'fnv32')) = pg_table_physical_checksum('fnv64_a'::regclass, false) AS table_physical32_legacy_ok;
SELECT length(pg_index_physical_checksum('fnv64_a_pkey'::regclass, 'fnv64')) = 8 AS index_physical64_len;
SELECT pg_checksum_bigint(pg_index_physical_checksum('fnv64_a_pkey'::regclass, 'fnv32')) = pg_index_physical_checksum('fnv64_a_pkey'::regclass) AS index_physical32_legacy_ok;
SELECT length(pg_database_physical_checksum(false, false, 'fnv64')) = 8 AS database_physical64_len;
SELECT pg_checksum_bigint(pg_database_physical_checksum(false, false, 'fnv32')) = pg_database_physical_checksum(false, false) AS database_physical32_legacy_ok;
SELECT pg_index_logical_checksum('fnv64_a_pkey'::regclass, 'fnv64') = pg_index_logical_checksum('fnv64_b_pkey'::regclass, 'fnv64') AS index64_order_ok;
SELECT pg_checksum_bigint(pg_table_logical_checksum('fnv64_a'::regclass, 'fnv32')) = pg_table_logical_checksum('fnv64_a'::regclass) AS table32_legacy_ok;
SELECT pg_checksum_bigint(pg_index_logical_checksum('fnv64_a_pkey'::regclass, 'fnv32')) = pg_index_logical_checksum('fnv64_a_pkey'::regclass) AS index32_legacy_ok;

-- Parallel and serial 64-bit paths must agree.
SET pg_integrity_checksums.workers = 0;
SELECT pg_table_physical_checksum('fnv64_a'::regclass, false, 'fnv64') AS tp64_serial,
       pg_table_logical_checksum('fnv64_a'::regclass, 'fnv64') AS tl64_serial,
       pg_index_physical_checksum('fnv64_a_pkey'::regclass, 'fnv64') AS ip64_serial,
       pg_index_logical_checksum('fnv64_a_pkey'::regclass, 'fnv64') AS il64_serial \gset
SET pg_integrity_checksums.workers = 2;
SELECT pg_table_physical_checksum('fnv64_a'::regclass, false, 'fnv64') = :'tp64_serial'::bytea AS table_physical_parallel64,
       pg_table_logical_checksum('fnv64_a'::regclass, 'fnv64') = :'tl64_serial'::bytea AS table_logical_parallel64,
       pg_index_physical_checksum('fnv64_a_pkey'::regclass, 'fnv64') = :'ip64_serial'::bytea AS index_physical_parallel64,
       pg_index_logical_checksum('fnv64_a_pkey'::regclass, 'fnv64') = :'il64_serial'::bytea AS index_logical_parallel64;
SET pg_integrity_checksums.workers = 0;
SELECT pg_database_physical_checksum(false, false, 'fnv64') AS dp64_serial,
       pg_database_logical_checksum(false, true, 'fnv64') AS dl64_serial \gset
SET pg_integrity_checksums.workers = 2;
SELECT pg_database_physical_checksum(false, false, 'fnv64') = :'dp64_serial'::bytea AS database_physical_parallel64,
       pg_database_logical_checksum(false, true, 'fnv64') = :'dl64_serial'::bytea AS database_logical_parallel64;
SET pg_integrity_checksums.workers = 0;
SET pg_integrity_checksums.workers = 0;
SELECT length(pg_cell_checksum('fnv64_a'::regclass, '(0,1)', 2, 'fnv64')) = 8 AS cell64_len;
SELECT pg_checksum_bigint(pg_cell_checksum('fnv64_a'::regclass, '(0,1)', 2, 'fnv32')) = pg_cell_checksum('fnv64_a'::regclass, '(0,1)', 2) AS cell32_legacy_ok;
SELECT length(pg_tuple_logical_checksum('fnv64_a'::regclass, '(0,1)', 'fnv64')) = 8 AS tuple64_len;
SELECT length(pg_tuple_physical_checksum('fnv64_a'::regclass, '(0,1)', false, 'fnv64')) = 8 AS tuple_physical64_len;
SELECT pg_checksum_bigint(pg_tuple_physical_checksum('fnv64_a'::regclass, '(0,1)', false, 'fnv32')) = pg_tuple_physical_checksum('fnv64_a'::regclass, '(0,1)', false) AS tuple_physical32_legacy_ok;
SELECT pg_checksum_bigint(pg_tuple_logical_checksum('fnv64_a'::regclass, '(0,1)', 'fnv32')) = pg_tuple_logical_checksum('fnv64_a'::regclass, '(0,1)') AS tuple32_legacy_ok;
SELECT length(pg_database_logical_checksum(false, true, 'fnv64')) = 8 AS database64_len;
SELECT pg_checksum_bigint(pg_database_logical_checksum(false, true, 'fnv32'), true) = pg_database_logical_checksum(false, true) AS database32_legacy_ok;
DROP TABLE fnv64_a, fnv64_b;

-- Additional FNV-1a 64-bit coverage: vectors, empty input, unsigned
-- conversion, NULLs, partition-independent logical checksums, TOAST and
-- parallel execution.

SELECT encode(pg_data_checksum(''::bytea, 0, 'fnv32'), 'hex') = '811c9dc5' AS empty_fnv32;
SELECT encode(pg_data_checksum(''::bytea, 0, 'fnv64'), 'hex') = 'cbf29ce484222325' AS empty_fnv64;
SELECT encode(pg_data_checksum('a'::bytea, 0, 'fnv32'), 'hex') = 'e40c292c' AS a_fnv32;
SELECT encode(pg_data_checksum('a'::bytea, 0, 'fnv64'), 'hex') = 'af63dc4c8601ec8c' AS a_fnv64;
SELECT pg_data_checksum('hello'::bytea, 0, 'fnv32') <> pg_data_checksum('hello'::bytea, 0, 'fnv64') AS algorithms_differ;
SELECT pg_data_checksum('hello'::bytea, 1, 'fnv64') <> pg_data_checksum('hello'::bytea, 0, 'fnv64') AS seed_changes_fnv64;
SELECT pg_data_checksum(NULL::bytea, 0, 'fnv64') IS NULL AS data_null;
SELECT pg_text_checksum(NULL::text, 0, 'fnv64') IS NULL AS text_null;

-- A 32-bit digest with the high bit set is signed by default and unsigned
-- when requested explicitly.
SELECT pg_checksum_bigint(pg_data_checksum(''::bytea, 0, 'fnv32')) = -2128831035 AS fnv32_signed;
SELECT pg_checksum_bigint(pg_data_checksum(''::bytea, 0, 'fnv32'), true) = 2166136261 AS fnv32_unsigned;

-- Cell/tuple NULL and invalid-TID behavior.
CREATE TABLE fnv64_nulls (a integer, b integer);
INSERT INTO fnv64_nulls VALUES (1, NULL);
SELECT length(pg_cell_checksum('fnv64_nulls'::regclass, '(0,1)', 2, 'fnv64')) = 8 AS cell_null_digest;
SELECT length(pg_tuple_logical_checksum('fnv64_nulls'::regclass, '(0,1)', 'fnv64')) = 8 AS tuple_with_null64;
SELECT pg_cell_checksum('fnv64_nulls'::regclass, '(0,1)', 9, 'fnv64') IS NULL AS cell_bad_attnum;
-- A NULL has the 64-bit marker in 64-bit logical hashes, at the top level
-- and nested (before 2.10.0 the top level used the 32-bit one).
INSERT INTO fnv64_nulls VALUES (NULL, 2);
CREATE TABLE fnv64_nested_nulls (a integer[]);
INSERT INTO fnv64_nested_nulls VALUES (ARRAY[1, NULL]), (NULL);
SELECT a AS algo,
       encode(pg_table_logical_checksum('fnv64_nulls'::regclass, a), 'hex') AS table_with_nulls,
       encode(pg_cell_checksum('fnv64_nulls'::regclass, '(0,1)', 2, a), 'hex') AS cell_null,
       encode(pg_table_logical_checksum('fnv64_nested_nulls'::regclass, a), 'hex') AS nested_nulls
FROM unnest(ARRAY['fnv64', 'xxh3']) AS a;
DROP TABLE fnv64_nested_nulls;
SELECT pg_tuple_logical_checksum('fnv64_nulls'::regclass, '(1000000,1)', 'fnv64') IS NULL AS tuple_bad_tid;

-- Empty tables still have a defined 64-bit digest.
CREATE TABLE fnv64_empty (a integer);
SELECT length(pg_table_logical_checksum('fnv64_empty'::regclass, 'fnv64')) = 8 AS empty_table_logical64;
SELECT length(pg_table_physical_checksum('fnv64_empty'::regclass, false, 'fnv64')) = 8 AS empty_table_physical64;

-- Logical table checksums describe rows, not the partitioning layout.
CREATE TABLE fnv64_plain (id integer, v text);
CREATE TABLE fnv64_part (id integer, v text) PARTITION BY RANGE (id);
CREATE TABLE fnv64_part_1 PARTITION OF fnv64_part FOR VALUES FROM (0) TO (100);
CREATE TABLE fnv64_part_2 PARTITION OF fnv64_part FOR VALUES FROM (100) TO (200);
INSERT INTO fnv64_plain SELECT i, 'p' || i FROM generate_series(1, 199) i;
INSERT INTO fnv64_part SELECT i, 'p' || i FROM generate_series(199, 1, -1) i;
SELECT pg_table_logical_checksum('fnv64_plain'::regclass, 'fnv64') =
       pg_table_logical_checksum('fnv64_part'::regclass, 'fnv64') AS partition_logical64_ok;

-- TOAST data is covered through the owning table.
CREATE TABLE fnv64_toast (id integer, body text);
INSERT INTO fnv64_toast VALUES (1, repeat('x', 100000));
SELECT length(pg_table_logical_checksum('fnv64_toast'::regclass, 'fnv64')) = 8 AS toast_logical64;
SELECT length(pg_table_physical_checksum('fnv64_toast'::regclass, false, 'fnv64')) = 8 AS toast_physical64;
-- The TOAST relation itself is checksummed page by page, in both widths.
SELECT reltoastrelid::regclass AS fnv64_toast_rel FROM pg_class WHERE oid = 'fnv64_toast'::regclass \gset
SELECT length(pg_table_physical_checksum(:'fnv64_toast_rel'::regclass, false, 'fnv64')) = 8 AS toast_rel_physical64,
       pg_table_physical_checksum(:'fnv64_toast_rel'::regclass, false, 'fnv64') =
       pg_table_physical_checksum(:'fnv64_toast_rel'::regclass, false, 'fnv64') AS toast_rel_physical64_stable,
       pg_table_physical_checksum(:'fnv64_toast_rel'::regclass, false, 'fnv64') <>
       pg_table_physical_checksum(:'fnv64_toast_rel'::regclass, false, 'fnv32') AS toast_rel_physical64_differs;

-- A partitioned index aggregates its leaf indexes, in both widths.
CREATE INDEX fnv64_part_idx ON fnv64_part (id);
SELECT length(pg_index_physical_checksum('fnv64_part_idx'::regclass, 'fnv64')) = 8 AS part_index_physical64,
       length(pg_index_physical_checksum('fnv64_part_idx'::regclass, 'fnv32')) = 4 AS part_index_physical32,
       pg_index_physical_checksum('fnv64_part_idx'::regclass, 'fnv64') =
       pg_index_physical_checksum('fnv64_part_idx'::regclass, 'fnv64') AS part_index_physical64_stable;

-- A multi-block relation exercises more than one parallel chunk.
CREATE TABLE fnv64_big AS
SELECT i AS id, repeat('x', 200) AS body FROM generate_series(1, 20000) i;
CREATE INDEX fnv64_big_idx ON fnv64_big (id);

SET pg_integrity_checksums.workers = 0;
SELECT pg_table_physical_checksum('fnv64_big'::regclass, false, 'fnv64') AS tp64_big_serial,
       pg_table_logical_checksum('fnv64_big'::regclass, 'fnv64') AS tl64_big_serial,
       pg_index_physical_checksum('fnv64_big_idx'::regclass, 'fnv64') AS ip64_big_serial,
       pg_index_logical_checksum('fnv64_big_idx'::regclass, 'fnv64') AS il64_big_serial,
       pg_database_physical_checksum(false, false, 'fnv64') AS dp64_big_serial,
       pg_database_logical_checksum(false, true, 'fnv64') AS dl64_big_serial \gset
SET pg_integrity_checksums.workers = 2;
SELECT pg_table_physical_checksum('fnv64_big'::regclass, false, 'fnv64') = :'tp64_big_serial'::bytea AS table_physical_parallel64,
       pg_table_logical_checksum('fnv64_big'::regclass, 'fnv64') = :'tl64_big_serial'::bytea AS table_logical_parallel64,
       pg_index_physical_checksum('fnv64_big_idx'::regclass, 'fnv64') = :'ip64_big_serial'::bytea AS index_physical_parallel64,
       pg_index_logical_checksum('fnv64_big_idx'::regclass, 'fnv64') = :'il64_big_serial'::bytea AS index_logical_parallel64,
       pg_database_physical_checksum(false, false, 'fnv64') = :'dp64_big_serial'::bytea AS database_physical_parallel64,
       pg_database_logical_checksum(false, true, 'fnv64') = :'dl64_big_serial'::bytea AS database_logical_parallel64;
SET pg_integrity_checksums.workers = 0;

DROP TABLE fnv64_big, fnv64_toast, fnv64_plain, fnv64_part, fnv64_empty, fnv64_nulls;
