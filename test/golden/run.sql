-- test/golden/run.sql - every checksum of the golden schema, one per line
--
-- Prints "case<TAB>value".  Set-returning functions and per-cell or per-tuple
-- functions give one line per relation: the row count and an md5 of the rows.
-- A case that fails prints "ERROR <sqlstate>".
--
-- Left out: include_system = true (catalog contents differ between runs) and
-- pg_integrity_checksums_progress() (no checksums).

\set ON_ERROR_STOP on
\pset format unaligned
\pset tuples_only on
\pset fieldsep '\t'
SET client_min_messages = warning;
SET timezone = 'UTC';
SET search_path = public;

CREATE FUNCTION pg_temp.run_case(query text) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
    r text;
BEGIN
    EXECUTE query INTO r;
    RETURN coalesce(r, 'NULL');
EXCEPTION WHEN OTHERS THEN
    RETURN 'ERROR ' || SQLSTATE;
END
$$;

-- The query that folds the rows of a query into one value.
CREATE FUNCTION pg_temp.rows_of(query text) RETURNS text LANGUAGE sql AS $$
    SELECT 'SELECT count(*) || '' rows '' || coalesce(md5(string_agg(x::text, chr(10) '
           || 'ORDER BY x::text COLLATE "C")), ''-'') FROM (' || query || ') AS x'
$$;

CREATE TEMP TABLE algorithms AS
SELECT unnest(ARRAY['fnv32', 'fnv64', 'crc32c', 'xxh3']) AS algo;

CREATE TEMP TABLE relations AS
SELECT c.oid::regclass::text AS name, c.relkind, c.relpages < 100 AS small
FROM pg_class AS c
WHERE c.relnamespace = 'golden'::regnamespace AND c.relkind IN ('r', 'm', 'p', 'i', 'I', 'S');

CREATE TEMP TABLE cases (name text, query text);

-- Functions of one relation.  %1$L is its name as a literal, %1$s the name,
-- %2$L the algorithm.  Kinds are pg_class.relkind values; "small" cases call
-- a function for every row.
INSERT INTO cases
SELECT format('%s %s %s', f.name, r.name, a.algo), format(f.query, r.name, a.algo)
FROM (VALUES
    ('rmp', false, 'table_logical', 'SELECT pg_table_logical_checksum(%1$L, %2$L)'),
    ('rmp', false, 'table_physical', 'SELECT pg_table_physical_checksum(%1$L, false, %2$L)'),
    ('rmp', false, 'table_physical_header', 'SELECT pg_table_physical_checksum(%1$L, true, %2$L)'),
    ('iI', false, 'index_logical', 'SELECT pg_index_logical_checksum(%1$L, %2$L)'),
    ('iI', false, 'index_physical', 'SELECT pg_index_physical_checksum(%1$L, %2$L)'),
    ('S', false, 'sequence_logical', 'SELECT pg_sequence_logical_checksum(%1$L, %2$L)'),
    ('rmp', false, 'buckets_by_row',
        pg_temp.rows_of('SELECT * FROM pg_table_bucket_checksums(%1$L, 16, ''{}'', %2$L)')),
    ('rmp', false, 'rows_by_row',
        pg_temp.rows_of('SELECT * FROM pg_table_row_checksums(%1$L, 1, NULL, ''{}'', %2$L)')),
    ('rm', false, 'blocks',
        pg_temp.rows_of('SELECT * FROM pg_table_block_checksums(%1$L, 16, %2$L)')),
    ('rm', true, 'tuple_logical',
        pg_temp.rows_of('SELECT ctid, pg_tuple_logical_checksum(%1$L, ctid, %2$L) FROM %1$s')),
    ('rm', true, 'tuple_physical',
        pg_temp.rows_of('SELECT ctid, pg_tuple_physical_checksum(%1$L, ctid, false, %2$L) FROM %1$s')),
    ('rm', true, 'tuple_physical_header',
        pg_temp.rows_of('SELECT ctid, pg_tuple_physical_checksum(%1$L, ctid, true, %2$L) FROM %1$s')),
    ('rm', true, 'cell',
        pg_temp.rows_of('SELECT t.ctid, a.attnum, pg_cell_checksum(%1$L, t.ctid, a.attnum::integer, %2$L) '
                        'FROM %1$s AS t, pg_attribute AS a '
                        'WHERE a.attrelid = %1$L::regclass AND a.attnum > 0 AND NOT a.attisdropped'))
) AS f(kinds, small_only, name, query)
JOIN relations AS r ON strpos(f.kinds, r.relkind::text) > 0 AND (r.small OR NOT f.small_only)
CROSS JOIN algorithms AS a;

