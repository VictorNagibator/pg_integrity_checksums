-- complain if script is sourced in psql, rather than via ALTER EXTENSION
\echo Use "ALTER EXTENSION pg_integrity_checksums UPDATE TO '2.11.0'" to load this file. \quit

/*-------------------------------------------------------------------------
 * pg_integrity_checksums 2.10.0 -> 2.11.0
 *
 * The bucket and row functions gain a columns argument (default NULL: every
 * column), and pg_table_columns_checksum() is new.
 * A function's argument list cannot be changed in place, so the two are
 * dropped and created again.
 *-------------------------------------------------------------------------
 */

DROP FUNCTION pg_table_bucket_checksums(regclass, integer, text[], text);
DROP FUNCTION pg_table_row_checksums(regclass, integer, integer[], text[], text);

-- Logical checksum of every key bucket of a table
CREATE FUNCTION pg_table_bucket_checksums(
    relname regclass,
    buckets integer,
    key_columns text[] DEFAULT NULL,
    algorithm text DEFAULT 'fnv64',
    columns text[] DEFAULT NULL)
RETURNS TABLE(bucket integer, row_count bigint, checksum bytea)
AS 'MODULE_PATHNAME', 'pg_table_bucket_checksums'
LANGUAGE C ROWS 1000;

COMMENT ON FUNCTION pg_table_bucket_checksums(regclass, integer, text[], text, text[]) IS
'Logical checksum of each bucket of a table. Every visible row goes to the
 bucket of the hash of its key (the primary key, or the whole row when there is
 none, unless key_columns is given; an empty array selects the whole row).
 Returns all buckets, empty ones included. Compare the result of two servers
 to find the buckets that hold differing rows; with one bucket the checksum
 equals pg_table_logical_checksum(relname, algorithm). columns limits the
 checksum to these columns, hashed in this order.';

-- Key, key hash and logical checksum of the rows in selected buckets
CREATE FUNCTION pg_table_row_checksums(
    relname regclass,
    buckets integer DEFAULT 1,
    only_buckets integer[] DEFAULT NULL,
    key_columns text[] DEFAULT NULL,
    algorithm text DEFAULT 'fnv64',
    columns text[] DEFAULT NULL)
RETURNS TABLE(bucket integer, key_hash bytea, key text, row_checksum bytea,
              ctid tid, tableoid regclass)
AS 'MODULE_PATHNAME', 'pg_table_row_checksums'
LANGUAGE C ROWS 1000;

COMMENT ON FUNCTION pg_table_row_checksums(regclass, integer, integer[], text[], text, text[]) IS
'Logical checksum of every visible row whose key falls into one of only_buckets
 (all rows when NULL), with the bucket, the portable key hash, the key as
 record text and the row location. Compare by key_hash between two servers to
 find missing, extra and changed rows. columns limits the row checksum to
 these columns, hashed in this order.';

-- Logical checksum of chosen columns of a table
CREATE FUNCTION pg_table_columns_checksum(
    relname regclass,
    columns text[],
    algorithm text DEFAULT 'fnv64')
RETURNS bytea
AS 'MODULE_PATHNAME', 'pg_table_columns_checksum'
LANGUAGE C STRICT;

COMMENT ON FUNCTION pg_table_columns_checksum(regclass, text[], text) IS
'Logical checksum of a table as if it had only the given columns, in the given
 order. With every column in table order it equals
 pg_table_logical_checksum(relname, algorithm).';
