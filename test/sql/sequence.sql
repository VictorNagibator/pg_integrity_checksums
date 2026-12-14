-- Logical sequence checksums: definition plus last_value/is_called.

CREATE SEQUENCE seq_a;
CREATE SEQUENCE seq_b;

-- Not null, and repeatable while nothing changes.
SELECT pg_sequence_logical_checksum('seq_a') IS NOT NULL AS not_null;
SELECT pg_sequence_logical_checksum('seq_a') = pg_sequence_logical_checksum('seq_a')
       AS repeatable;

-- Identity is name and OID independent: equal definitions and states match.
SELECT pg_sequence_logical_checksum('seq_a') = pg_sequence_logical_checksum('seq_b')
       AS fresh_equal;

-- nextval() changes the checksum.
CREATE TEMP TABLE seq_before AS
    SELECT pg_sequence_logical_checksum('seq_a') AS c;
SELECT nextval('seq_a');
SELECT pg_sequence_logical_checksum('seq_a') <> (SELECT c FROM seq_before)
       AS changed_by_nextval;

-- log_cnt is ignored: nextval() pre-logs values (log_cnt > 0), setval()
-- resets log_cnt to 0, and the two sequences are still equal.
SELECT setval('seq_b', 1, true);
SELECT (SELECT log_cnt FROM seq_a) <> (SELECT log_cnt FROM seq_b) AS log_cnt_differs,
       pg_sequence_logical_checksum('seq_a') = pg_sequence_logical_checksum('seq_b')
       AS equal_after_setval;

-- is_called is part of the state.
SELECT setval('seq_a', 5, true);
SELECT setval('seq_b', 5, false);
SELECT pg_sequence_logical_checksum('seq_a') <> pg_sequence_logical_checksum('seq_b')
       AS is_called_matters;
SELECT setval('seq_b', 5, true);
SELECT pg_sequence_logical_checksum('seq_a') = pg_sequence_logical_checksum('seq_b')
       AS same_state_equal;

-- Every definition parameter is part of the checksum.
CREATE TEMP TABLE seq_defs (param text, changed boolean);
DO $$
DECLARE
    base integer;
    alter_cmd text;
BEGIN
    FOREACH alter_cmd IN ARRAY ARRAY[
        'AS integer', 'START 2', 'INCREMENT 2', 'MINVALUE 0',
        'MAXVALUE 1000', 'CACHE 10', 'CYCLE']
    LOOP
        EXECUTE 'CREATE SEQUENCE seq_def';
        PERFORM setval('seq_def', 5, true);
        base := pg_sequence_logical_checksum('seq_def');
        EXECUTE 'ALTER SEQUENCE seq_def ' || alter_cmd;
        -- ALTER SEQUENCE ... START does not move last_value, but keep the
        -- state identical anyway.
        PERFORM setval('seq_def', 5, true);
        INSERT INTO seq_defs
            VALUES (alter_cmd, pg_sequence_logical_checksum('seq_def') <> base);
        EXECUTE 'DROP SEQUENCE seq_def';
    END LOOP;
END
$$;
SELECT param, changed FROM seq_defs ORDER BY param;

-- A pinned value: the encoding must be identical on every PostgreSQL
-- version and byte order.  Changing it invalidates user baselines.
CREATE SEQUENCE seq_fixed START 10 INCREMENT 5;
SELECT setval('seq_fixed', 42, true);
SELECT pg_sequence_logical_checksum('seq_fixed') AS fnv32,
       pg_sequence_logical_checksum('seq_fixed', 'fnv32') AS fnv32_bytes,
       pg_sequence_logical_checksum('seq_fixed', 'fnv64') AS fnv64_bytes;
SELECT pg_sequence_logical_checksum('seq_fixed', 'fnv32')
       = int4send(pg_sequence_logical_checksum('seq_fixed')) AS fnv32_overload_agrees;

