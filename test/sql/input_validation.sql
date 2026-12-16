-- Block numbers, TIDs and relation kinds are validated before anything is
-- read (formerly tests C, D and E of safety).

-- Test C: pg_page_checksum validates the block number and never extends the
-- relation (a negative block number used to mean P_NEW).
CREATE TABLE test_safety_page (id integer PRIMARY KEY, v text);
INSERT INTO test_safety_page SELECT gs, 'v_' || gs FROM generate_series(1, 100) gs;

DO $$
DECLARE
    size_before bigint;
    size_after bigint;
    raised boolean;
BEGIN
    size_before := pg_relation_size('test_safety_page');

    raised := false;
    BEGIN
        PERFORM pg_page_checksum('test_safety_page'::regclass, -1);
    EXCEPTION WHEN OTHERS THEN
        raised := true;
    END;
    IF NOT raised THEN
        RAISE EXCEPTION 'negative block number did not fail';
    END IF;

    raised := false;
    BEGIN
        PERFORM pg_page_checksum('test_safety_page'::regclass, 1000000);
    EXCEPTION WHEN OTHERS THEN
        raised := true;
    END;
    IF NOT raised THEN
        RAISE EXCEPTION 'out-of-range block number did not fail';
    END IF;

    size_after := pg_relation_size('test_safety_page');
    IF size_before <> size_after THEN
        RAISE EXCEPTION 'pg_page_checksum changed the relation size';
    END IF;
END;
$$;

SELECT pg_page_checksum('test_safety_page'::regclass, 0) IS NOT NULL AS valid_page_checksum;

-- Test D: out-of-range TIDs are handled without reading out of bounds.
SELECT
    pg_cell_checksum('test_safety_page'::regclass, '(0,20000)'::tid, 1) IS NULL AS cell_bad_offset_null,
    pg_tuple_logical_checksum('test_safety_page'::regclass, '(0,20000)'::tid) IS NULL AS tuple_logical_bad_offset_null,
    pg_tuple_physical_checksum('test_safety_page'::regclass, '(0,20000)'::tid, false) IS NULL AS tuple_physical_bad_offset_null,
    pg_tuple_physical_checksum('test_safety_page'::regclass, '(1000000,1)'::tid, false) IS NULL AS tuple_physical_bad_block_null;

-- Test E: table/page/cell functions reject relations without heap storage.
CREATE VIEW test_safety_view AS SELECT * FROM test_safety_page;
CREATE SEQUENCE test_safety_seq;

DO $$
DECLARE
    rejected boolean;
BEGIN
    rejected := false;
    BEGIN
        PERFORM pg_table_physical_checksum('test_safety_view'::regclass, false);
    EXCEPTION WHEN wrong_object_type THEN
        rejected := true;
    END;
    IF NOT rejected THEN
        RAISE EXCEPTION 'table checksum accepted a view';
    END IF;

    rejected := false;
    BEGIN
        PERFORM pg_table_physical_checksum('test_safety_seq'::regclass, false);
    EXCEPTION WHEN wrong_object_type THEN
        rejected := true;
    END;
    IF NOT rejected THEN
        RAISE EXCEPTION 'table checksum accepted a sequence';
    END IF;

    rejected := false;
    BEGIN
        PERFORM pg_table_physical_checksum('test_safety_page_pkey'::regclass, false);
    EXCEPTION WHEN wrong_object_type THEN
        rejected := true;
    END;
    IF NOT rejected THEN
        RAISE EXCEPTION 'table checksum accepted an index';
    END IF;

    rejected := false;
    BEGIN
        PERFORM pg_page_checksum('test_safety_view'::regclass, 0);
    EXCEPTION WHEN wrong_object_type THEN
        rejected := true;
    END;
    IF NOT rejected THEN
        RAISE EXCEPTION 'page checksum accepted a view';
    END IF;

    rejected := false;
    BEGIN
        PERFORM pg_cell_checksum('test_safety_view'::regclass, '(0,1)'::tid, 1);
    EXCEPTION WHEN wrong_object_type THEN
        rejected := true;
    END;
    IF NOT rejected THEN
        RAISE EXCEPTION 'cell checksum accepted a view';
    END IF;
END;
$$;

-- Clean up.
DROP TABLE test_safety_page CASCADE;
DROP SEQUENCE test_safety_seq;
