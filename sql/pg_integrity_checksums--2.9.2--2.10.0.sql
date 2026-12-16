-- complain if script is sourced in psql, rather than via ALTER EXTENSION
\echo Use "ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.10.0'" to load this file. \quit

/*-------------------------------------------------------------------------
 * pg_integrity_checksums 2.9.2 -> 2.10.0
 *
 * The logical database functions gain an include_sequences argument
 * (default false): with it, sequences are part of the logical database
 * checksum.
 * A function's argument list cannot be changed in place, so they are
 * dropped and created again.
 *
 * The database functions no longer require superuser: EXECUTE stays revoked
 * from PUBLIC, and a role granted it needs SELECT on every relation scanned.
 * The comments of the physical ones are updated to say so.
 *-------------------------------------------------------------------------
 */

DROP FUNCTION pg_database_logical_checksum(boolean, boolean);
DROP FUNCTION pg_database_logical_checksums(boolean, boolean, regclass[], text);
DROP FUNCTION pg_database_logical_checksum(boolean, boolean, text);

-- Logical database checksum (aggregates logical relation checksums)
CREATE FUNCTION pg_database_logical_checksum(include_system boolean DEFAULT false, include_indexes boolean DEFAULT true, include_sequences boolean DEFAULT false)
RETURNS bigint
AS 'MODULE_PATHNAME', 'pg_database_logical_checksum'
LANGUAGE C STRICT;

COMMENT ON FUNCTION pg_database_logical_checksum(boolean, boolean, boolean) IS
'Logical checksum of an entire database. Aggregates canonical table checksums;
no primary key is required. include_indexes controls whether logical index
checksums are included, include_sequences whether sequence checksums (definition
and current state) are. TOAST content is covered through the parent table.
EXECUTE is revoked from PUBLIC; a role granted it also needs SELECT on every relation scanned.';

REVOKE EXECUTE ON FUNCTION pg_database_logical_checksum(boolean, boolean, boolean) FROM PUBLIC;

CREATE FUNCTION pg_database_logical_checksums(
    include_system boolean DEFAULT false,
    include_indexes boolean DEFAULT true,
    relations regclass[] DEFAULT NULL,
    algorithm text DEFAULT 'fnv32',
    include_sequences boolean DEFAULT false,
    OUT relid regclass,
    OUT schema_name name,
    OUT rel_name name,
    OUT relkind "char",
    OUT checksum bytea,
    OUT status text,
    OUT reason text)
RETURNS SETOF record
AS 'MODULE_PATHNAME', 'pg_database_logical_checksums'
LANGUAGE C CALLED ON NULL INPUT;

COMMENT ON FUNCTION pg_database_logical_checksums(boolean, boolean, regclass[], text, boolean) IS
'Logical checksum of every relation of the database, one row per relation,
 computed in one scan with one snapshot. checksum equals what
 pg_table_logical_checksum / pg_index_logical_checksum /
 pg_sequence_logical_checksum with the same algorithm return. status is ok,
 skipped or error (reason says why). relations (NULL for all) limits the scan
 to the listed relations; include_sequences adds sequences. Requires EXECUTE (revoked from PUBLIC) and SELECT on every relation scanned.';

REVOKE EXECUTE ON FUNCTION pg_database_logical_checksums(boolean, boolean, regclass[], text, boolean) FROM PUBLIC;

CREATE FUNCTION pg_database_logical_checksum(boolean, boolean, text, include_sequences boolean DEFAULT false)
RETURNS bytea
AS 'MODULE_PATHNAME', 'pg_database_logical_checksum_algo'
LANGUAGE C STRICT;

COMMENT ON FUNCTION pg_database_logical_checksum(boolean, boolean, text, boolean) IS
'Generic logical database checksum. Requires EXECUTE (revoked from PUBLIC) and SELECT on every relation scanned. include_sequences (default false) includes sequence checksums. Algorithms fnv32 and crc32c return 4 bytes, fnv64 and xxh3 return 8 bytes.';

REVOKE EXECUTE ON FUNCTION pg_database_logical_checksum(boolean, boolean, text, boolean) FROM PUBLIC;

COMMENT ON FUNCTION pg_database_physical_checksum(boolean, boolean) IS 
'Physical checksum of entire database. Aggregates physical checksums of all relations.
 EXECUTE is revoked from PUBLIC; a role granted it also needs SELECT on every relation scanned. Optional filtering of system
 catalogs and TOAST tables. Relations protected by row-level security are rejected.
 Changes after any physical reorganization. 64-bit return value.';

COMMENT ON FUNCTION pg_database_physical_checksums(boolean, boolean, regclass[], text) IS
'Physical checksum of every relation of the database, one row per relation,
 computed in one scan with one snapshot. checksum equals what
 pg_table_physical_checksum / pg_index_physical_checksum with the same
 algorithm return. status is ok, skipped or error (reason says why). relations
 (NULL for all) limits the scan to the listed relations. Requires EXECUTE (revoked from PUBLIC) and SELECT on every relation scanned.';

COMMENT ON FUNCTION pg_database_physical_checksum(boolean, boolean, text) IS
'Generic physical database checksum. Requires EXECUTE (revoked from PUBLIC) and SELECT on every relation scanned. Returns an 8-byte digest for every algorithm (fnv32, fnv64, crc32c, xxh3).';

/*-----------------------------------------------------------
 * PROGRESS
 *-----------------------------------------------------------
 */

-- Checksum scans running now, one row per backend, like pg_stat_progress_*
CREATE FUNCTION pg_integrity_checksums_progress(
    OUT pid integer,
    OUT datid oid,
    OUT datname name,
    OUT scan text,
    OUT relid oid,
    OUT blocks_total bigint,
    OUT blocks_done bigint,
    OUT relations_total bigint,
    OUT relations_done bigint)
RETURNS SETOF record
AS 'MODULE_PATHNAME', 'pg_integrity_checksums_progress'
LANGUAGE C STRICT;

COMMENT ON FUNCTION pg_integrity_checksums_progress() IS
'Checksum scans running now, one row per backend. scan is relation or
 database; relid is the relation being read, blocks_total and blocks_done its
 blocks (claimed by all participants of a parallel scan); relations_total and
 relations_done count the relations of a database scan. Other roles''s scans
 show pid and database only, unless the caller has the privileges of that
 role or of pg_read_all_stats.';
