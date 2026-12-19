-- Database checksums for a role that is not a superuser (2.10.0).
--
-- EXECUTE on the database functions is revoked from PUBLIC.  A role that is
-- granted it needs SELECT on every relation scanned: on the table for its
-- indexes, on the owning table for a TOAST relation, on the sequence for a
-- sequence; and row-level security must not apply to it.

CREATE ROLE regress_grant_user;
CREATE SCHEMA grant_s;
CREATE TABLE grant_s.t (id integer PRIMARY KEY, v text);
INSERT INTO grant_s.t
SELECT g, repeat(md5(g::text), 300) FROM generate_series(1, 20) g;
CREATE INDEX grant_t_v_idx ON grant_s.t (left(v, 8));
CREATE SEQUENCE grant_s.seq;
CREATE TABLE grant_s.secret (id integer);
INSERT INTO grant_s.secret VALUES (1);
CREATE TABLE grant_s.rls (id integer);
ALTER TABLE grant_s.rls ENABLE ROW LEVEL SECURITY;

GRANT USAGE ON SCHEMA grant_s TO regress_grant_user;
GRANT SELECT ON grant_s.t, grant_s.seq, grant_s.rls TO regress_grant_user;
GRANT EXECUTE ON FUNCTION
    pg_database_logical_checksums(boolean, boolean, regclass[], text, boolean),
    pg_database_physical_checksums(boolean, boolean, regclass[], text),
    pg_database_logical_checksum(boolean, boolean, boolean),
    pg_database_logical_checksum(boolean, boolean, text, boolean),
    pg_database_physical_checksum(boolean, boolean),
    pg_database_physical_checksum(boolean, boolean, text)
    TO regress_grant_user;

-- What the superuser sees, to compare with.
CREATE TEMP TABLE grant_expected AS
SELECT 'logical' AS mode, rel_name, relkind, checksum, status
FROM pg_database_logical_checksums(
         relations => ARRAY['grant_s.t', 'grant_s.grant_t_v_idx', 'grant_s.seq']::regclass[],
         algorithm => 'fnv64', include_sequences => true)
UNION ALL
SELECT 'physical', rel_name, relkind, checksum, status
FROM pg_database_physical_checksums(
         include_toast => true,
         relations => ARRAY['grant_s.t'::regclass, 'grant_s.grant_t_v_idx'::regclass,
                            (SELECT reltoastrelid FROM pg_class
                             WHERE oid = 'grant_s.t'::regclass)::regclass,
                            (SELECT i.indexrelid FROM pg_index i
                             JOIN pg_class c ON c.reltoastrelid = i.indrelid
                             WHERE c.oid = 'grant_s.t'::regclass)::regclass],
         algorithm => 'fnv64');
GRANT SELECT ON grant_expected TO regress_grant_user;

SET ROLE regress_grant_user;

-- The table, its index, its TOAST relation with its index and the sequence: the same
-- results as for the superuser.
CREATE TEMP TABLE grant_actual AS
SELECT 'logical' AS mode, rel_name, relkind, checksum, status
FROM pg_database_logical_checksums(
         relations => ARRAY['grant_s.t', 'grant_s.grant_t_v_idx', 'grant_s.seq']::regclass[],
         algorithm => 'fnv64', include_sequences => true)
UNION ALL
SELECT 'physical', rel_name, relkind, checksum, status
FROM pg_database_physical_checksums(
         include_toast => true,
         relations => ARRAY['grant_s.t'::regclass, 'grant_s.grant_t_v_idx'::regclass,
                            (SELECT reltoastrelid FROM pg_class
                             WHERE oid = 'grant_s.t'::regclass)::regclass,
                            (SELECT i.indexrelid FROM pg_index i
                             JOIN pg_class c ON c.reltoastrelid = i.indrelid
                             WHERE c.oid = 'grant_s.t'::regclass)::regclass],
         algorithm => 'fnv64');
SELECT mode, relkind, status, count(*) AS n
FROM grant_actual GROUP BY 1, 2, 3 ORDER BY 1, 2, 3;
SELECT (SELECT count(*) FROM grant_expected) = 7 AS seven_relations,
       NOT EXISTS (SELECT * FROM grant_expected EXCEPT SELECT * FROM grant_actual)
       AND NOT EXISTS (SELECT * FROM grant_actual EXCEPT SELECT * FROM grant_expected)
       AS same_as_superuser;

-- Parallel workers check the privilege as the calling role too.
SET pg_integrity_checksums.workers = 2;
SELECT count(*) FILTER (WHERE status = 'ok') AS parallel_ok
FROM pg_database_logical_checksums(
         relations => ARRAY['grant_s.t', 'grant_s.grant_t_v_idx']::regclass[],
         include_indexes => true);
RESET pg_integrity_checksums.workers;

-- No SELECT: an error naming the relation (strict mode, the default).
\set VERBOSITY terse
SELECT * FROM pg_database_logical_checksums(relations => ARRAY['grant_s.secret']::regclass[]);
SELECT * FROM pg_database_physical_checksums(relations => ARRAY['grant_s.secret']::regclass[]);
-- Row-level security applies to the role: rejected.
SELECT * FROM pg_database_logical_checksums(relations => ARRAY['grant_s.rls']::regclass[]);
\set VERBOSITY default

-- Without strict mode the relation is reported as an error and left out.
SET pg_integrity_checksums.strict = off;
SET client_min_messages = error;  -- the warning names an OID
SELECT rel_name, checksum IS NULL AS no_checksum, status
FROM pg_database_logical_checksums(
         relations => ARRAY['grant_s.t', 'grant_s.secret']::regclass[])
ORDER BY rel_name;
RESET pg_integrity_checksums.strict;
RESET client_min_messages;

-- The aggregate functions scan the whole database, which holds relations
-- the role cannot read.
DO $$
DECLARE
    calls text[] := ARRAY[
        'SELECT pg_database_logical_checksum()',
        'SELECT pg_database_logical_checksum(false, true, ''fnv64'')',
        'SELECT pg_database_physical_checksum()',
        'SELECT pg_database_physical_checksum(false, false, ''xxh3'')'];
    c text;
BEGIN
    FOREACH c IN ARRAY calls LOOP
        BEGIN
            EXECUTE c;
            RAISE EXCEPTION '% did not require SELECT', c;
        EXCEPTION WHEN insufficient_privilege THEN
            NULL;
        END;
    END LOOP;
END;
$$;

DROP TABLE grant_actual;
RESET ROLE;

-- EXECUTE is still revoked from PUBLIC.
SELECT p.oid::regprocedure AS function,
       has_function_privilege('public', p.oid, 'EXECUTE') AS public_execute
FROM pg_proc p
WHERE p.proname LIKE 'pg\_database\_%checksum%'
ORDER BY 1::text;

DROP TABLE grant_expected;
DROP SCHEMA grant_s CASCADE;
REVOKE EXECUTE ON FUNCTION
    pg_database_logical_checksums(boolean, boolean, regclass[], text, boolean),
    pg_database_physical_checksums(boolean, boolean, regclass[], text),
    pg_database_logical_checksum(boolean, boolean, boolean),
    pg_database_logical_checksum(boolean, boolean, text, boolean),
    pg_database_physical_checksum(boolean, boolean),
    pg_database_physical_checksum(boolean, boolean, text)
    FROM regress_grant_user;
DROP ROLE regress_grant_user;
