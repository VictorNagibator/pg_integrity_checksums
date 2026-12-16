-- SELECT privileges and row-level security are enforced, also for roles
-- granted EXECUTE on the database functions (formerly test F of safety).

-- Test F: SELECT privileges are enforced and RLS is rejected.
CREATE TABLE test_safety_allowed (id integer PRIMARY KEY, v text);
INSERT INTO test_safety_allowed SELECT gs, 'v_' || gs FROM generate_series(1, 100) gs;
CREATE INDEX test_safety_allowed_v ON test_safety_allowed (v);

CREATE TABLE test_safety_secret (id integer PRIMARY KEY, v text);
INSERT INTO test_safety_secret VALUES (1, 'secret');

CREATE TABLE test_safety_rls (id integer PRIMARY KEY, owner_name name, v text);
INSERT INTO test_safety_rls VALUES (1, 'checksum_test_role', 'visible'),
                                   (2, 'someone_else', 'hidden');

CREATE ROLE checksum_test_role LOGIN;
GRANT SELECT ON test_safety_allowed TO checksum_test_role;
GRANT SELECT ON test_safety_rls TO checksum_test_role;
REVOKE ALL ON test_safety_secret FROM PUBLIC;

ALTER TABLE test_safety_rls ENABLE ROW LEVEL SECURITY;
CREATE POLICY test_safety_rls_policy ON test_safety_rls
    FOR SELECT USING (owner_name = current_user);

SET ROLE checksum_test_role;

SELECT
    pg_table_physical_checksum('test_safety_allowed'::regclass, false) IS NOT NULL AS allowed_table,
    pg_index_physical_checksum('test_safety_allowed_v'::regclass) IS NOT NULL AS allowed_index,
    pg_page_checksum('test_safety_allowed'::regclass, 0) IS NOT NULL AS allowed_page;

DO $$
DECLARE
    denied boolean;
BEGIN
    denied := false;
    BEGIN
        PERFORM pg_table_physical_checksum('test_safety_secret'::regclass, false);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'table checksum ignored SELECT privileges';
    END IF;

    denied := false;
    BEGIN
        PERFORM pg_cell_checksum('test_safety_secret'::regclass, '(0,1)'::tid, 2);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'cell checksum ignored SELECT privileges';
    END IF;

    denied := false;
    BEGIN
        PERFORM pg_index_physical_checksum('test_safety_secret_pkey'::regclass);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'index checksum ignored SELECT privileges';
    END IF;

    denied := false;
    BEGIN
        PERFORM pg_cell_checksum('test_safety_rls'::regclass, '(0,1)'::tid, 3);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'cell checksum ignored row-level security';
    END IF;
END;
$$;

RESET ROLE;

-- EXECUTE on the database functions is not enough to read relations the
-- role has no SELECT on (test_safety_secret); see also the grant test.
GRANT EXECUTE ON FUNCTION pg_database_physical_checksum(boolean, boolean) TO checksum_test_role;
GRANT EXECUTE ON FUNCTION pg_database_logical_checksum(boolean, boolean, boolean) TO checksum_test_role;

SET ROLE checksum_test_role;

DO $$
DECLARE
    denied boolean;
BEGIN
    denied := false;
    BEGIN
        PERFORM pg_database_physical_checksum(false, false);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'database physical checksum did not require SELECT';
    END IF;

    denied := false;
    BEGIN
        PERFORM pg_database_logical_checksum(false, false);
    EXCEPTION WHEN insufficient_privilege THEN
        denied := true;
    END;
    IF NOT denied THEN
        RAISE EXCEPTION 'database logical checksum did not require SELECT';
    END IF;
END;
$$;

RESET ROLE;

-- Clean up.
DROP TABLE test_safety_allowed;
DROP TABLE test_safety_secret;
DROP TABLE test_safety_rls;
DROP OWNED BY checksum_test_role;
DROP ROLE checksum_test_role;
