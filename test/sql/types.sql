-- Canonical type encoding and edge-value tests.

-- Numeric scale, NaN and infinities must be canonical.
CREATE TABLE test_types_num_a (v numeric);
CREATE TABLE test_types_num_b (v numeric);
INSERT INTO test_types_num_a VALUES (1.0), ('NaN'), (-0.0);
INSERT INTO test_types_num_b VALUES (1.00), ('NaN'), (0.0);
SELECT pg_table_logical_checksum('test_types_num_a'::regclass) =
       pg_table_logical_checksum('test_types_num_b'::regclass)
       AS numeric_canonical_equal;

-- Float NaN and signed zero must be canonical.
CREATE TABLE test_types_float_a (v float8);
CREATE TABLE test_types_float_b (v float8);
INSERT INTO test_types_float_a VALUES ('NaN'), (-0.0), (1.5);
INSERT INTO test_types_float_b VALUES ('NaN'), (0.0), (1.5);
SELECT pg_table_logical_checksum('test_types_float_a'::regclass) =
       pg_table_logical_checksum('test_types_float_b'::regclass)
       AS float_canonical_equal;

CREATE TABLE test_types_float4_a (v real);
CREATE TABLE test_types_float4_b (v real);
INSERT INTO test_types_float4_a VALUES ('NaN'), (-0.0), (1.5);
INSERT INTO test_types_float4_b VALUES ('NaN'), (0.0), (1.5);
SELECT pg_table_logical_checksum('test_types_float4_a'::regclass) =
       pg_table_logical_checksum('test_types_float4_b'::regclass)
       AS float4_canonical_equal;

-- Same value, different SQL type: type tags must distinguish them.
CREATE TABLE test_types_int_a (v int);
CREATE TABLE test_types_bigint_b (v bigint);
INSERT INTO test_types_int_a VALUES (42);
INSERT INTO test_types_bigint_b VALUES (42);
SELECT pg_table_logical_checksum('test_types_int_a'::regclass) <>
       pg_table_logical_checksum('test_types_bigint_b'::regclass)
       AS int_and_bigint_differ;

CREATE TABLE test_types_text_a (v text);
CREATE TABLE test_types_varchar_b (v varchar(20));
INSERT INTO test_types_text_a VALUES ('same');
INSERT INTO test_types_varchar_b VALUES ('same');
SELECT pg_table_logical_checksum('test_types_text_a'::regclass) <>
       pg_table_logical_checksum('test_types_varchar_b'::regclass)
       AS text_and_varchar_differ;

CREATE TABLE test_types_char_a (v char(5));
INSERT INTO test_types_char_a VALUES ('same');
SELECT pg_table_logical_checksum('test_types_char_a'::regclass) <>
       pg_table_logical_checksum('test_types_text_a'::regclass)
       AS char_and_text_differ;

-- NULL, empty string and empty bytea are distinct.
CREATE TABLE test_types_null_text (v text);
CREATE TABLE test_types_empty_text (v text);
INSERT INTO test_types_null_text VALUES (NULL);
INSERT INTO test_types_empty_text VALUES ('');
SELECT pg_table_logical_checksum('test_types_null_text'::regclass) <>
       pg_table_logical_checksum('test_types_empty_text'::regclass)
       AS null_and_empty_text_differ;

CREATE TABLE test_types_null_bytea (v bytea);
CREATE TABLE test_types_empty_bytea (v bytea);
CREATE TABLE test_types_zero_bytea (v bytea);
INSERT INTO test_types_null_bytea VALUES (NULL);
INSERT INTO test_types_empty_bytea VALUES ('\x');
INSERT INTO test_types_zero_bytea VALUES ('\x00');
SELECT pg_table_logical_checksum('test_types_null_bytea'::regclass) <>
       pg_table_logical_checksum('test_types_empty_bytea'::regclass)
       AS null_and_empty_bytea_differ,
       pg_table_logical_checksum('test_types_empty_bytea'::regclass) <>
       pg_table_logical_checksum('test_types_zero_bytea'::regclass)
       AS empty_and_zero_bytea_differ;

