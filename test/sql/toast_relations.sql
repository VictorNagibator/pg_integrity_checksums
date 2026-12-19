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

-- include_toast follows include_system: the TOAST relations of the catalogs,
-- which ANALYZE and DDL change, are not part of the user data.
SELECT bool_and(c.relnamespace NOT IN ('pg_catalog'::regnamespace, 'information_schema'::regnamespace))
           AS user_toast_only,
       bool_or(c.oid = 'test_safety_toast'::regclass) AS own_toast_included,
       count(*) FILTER (WHERE c.oid = 'test_safety_toast'::regclass) AS toast_and_index
FROM pg_database_physical_checksums(false, true) p
LEFT JOIN pg_index i ON i.indexrelid = p.relid
JOIN pg_class c ON c.reltoastrelid = coalesce(i.indrelid, p.relid);
SELECT count(*) > 10 AS system_toast_included
FROM pg_database_physical_checksums(true, true) p
JOIN pg_class c ON c.reltoastrelid = p.relid
WHERE c.relnamespace = 'pg_catalog'::regnamespace;

-- Clean up.
DROP TABLE test_safety_toast;