-- The same functions without an algorithm (integer or bigint results).
INSERT INTO cases
SELECT format('%s %s', f.name, r.name), format(f.query, r.name)
FROM (VALUES
    ('rmp', false, 'table_logical', 'SELECT pg_table_logical_checksum(%1$L)'),
    ('rmp', false, 'table_physical', 'SELECT pg_table_physical_checksum(%1$L)'),
    ('rmp', false, 'table_physical_header', 'SELECT pg_table_physical_checksum(%1$L, true)'),
    ('iI', false, 'index_logical', 'SELECT pg_index_logical_checksum(%1$L)'),
    ('iI', false, 'index_physical', 'SELECT pg_index_physical_checksum(%1$L)'),
    ('S', false, 'sequence_logical', 'SELECT pg_sequence_logical_checksum(%1$L)'),
    ('rm', true, 'tuple_logical',
        pg_temp.rows_of('SELECT ctid, pg_tuple_logical_checksum(%1$L, ctid) FROM %1$s')),
    ('rm', true, 'tuple_physical',
        pg_temp.rows_of('SELECT ctid, pg_tuple_physical_checksum(%1$L, ctid) FROM %1$s')),
    ('rm', true, 'tuple_physical_header',
        pg_temp.rows_of('SELECT ctid, pg_tuple_physical_checksum(%1$L, ctid, true) FROM %1$s')),
    ('rm', true, 'cell',
        pg_temp.rows_of('SELECT t.ctid, a.attnum, pg_cell_checksum(%1$L, t.ctid, a.attnum::integer) '
                        'FROM %1$s AS t, pg_attribute AS a '
                        'WHERE a.attrelid = %1$L::regclass AND a.attnum > 0 AND NOT a.attisdropped'))
) AS f(kinds, small_only, name, query)
JOIN relations AS r ON strpos(f.kinds, r.relkind::text) > 0 AND (r.small OR NOT f.small_only);

-- Rows found by the primary key, and by named key columns.
INSERT INTO cases
SELECT format('%s %s %s', f.name, r.name, a.algo), format(f.query, r.name, a.algo, r.key)
FROM (VALUES
    ('buckets_by_key', pg_temp.rows_of('SELECT * FROM pg_table_bucket_checksums(%1$L, 16, %3$L, %2$L)')),
    ('rows_by_key', pg_temp.rows_of('SELECT * FROM pg_table_row_checksums(%1$L, 4, ARRAY[0, 2], %3$L, %2$L)'))
) AS f(name, query)
CROSS JOIN (VALUES
    ('golden.big', NULL), ('golden.modified', NULL), ('golden."Quoted ""name"""', NULL),
    ('golden.parted', '{region,id}'), ('golden.numbers', '{i4,n}')
) AS r(name, key)
CROSS JOIN algorithms AS a;

-- Whole database.
INSERT INTO cases
SELECT format('%s %s %s %s', f.name, a.algo, x.x, y.y), format(f.query, a.algo, x.x, y.y)
FROM (VALUES
    ('database_logical (algo, indexes, sequences)',
        'SELECT pg_database_logical_checksum(false, %2$L, %1$L, include_sequences => %3$L)'),
    ('database_logical_list (algo, indexes, sequences)',
        pg_temp.rows_of('SELECT * FROM pg_database_logical_checksums(false, %2$L, NULL, %1$L, %3$L)'))
) AS f(name, query)
CROSS JOIN algorithms AS a
CROSS JOIN (VALUES (false), (true)) AS x(x)
CROSS JOIN (VALUES (false), (true)) AS y(y);

INSERT INTO cases
SELECT format('%s %s %s', f.name, a.algo, x.x), format(f.query, a.algo, x.x)
FROM (VALUES
    ('database_physical (algo, toast)', 'SELECT pg_database_physical_checksum(false, %2$L, %1$L)'),
    ('database_physical_list (algo, toast)',
        pg_temp.rows_of('SELECT * FROM pg_database_physical_checksums(false, %2$L, NULL, %1$L)'))
) AS f(name, query)
CROSS JOIN algorithms AS a
CROSS JOIN (VALUES (false), (true)) AS x(x);

INSERT INTO cases VALUES
    ('database_logical', 'SELECT pg_database_logical_checksum()'),
    ('database_physical', 'SELECT pg_database_physical_checksum()');

-- Pages, and data that is in no table.
INSERT INTO cases VALUES
    ('page_checksum', pg_temp.rows_of('SELECT b, pg_page_checksum(''golden.big'', b) FROM generate_series(0, 20) AS b')),
    ('page_status', pg_temp.rows_of('SELECT * FROM pg_relation_page_checksum_status(''golden.big'', NULL, true)'));

INSERT INTO cases
SELECT format('%s %s bytes, seed %s, %s', f.name, d.len, s.seed, a.algo), format(f.query, d.len, s.seed, a.algo)
FROM (VALUES
    ('data', 'SELECT pg_data_checksum(convert_to(repeat(''x'', %1$s), ''UTF8''), %2$s::bigint, %3$L)'),
    ('text', 'SELECT pg_text_checksum(repeat(''x'', %1$s), %2$s::bigint, %3$L)')
) AS f(name, query)
CROSS JOIN (VALUES (0), (1), (8), (17), (200), (5000)) AS d(len)
CROSS JOIN (VALUES (0), (12345)) AS s(seed)
CROSS JOIN algorithms AS a;

INSERT INTO cases VALUES
    ('data', 'SELECT pg_data_checksum(''\x00ff'', 7)'),
    ('text', 'SELECT pg_text_checksum(''text'', 7)');

-- Serial and parallel scans are separate code.
SET pg_integrity_checksums.workers = 0;
SELECT 'serial ' || name, pg_temp.run_case(query) FROM cases ORDER BY name COLLATE "C";
SET pg_integrity_checksums.workers = 4;
SELECT 'parallel ' || name, pg_temp.run_case(query) FROM cases ORDER BY name COLLATE "C";