-- Arrays: shape, bounds, NULL elements and empty/NULL are distinct.
CREATE TABLE test_types_array_a (v int[]);
CREATE TABLE test_types_array_b (v int[]);
INSERT INTO test_types_array_a VALUES (ARRAY[1, 2]);
INSERT INTO test_types_array_b VALUES ('[0:1]={1,2}'::int[]);
SELECT pg_table_logical_checksum('test_types_array_a'::regclass) <>
       pg_table_logical_checksum('test_types_array_b'::regclass)
       AS array_lower_bound_differs;

CREATE TABLE test_types_array_2d (v int[]);
CREATE TABLE test_types_array_null_elem (v int[]);
CREATE TABLE test_types_array_empty (v int[]);
CREATE TABLE test_types_array_null (v int[]);
INSERT INTO test_types_array_2d VALUES (ARRAY[[1,2]]);
INSERT INTO test_types_array_null_elem VALUES (ARRAY[1,NULL]);
INSERT INTO test_types_array_empty VALUES (ARRAY[]::int[]);
INSERT INTO test_types_array_null VALUES (NULL);
SELECT pg_table_logical_checksum('test_types_array_a'::regclass) <>
       pg_table_logical_checksum('test_types_array_2d'::regclass)
       AS array_dimensions_differ,
       pg_table_logical_checksum('test_types_array_a'::regclass) <>
       pg_table_logical_checksum('test_types_array_null_elem'::regclass)
       AS array_null_element_differs,
       pg_table_logical_checksum('test_types_array_empty'::regclass) <>
       pg_table_logical_checksum('test_types_array_null'::regclass)
       AS empty_and_null_array_differ;

-- Composite values: equal values of the same type match; different
-- composite types do not.
CREATE TYPE test_types_pair_a AS (n integer, s text);
CREATE TYPE test_types_pair_b AS (n integer, s text);
CREATE TABLE test_types_comp_a (v test_types_pair_a);
CREATE TABLE test_types_comp_b (v test_types_pair_b);
INSERT INTO test_types_comp_a VALUES (ROW(1, 'x')::test_types_pair_a);
INSERT INTO test_types_comp_b VALUES (ROW(1, 'x')::test_types_pair_b);
CREATE TABLE test_types_comp_a2 (v test_types_pair_a);
INSERT INTO test_types_comp_a2 VALUES (ROW(1, 'x')::test_types_pair_a);
SELECT pg_table_logical_checksum('test_types_comp_a'::regclass) =
       pg_table_logical_checksum('test_types_comp_a2'::regclass)
       AS same_composite_equal,
       pg_table_logical_checksum('test_types_comp_a'::regclass) <>
       pg_table_logical_checksum('test_types_comp_b'::regclass)
       AS different_composite_types_differ;

-- Enums: labels are content; the enum type itself is part of the tag.
CREATE TYPE test_types_mood_a AS ENUM ('sad', 'ok', 'happy');
CREATE TYPE test_types_mood_b AS ENUM ('sad', 'ok', 'happy');
CREATE TABLE test_types_enum_a (v test_types_mood_a);
CREATE TABLE test_types_enum_b (v test_types_mood_b);
INSERT INTO test_types_enum_a VALUES ('ok');
INSERT INTO test_types_enum_b VALUES ('ok');
SELECT pg_table_logical_checksum('test_types_enum_a'::regclass) <>
       pg_table_logical_checksum('test_types_enum_b'::regclass)
       AS different_enum_types_differ;

