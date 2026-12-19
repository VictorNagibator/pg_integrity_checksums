-- pg_integrity_checksums_progress() (2.10.0): the TAP test 014_progress
-- watches scans from another session; here, nothing is left behind once a
-- scan ends, normally or with an error.

CREATE TABLE progress_t (id integer PRIMARY KEY, v text);
INSERT INTO progress_t SELECT g, md5(g::text) FROM generate_series(1, 2000) g;
CREATE TABLE progress_bad (id integer);

SELECT count(*) AS idle FROM pg_integrity_checksums_progress();

-- Relation and database scans, serial and parallel.
SELECT pg_table_logical_checksum('progress_t') IS NOT NULL AS table_logical,
       pg_table_physical_checksum('progress_t', false) IS NOT NULL AS table_physical,
       pg_index_physical_checksum('progress_t_pkey') IS NOT NULL AS index_physical;
SELECT count(*) AS after_relation_scans FROM pg_integrity_checksums_progress();
SELECT pg_database_logical_checksum() IS NOT NULL AS database_logical;
SET pg_integrity_checksums.workers = 2;
SELECT pg_table_logical_checksum('progress_t') IS NOT NULL AS parallel_table,
       pg_database_physical_checksum() IS NOT NULL AS parallel_database;
RESET pg_integrity_checksums.workers;
SELECT count(*) AS after_database_scans FROM pg_integrity_checksums_progress();

-- A relation that fails: with strict = off the database scan goes on, and
-- with strict = on it fails; either way nothing is left behind.
CREATE FUNCTION progress_fail(integer) RETURNS integer IMMUTABLE
    LANGUAGE plpgsql AS $$
BEGIN
    IF current_setting('progress_test.fail', true) = 'on' THEN
        RAISE EXCEPTION 'progress_fail';
    END IF;
    RETURN $1;
END $$;
INSERT INTO progress_bad VALUES (1);
CREATE INDEX progress_bad_idx ON progress_bad (progress_fail(id));
SET progress_test.fail = on;
SET pg_integrity_checksums.strict = off;
SET client_min_messages = error;
SELECT pg_database_logical_checksum() IS NOT NULL AS lenient_database;
RESET client_min_messages;
RESET pg_integrity_checksums.strict;
SELECT count(*) AS after_lenient FROM pg_integrity_checksums_progress();
\set VERBOSITY terse
SELECT pg_database_logical_checksum();
\set VERBOSITY default
SELECT count(*) AS after_error FROM pg_integrity_checksums_progress();
-- A later relation scan in the same session is not taken for the failed
-- database scan.
RESET progress_test.fail;
SELECT pg_table_logical_checksum('progress_t') IS NOT NULL AS table_after_error;
SELECT count(*) AS still_idle FROM pg_integrity_checksums_progress();
-- Also in the same statement, when the error of the database scan is caught.
SET progress_test.fail = on;
DO $$
BEGIN
    BEGIN
        PERFORM pg_database_logical_checksum();
    EXCEPTION WHEN OTHERS THEN
        RAISE NOTICE 'caught: %', SQLERRM;
    END;
    PERFORM pg_table_logical_checksum('progress_t');
END $$;
RESET progress_test.fail;
SELECT count(*) AS idle_after_caught_error FROM pg_integrity_checksums_progress();

DROP TABLE progress_t, progress_bad;
DROP FUNCTION progress_fail(integer);