-- Sequences behind serial and identity columns.
CREATE TABLE seq_owner (id serial, ident bigint GENERATED ALWAYS AS IDENTITY, v text);
INSERT INTO seq_owner (v) VALUES ('a'), ('b');
SELECT pg_sequence_logical_checksum(pg_get_serial_sequence('seq_owner', 'id')::regclass)
       IS NOT NULL AS serial_ok,
       pg_sequence_logical_checksum(pg_get_serial_sequence('seq_owner', 'ident')::regclass)
       IS NOT NULL AS identity_ok;

-- Temporary sequences of the own session.
CREATE TEMP SEQUENCE seq_temp;
CREATE SEQUENCE seq_c;
SELECT pg_sequence_logical_checksum('seq_temp') = pg_sequence_logical_checksum('seq_c')
       AS temp_matches_fresh;

-- Database checksums include sequences with include_sequences => true
-- (2.10.0); by default they leave them out.
CREATE SEQUENCE seq_db;
CREATE TEMP TABLE seq_db_sums AS
SELECT pg_database_logical_checksum(include_sequences => true) AS with_seq,
       pg_database_logical_checksum() AS without_seq,
       pg_database_logical_checksum(false, true, 'fnv64', true) AS with_seq64,
       pg_database_logical_checksum(false, true, 'fnv64') AS without_seq64;
SELECT nextval('seq_db');
SELECT pg_database_logical_checksum(include_sequences => true) <> with_seq
           AS changes_with_nextval,
       pg_database_logical_checksum() = without_seq AS unchanged_by_default,
       pg_database_logical_checksum(false, true, 'fnv64', true) <> with_seq64
           AS changes_with_nextval64,
       pg_database_logical_checksum(false, true, 'fnv64') = without_seq64
           AS unchanged_by_default64
FROM seq_db_sums;
-- Parallel workers give the same value.
SET pg_integrity_checksums.workers = 2;
CREATE TEMP TABLE seq_db_parallel AS
SELECT pg_database_logical_checksum(include_sequences => true) AS v;
RESET pg_integrity_checksums.workers;
SELECT v = pg_database_logical_checksum(include_sequences => true)
       AS parallel_matches_serial
FROM seq_db_parallel;
-- One row per sequence, with the value of pg_sequence_logical_checksum.
SELECT rel_name, relkind, status,
       checksum = pg_sequence_logical_checksum('seq_db', 'fnv64') AS matches
FROM pg_database_logical_checksums(relations => ARRAY['seq_db'::regclass],
                                   algorithm => 'fnv64',
                                   include_sequences => true);
SELECT count(*) AS by_default
FROM pg_database_logical_checksums(relations => ARRAY['seq_db'::regclass]);
-- Temporary sequences are left out, like temporary tables.
SELECT count(*) AS temp_sequence_rows
FROM pg_database_logical_checksums(relations => ARRAY['seq_temp'::regclass],
                                   include_sequences => true);
-- Physical database checksums do not include sequences.
SELECT count(*) AS physical_sequence_rows
FROM pg_database_physical_checksums(relations => ARRAY['seq_db'::regclass]);
SELECT pg_database_logical_checksums(include_sequences => NULL);
DROP TABLE seq_db_sums, seq_db_parallel;
DROP SEQUENCE seq_db;

-- Errors.
SELECT pg_sequence_logical_checksum('seq_owner');
SELECT pg_sequence_logical_checksum('seq_a', 'md5');
SELECT pg_sequence_logical_checksum(NULL::regclass) IS NULL AS strict_null;

-- SELECT is required; USAGE (enough for nextval) is not.
CREATE ROLE checksum_seq_role;
GRANT USAGE ON SEQUENCE seq_a TO checksum_seq_role;
GRANT SELECT ON SEQUENCE seq_b TO checksum_seq_role;
SET ROLE checksum_seq_role;
SELECT pg_sequence_logical_checksum('seq_a');
SELECT pg_sequence_logical_checksum('seq_b') IS NOT NULL AS select_ok;
RESET ROLE;

DROP OWNED BY checksum_seq_role;
DROP ROLE checksum_seq_role;
DROP TABLE seq_owner;
DROP SEQUENCE seq_a, seq_b, seq_c, seq_fixed;