-- Domains include the domain type tag, but the base value is canonical.
CREATE DOMAIN test_types_domain AS int CHECK (VALUE > 0);
CREATE TABLE test_types_domain_t (v test_types_domain);
CREATE TABLE test_types_domain_base (v int);
INSERT INTO test_types_domain_t VALUES (5);
INSERT INTO test_types_domain_base VALUES (5);
SELECT pg_table_logical_checksum('test_types_domain_t'::regclass) <>
       pg_table_logical_checksum('test_types_domain_base'::regclass)
       AS domain_and_base_differ;

-- Ranges: bound inclusivity and emptiness are content.
CREATE TABLE test_types_range_a (v int4range);
CREATE TABLE test_types_range_b (v int4range);
CREATE TABLE test_types_range_empty (v int4range);
INSERT INTO test_types_range_a VALUES ('[1,3)');
INSERT INTO test_types_range_b VALUES ('(1,3)');
INSERT INTO test_types_range_empty VALUES ('empty');
SELECT pg_table_logical_checksum('test_types_range_a'::regclass) <>
       pg_table_logical_checksum('test_types_range_b'::regclass)
       AS range_inclusivity_differs,
       pg_table_logical_checksum('test_types_range_a'::regclass) <>
       pg_table_logical_checksum('test_types_range_empty'::regclass)
       AS range_empty_differs;

-- jsonb key order is canonical; the value is the same.
CREATE TABLE test_types_json_a (v jsonb);
CREATE TABLE test_types_json_b (v jsonb);
INSERT INTO test_types_json_a VALUES ('{"a": 1, "b": 2}');
INSERT INTO test_types_json_b VALUES ('{"b": 2, "a": 1}');
SELECT pg_table_logical_checksum('test_types_json_a'::regclass) =
       pg_table_logical_checksum('test_types_json_b'::regclass)
       AS jsonb_key_order_equal;

-- The same instant with different display time zones is the same value.
CREATE TABLE test_types_ts_a (v timestamptz);
CREATE TABLE test_types_ts_b (v timestamptz);
INSERT INTO test_types_ts_a VALUES ('2020-01-01 00:00:00+00');
INSERT INTO test_types_ts_b VALUES ('2020-01-01 03:00:00+03');
SELECT pg_table_logical_checksum('test_types_ts_a'::regclass) =
       pg_table_logical_checksum('test_types_ts_b'::regclass)
       AS timestamptz_instant_equal;

-- bit and varbit are distinct types with the same displayed bits.
CREATE TABLE test_types_bit (v bit(8));
CREATE TABLE test_types_varbit (v varbit);
INSERT INTO test_types_bit VALUES (B'10101010');
INSERT INTO test_types_varbit VALUES (B'10101010');
SELECT pg_table_logical_checksum('test_types_bit'::regclass) <>
       pg_table_logical_checksum('test_types_varbit'::regclass)
       AS bit_and_varbit_differ;

-- Cleanup.
DROP TABLE test_types_num_a, test_types_num_b;
DROP TABLE test_types_float_a, test_types_float_b;
DROP TABLE test_types_float4_a, test_types_float4_b;
DROP TABLE test_types_int_a, test_types_bigint_b;
DROP TABLE test_types_text_a, test_types_varchar_b, test_types_char_a;
DROP TABLE test_types_null_text, test_types_empty_text;
DROP TABLE test_types_null_bytea, test_types_empty_bytea, test_types_zero_bytea;
DROP TABLE test_types_array_a, test_types_array_b, test_types_array_2d;
DROP TABLE test_types_array_null_elem, test_types_array_empty, test_types_array_null;
DROP TABLE test_types_comp_a, test_types_comp_b, test_types_comp_a2;
DROP TYPE test_types_pair_a;
DROP TYPE test_types_pair_b;
DROP TABLE test_types_enum_a, test_types_enum_b;
DROP TYPE test_types_mood_a;
DROP TYPE test_types_mood_b;
DROP TABLE test_types_domain_t, test_types_domain_base;
DROP DOMAIN test_types_domain;
DROP TABLE test_types_range_a, test_types_range_b, test_types_range_empty;
DROP TABLE test_types_json_a, test_types_json_b;
DROP TABLE test_types_ts_a, test_types_ts_b;
DROP TABLE test_types_bit, test_types_varbit;

