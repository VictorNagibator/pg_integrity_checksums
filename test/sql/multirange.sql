-- Canonical encoding of multiranges (PostgreSQL 14 and later).
--
-- Multirange types do not exist before PostgreSQL 14, so the checks run
-- through dynamic SQL and report true there: the expected output is the same
-- on every supported release.

CREATE FUNCTION test_multirange_checks()
RETURNS TABLE (check_name text, ok boolean)
LANGUAGE plpgsql AS $$
DECLARE
    has_multirange boolean := current_setting('server_version_num')::int >= 140000;
    result boolean;
BEGIN
    IF has_multirange THEN
        EXECUTE 'CREATE TABLE test_mr (v int4multirange)';
        EXECUTE $q$INSERT INTO test_mr VALUES
            ('{[1,3),[5,9)}'), ('{}'), (NULL), ('{[-10,-2)}')$q$;
        EXECUTE 'CREATE TABLE test_mr_num_a (v nummultirange)';
        EXECUTE 'CREATE TABLE test_mr_num_b (v nummultirange)';
        EXECUTE $q$INSERT INTO test_mr_num_a VALUES ('{[1.0,2.00)}')$q$;
        EXECUTE $q$INSERT INTO test_mr_num_b VALUES ('{[1.00,2.0)}')$q$;
        EXECUTE 'CREATE TABLE test_mr_range (v int4range)';
        EXECUTE $q$INSERT INTO test_mr_range VALUES ('[1,3)')$q$;
        EXECUTE 'CREATE TABLE test_mr_single (v int4multirange)';
        EXECUTE $q$INSERT INTO test_mr_single VALUES ('{[1,3)}')$q$;
    END IF;

    -- Stored baselines depend on these values: they must never change.
    check_name := 'pinned fnv32';
    IF has_multirange THEN
        EXECUTE $q$SELECT pg_table_logical_checksum('test_mr'::regclass) = 3364832207$q$
            INTO result;
    END IF;
    ok := coalesce(result, true);
    RETURN NEXT;

    check_name := 'pinned fnv64';
    IF has_multirange THEN
        EXECUTE $q$SELECT pg_table_logical_checksum('test_mr'::regclass, 'fnv64') =
                         '\x16d167c333916d71'::bytea$q$
            INTO result;
    END IF;
    ok := coalesce(result, true);
    RETURN NEXT;

    check_name := 'pinned xxh3';
    IF has_multirange THEN
        EXECUTE $q$SELECT pg_table_logical_checksum('test_mr'::regclass, 'xxh3') =
                         '\x18749de3d228b4b4'::bytea$q$
            INTO result;
    END IF;
    ok := coalesce(result, true);
    RETURN NEXT;

    -- Range bounds are canonicalized like any numeric value.
    check_name := 'numeric scale canonical';
    IF has_multirange THEN
        EXECUTE $q$SELECT pg_table_logical_checksum('test_mr_num_a'::regclass) =
                         pg_table_logical_checksum('test_mr_num_b'::regclass)$q$
            INTO result;
    END IF;
    ok := coalesce(result, true);
    RETURN NEXT;

    -- A one-range multirange is a different type from the range itself.
    check_name := 'multirange differs from range';
    IF has_multirange THEN
        EXECUTE $q$SELECT pg_table_logical_checksum('test_mr_single'::regclass) <>
                         pg_table_logical_checksum('test_mr_range'::regclass)$q$
            INTO result;
    END IF;
    ok := coalesce(result, true);
    RETURN NEXT;
END;
$$;

SELECT * FROM test_multirange_checks();
