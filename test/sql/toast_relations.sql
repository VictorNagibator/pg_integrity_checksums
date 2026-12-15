-- TOAST relations: raw pages for physical checksums, NULL for logical ones
-- (formerly test G of safety).

-- Test G: TOAST relations are checksummed as raw pages for physical checksums
-- and return NULL for logical checksums.
CREATE TABLE test_safety_toast (id integer PRIMARY KEY, v text);
INSERT INTO test_safety_toast
SELECT gs, repeat(md5(gs::text), 1000) FROM generate_series(1, 30) gs;

SELECT
    pg_table_physical_checksum(c.reltoastrelid::regclass, false) IS NOT NULL AS toast_physical,
    pg_table_logical_checksum(c.reltoastrelid::regclass) IS NULL AS toast_logical_null
FROM pg_class c
WHERE c.oid = 'test_safety_toast'::regclass;

SELECT
    pg_database_physical_checksum(false, true) IS NOT NULL AS include_toast_physical,
    pg_database_logical_checksum(false, true) IS NOT NULL AS include_indexes_logical;

-- Clean up.
DROP TABLE test_safety_toast;