-- The per-session type metadata cache must follow catalog changes: the type
-- name is part of the hash, so renaming a type has to change the checksum
-- and renaming it back has to restore it, within a single session.
CREATE TYPE test_types_cache_mood AS ENUM ('sad', 'ok');
CREATE TABLE test_types_cache_t (m test_types_cache_mood);
INSERT INTO test_types_cache_t VALUES ('ok'), ('sad');
CREATE TEMP TABLE test_types_cache_sums (label text, sum bigint);
INSERT INTO test_types_cache_sums
    SELECT 'before', pg_table_logical_checksum('test_types_cache_t');
ALTER TYPE test_types_cache_mood RENAME TO test_types_cache_mood2;
INSERT INTO test_types_cache_sums
    SELECT 'renamed', pg_table_logical_checksum('test_types_cache_t');
ALTER TYPE test_types_cache_mood2 RENAME TO test_types_cache_mood;
INSERT INTO test_types_cache_sums
    SELECT 'restored', pg_table_logical_checksum('test_types_cache_t');
SELECT (SELECT sum FROM test_types_cache_sums WHERE label = 'before') <>
       (SELECT sum FROM test_types_cache_sums WHERE label = 'renamed')
       AS rename_changes_checksum,
       (SELECT sum FROM test_types_cache_sums WHERE label = 'before') =
       (SELECT sum FROM test_types_cache_sums WHERE label = 'restored')
       AS rename_back_restores_checksum;
DROP TABLE test_types_cache_t;
DROP TYPE test_types_cache_mood;

-- reg* columns are hashed by the qualified name of the object, not its OID,
-- so recreating the objects (new OIDs, as after a dump and restore) does not
-- change the checksum.  Plain oid columns stay numeric.
CREATE SCHEMA test_types_reg;
CREATE TABLE test_types_reg.target (a int);
CREATE TYPE test_types_reg.ty AS ENUM ('x');
CREATE FUNCTION test_types_reg.fn(int, text) RETURNS int LANGUAGE sql AS 'SELECT 1';
CREATE ROLE test_types_reg_role;
CREATE TABLE test_types_reg_t (
    c regclass, t regtype, p regprocedure, pn regproc, o regoperator,
    n regnamespace, r regrole, cfg regconfig, d regdictionary, ta regtype[]);
INSERT INTO test_types_reg_t VALUES (
    'test_types_reg.target', 'test_types_reg.ty', 'test_types_reg.fn(int,text)',
    'test_types_reg.fn', '+(int4,int4)', 'test_types_reg', 'test_types_reg_role',
    'simple', 'simple', ARRAY['test_types_reg.ty'::regtype]);
CREATE TEMP TABLE test_types_reg_before AS
SELECT pg_table_logical_checksum('test_types_reg_t'::regclass, 'fnv32') AS c32,
       pg_table_logical_checksum('test_types_reg_t'::regclass, 'fnv64') AS c64;

DROP TABLE test_types_reg.target;
DROP FUNCTION test_types_reg.fn(int, text);
DROP TYPE test_types_reg.ty;
DROP ROLE test_types_reg_role;
CREATE TABLE test_types_reg.target (a int);
CREATE TYPE test_types_reg.ty AS ENUM ('x');
CREATE FUNCTION test_types_reg.fn(int, text) RETURNS int LANGUAGE sql AS 'SELECT 1';
CREATE ROLE test_types_reg_role;
UPDATE test_types_reg_t SET
    c = 'test_types_reg.target', t = 'test_types_reg.ty',
    p = 'test_types_reg.fn(int,text)', pn = 'test_types_reg.fn',
    r = 'test_types_reg_role', ta = ARRAY['test_types_reg.ty'::regtype];

SELECT pg_table_logical_checksum('test_types_reg_t'::regclass, 'fnv32') = b.c32 AS fnv32_oid_independent,
       pg_table_logical_checksum('test_types_reg_t'::regclass, 'fnv64') = b.c64 AS fnv64_oid_independent
FROM test_types_reg_before b;

-- Different objects give different checksums.
CREATE TABLE test_types_reg_a (c regclass);
CREATE TABLE test_types_reg_b (c regclass);
INSERT INTO test_types_reg_a VALUES ('pg_class');
INSERT INTO test_types_reg_b VALUES ('pg_type');
SELECT pg_table_logical_checksum('test_types_reg_a'::regclass) <>
       pg_table_logical_checksum('test_types_reg_b'::regclass) AS different_names_differ;

DROP TABLE test_types_reg_t, test_types_reg_a, test_types_reg_b;
DROP SCHEMA test_types_reg CASCADE;
DROP ROLE test_types_reg_role;

-- Signed zero and NaN are canonical inside the geometric types too, and other
-- coordinates still count.
CREATE TABLE test_types_geo_a (p point, s lseg, b box, l line, h path, g polygon, c circle, pa point[]);
CREATE TABLE test_types_geo_b (LIKE test_types_geo_a);
CREATE TABLE test_types_geo_c (LIKE test_types_geo_a);
INSERT INTO test_types_geo_a VALUES (
    point(float8 '-0', 1), lseg(point(1, float8 '-0'), point(2, 3)),
    box(point(1, 2), point(float8 '-0', float8 '-0')), '{1,-0,2}',
    '[(-0,1),(2,-0)]', '((-0,1),(2,-0),(3,4))', circle(point(float8 '-0', 1), 2),
    ARRAY[point(float8 '-0', 'NaN')]);
INSERT INTO test_types_geo_b VALUES (
    point(0, 1), lseg(point(1, 0), point(2, 3)),
    box(point(1, 2), point(0, 0)), '{1,0,2}',
    '[(0,1),(2,0)]', '((0,1),(2,0),(3,4))', circle(point(0, 1), 2),
    ARRAY[point(0, 'NaN')]);
INSERT INTO test_types_geo_c SELECT point(0, 2), s, b, l, h, g, c, pa FROM test_types_geo_b;
SELECT bool_and(pg_table_logical_checksum('test_types_geo_a', a) =
                pg_table_logical_checksum('test_types_geo_b', a)) AS geometric_zero_canonical,
       bool_and(pg_table_logical_checksum('test_types_geo_c', a) <>
                pg_table_logical_checksum('test_types_geo_b', a)) AS geometric_value_counts
FROM unnest(ARRAY['fnv32', 'fnv64', 'crc32c', 'xxh3']) a;
DROP TABLE test_types_geo_a, test_types_geo_b, test_types_geo_c;

-- regdatabase (PostgreSQL 19+) is hashed by name like the other reg* types.
-- A value of the type "regnamespace" stands in for it on earlier releases, so
-- that the output is the same.
SELECT CASE WHEN to_regtype('regdatabase') IS NULL
            THEN 'regnamespace' ELSE 'regdatabase' END AS regdb_type,
       CASE WHEN to_regtype('regdatabase') IS NULL
            THEN 'SCHEMA' ELSE 'DATABASE' END AS regdb_kind \gset
CREATE :regdb_kind test_types_regdb;
CREATE TABLE test_types_regdb_t (d :regdb_type);
INSERT INTO test_types_regdb_t VALUES ('test_types_regdb');
SELECT pg_table_logical_checksum('test_types_regdb_t') AS regdb_before \gset
DROP :regdb_kind test_types_regdb;
CREATE :regdb_kind test_types_regdb;
UPDATE test_types_regdb_t SET d = 'test_types_regdb';
SELECT pg_table_logical_checksum('test_types_regdb_t') = :regdb_before AS regdatabase_oid_independent;
DROP TABLE test_types_regdb_t;
DROP :regdb_kind test_types_regdb;
