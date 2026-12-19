-- test/golden/setup.sql - data for scripts/golden.sh
--
-- Objects that reach every path with its own hashing code: types, storage,
-- partitioning, index access methods, sequences.  Add an object here when a
-- change adds such a path; run.sql finds the relations of the schema by itself.

\set ON_ERROR_STOP on
SET client_min_messages = warning;
SET timezone = 'UTC';
SELECT current_setting('server_version_num')::int >= 140000 AS pg14,
       current_setting('server_version_num')::int >= 180000 AS pg18,
       current_setting('server_version_num')::int >= 190000 AS pg19 \gset

CREATE EXTENSION pg_integrity_checksums;
CREATE SCHEMA golden;
SET search_path = golden, public;

-- ---------------------------------------------------------------------------
-- Types: ordinary values, extremes, and a row of NULLs.
-- ---------------------------------------------------------------------------
CREATE TYPE mood AS ENUM ('sad', 'ok', 'happy');
CREATE TYPE pair AS (n integer, s text);
CREATE TYPE nested AS (p pair, m mood, a integer[]);
CREATE DOMAIN positive AS integer CHECK (VALUE > 0);
CREATE DOMAIN int_list AS integer[];

CREATE TABLE numbers (
    i2 smallint, i4 integer, i8 bigint, f4 real, f8 double precision,
    n numeric, n2 numeric(20, 4), m money, o oid, b boolean);
INSERT INTO numbers VALUES
    (1, 1, 1, 1.5, 1.5, 1.50, 1.5, 1, 1, true),
    (-32768, -2147483648, -9223372036854775808, 'NaN', 'NaN', 'NaN', -0.0, -1, 4294967295, false),
    (32767, 2147483647, 9223372036854775807, '-0', '-0', 1e100, 0, 0, 0, true),
    (0, 0, 0, 'Infinity', '-Infinity', 1e-100, 12345.6789, 123, 10, false),
    (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

CREATE TABLE strings (
    t text, v varchar(50), c char(10), n name, ch "char", by bytea,
    b bit(5), vb bit varying, u uuid, j json, jb jsonb, jp jsonpath,
    ts tsvector, tq tsquery);
INSERT INTO strings VALUES
    ('text', 'varchar', 'char', 'name', 'x', '\x00ff', B'10101', B'101',
     '00112233-4455-6677-8899-aabbccddeeff', '{"a": 1,  "b": [1, 2]}',
     '{"b": [1, 2.50, null], "a": {"x": true}}', '$.a[*] ? (@ > 1)',
     'a:1A fat:2B,4C', 'fat & !cat'),
    ('', '', '', '', '', '\x', B'00000', B'', '00000000-0000-0000-0000-000000000000',
     'null', 'null', '$', '', ''),
    ('Привет, 世界 🦉', 'ü', 'é', 'имя', 'y', '\xdeadbeef', B'11111', B'1',
     'ffffffff-ffff-ffff-ffff-ffffffffffff', '"s"', '"s"', '$.*', 'x', 'x <-> y'),
    (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

CREATE TABLE times (d date, t time, tz timetz, ts timestamp, tstz timestamptz, i interval);
INSERT INTO times VALUES
    ('2024-02-29', '12:34:56.789', '12:34:56+03', '2024-02-29 12:34:56', '2024-02-29 12:34:56+00', '1 year 2 mons 3 days 04:05:06'),
    ('infinity', '00:00', '00:00-12', '-infinity', 'infinity', '0'),
    ('4713-01-01 BC', '24:00', '23:59:59.999999+14', '1999-12-31 23:59:59.999999', '1970-01-01 00:00+00', '-1 mons +30 days'),
    (NULL, NULL, NULL, NULL, NULL, NULL);

CREATE TABLE places (
    p point, l line, s lseg, b box, pa path, po polygon, c circle,
    ip inet, ci cidr, m macaddr, m8 macaddr8, lsn pg_lsn, tid tid);
INSERT INTO places VALUES
    ('(1,2)', '{1,2,3}', '[(0,0),(1,1)]', '(2,2),(1,1)', '[(0,0),(1,1),(2,0)]',
     '((0,0),(1,1),(2,0))', '<(0,0),5>', '192.168.1.5/24', '10.0.0.0/8',
     '08:00:2b:01:02:03', '08:00:2b:01:02:03:04:05', '16/B374D848', '(1,2)'),
    ('(-0,NaN)', '{-1,0,0}', '[(-0,-0),(0,0)]', '(0,0),(-0,-0)', '((0,0),(-0,1))',
     '((-0,0))', '<(-0,0),0>', '::1', '2001:db8::/32', 'ff:ff:ff:ff:ff:ff',
     '00:00:00:00:00:00:00:00', '0/0', '(0,1)'),
    (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

CREATE TABLE containers (
    a integer[], a2 integer[], ta text[], na numeric[], pa pair[], ma mood[],
    p pair, ne nested, e mood, dom positive, doma int_list,
    ir int4range, nr numrange, tr tstzrange, ra int4range[]);
INSERT INTO containers VALUES
    ('{1,2,3}', '{{1,2},{3,4}}', '{a,NULL,""}', '{1.50,NaN}',
     ARRAY[ROW(1, 'x'), ROW(NULL, 'y')]::pair[], '{sad,happy}', ROW(1, 'x'),
     ROW(ROW(2, NULL), 'ok', '{1,NULL}'), 'happy', 5, '{7,8}', '[1,5)',
     '(1.50,2.0]', '[2024-01-01 00:00+00,)', ARRAY['[1,2)', 'empty']::int4range[]),
    ('{}', '[0:1]={1,2}', '{}', '{}', '{}', '{}', ROW(NULL, NULL),
     ROW(NULL, NULL, NULL), 'sad', 1, '{}', 'empty', '(,)', 'empty', '{}'),
    (NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL);

CREATE TABLE named_objects (c regclass, t regtype, p regprocedure, o regoper, r regrole, n regnamespace, cfg regconfig);
INSERT INTO named_objects VALUES
    ('golden.numbers', 'golden.mood', 'pg_catalog.length(text)', 'pg_catalog.||/', 'postgres', 'golden', 'pg_catalog.simple'),
    (0, 0, 0, 0, 0, 0, 0),
    (NULL, NULL, NULL, NULL, NULL, NULL, NULL);

\if :pg14
CREATE TABLE multiranges (m int4multirange, n nummultirange, a int4multirange[]);
INSERT INTO multiranges VALUES
    ('{[1,3),[5,9)}', '{(1.50,2.0]}', ARRAY['{[1,2)}', '{}']::int4multirange[]),
    ('{}', '{(,)}', '{}'),
    (NULL, NULL, NULL);
\endif

CREATE TABLE generated (a integer, s integer GENERATED ALWAYS AS (a * 2) STORED);
\if :pg18
ALTER TABLE generated ADD v integer GENERATED ALWAYS AS (a * 3) VIRTUAL;
\endif
INSERT INTO generated (a) VALUES (1), (2), (NULL);

\if :pg19
CREATE TABLE databases (d regdatabase);
INSERT INTO databases VALUES ('postgres'), (NULL);
\endif

-- ---------------------------------------------------------------------------
-- Storage: many blocks (parallel scans), TOAST, dead tuples, changed columns.
-- ---------------------------------------------------------------------------
CREATE TABLE big (
    id integer PRIMARY KEY, a integer, b bigint, t text, n numeric, f double precision,
    p point);
INSERT INTO big
SELECT g, g % 1000, g::bigint * 1000003, CASE WHEN g % 7 = 0 THEN NULL ELSE 'row ' || g END,
       g / 8.0, g / 3.0, point(g, -g)
FROM generate_series(1, 60000) AS g;
CREATE INDEX big_btree ON big (a, t);
CREATE INDEX big_include ON big (b) INCLUDE (n);
CREATE INDEX big_expression ON big (lower(t), (a + 1));
CREATE INDEX big_partial ON big (a) WHERE t IS NULL;
CREATE INDEX big_hash ON big USING hash (a);
CREATE INDEX big_brin ON big USING brin (id) WITH (pages_per_range = 8);
CREATE INDEX big_gist ON big USING gist (p);
CREATE INDEX big_spgist ON big USING spgist (p);

CREATE TABLE documents (id integer, tags integer[], words tsvector);
INSERT INTO documents
SELECT g, ARRAY[g % 10, g % 100, g], to_tsvector('simple', 'w' || g % 50 || ' w' || g)
FROM generate_series(1, 3000) AS g;
CREATE INDEX documents_tags ON documents USING gin (tags);
CREATE INDEX documents_words ON documents USING gin (words);

CREATE TABLE toasted (id integer, external text, compressed text, bytes bytea);
ALTER TABLE toasted ALTER external SET STORAGE EXTERNAL;
INSERT INTO toasted
SELECT g, repeat(md5(g::text), 200), repeat('abc' || g, 5000), decode(repeat(md5(g::text), 150), 'hex')
FROM generate_series(1, 200) AS g;

CREATE TABLE changed_columns (id integer, dropped text, kept text);
INSERT INTO changed_columns SELECT g, 'd' || g, 'k' || g FROM generate_series(1, 50) AS g;
ALTER TABLE changed_columns DROP COLUMN dropped;
ALTER TABLE changed_columns ADD added integer DEFAULT 42, ADD added_null text;
INSERT INTO changed_columns SELECT g, 'k' || g, g, 'n' || g FROM generate_series(51, 60) AS g;

-- 70 columns: the NULL bitmap and the offsets after it.
SELECT 'CREATE TABLE wide (' || string_agg(format('c%s %s', g, CASE g % 3 WHEN 0 THEN 'text' WHEN 1 THEN 'integer' ELSE 'bigint' END), ', ' ORDER BY g) || ')'
FROM generate_series(1, 70) AS g \gexec
SELECT 'INSERT INTO wide SELECT ' || string_agg(format('CASE WHEN (r + %s) %% 4 <> 0 THEN %s END', g, CASE g % 3 WHEN 0 THEN '''v'' || r' ELSE 'r + ' || g END), ', ' ORDER BY g) || ' FROM generate_series(1, 30) AS r'
FROM generate_series(1, 70) AS g \gexec

CREATE TABLE duplicates (v integer);
INSERT INTO duplicates VALUES (1), (1), (2), (NULL), (NULL);
CREATE TABLE empty_table (id integer PRIMARY KEY, t text);
CREATE TABLE no_columns ();
INSERT INTO no_columns DEFAULT VALUES;
INSERT INTO no_columns DEFAULT VALUES;
CREATE UNLOGGED TABLE unlogged_table AS SELECT g AS id FROM generate_series(1, 10) AS g;
CREATE MATERIALIZED VIEW matview AS SELECT id, t FROM big WHERE id <= 100;
CREATE TABLE "Quoted ""name""" ("Select" integer PRIMARY KEY);
INSERT INTO "Quoted ""name""" VALUES (1), (2);

-- ---------------------------------------------------------------------------
-- Partitions: two levels, an empty one, a different column order.
-- ---------------------------------------------------------------------------
CREATE TABLE parted (id integer, region text, v numeric) PARTITION BY RANGE (id);
CREATE TABLE parted_1 PARTITION OF parted FOR VALUES FROM (0) TO (2000);
CREATE TABLE parted_2 PARTITION OF parted FOR VALUES FROM (2000) TO (4000) PARTITION BY LIST (region);
CREATE TABLE parted_2_eu PARTITION OF parted_2 FOR VALUES IN ('eu');
CREATE TABLE parted_2_rest PARTITION OF parted_2 DEFAULT;
CREATE TABLE parted_3 (v numeric, region text, id integer);
ALTER TABLE parted ATTACH PARTITION parted_3 FOR VALUES FROM (4000) TO (6000);
CREATE TABLE parted_empty PARTITION OF parted FOR VALUES FROM (6000) TO (8000);
INSERT INTO parted SELECT g, CASE g % 3 WHEN 0 THEN 'eu' ELSE 'r' || g % 5 END, g / 4.0 FROM generate_series(0, 5999) AS g;
CREATE INDEX parted_id ON parted (id);
CREATE INDEX parted_expr ON parted (upper(region)) INCLUDE (v);

-- ---------------------------------------------------------------------------
-- Sequences.
-- ---------------------------------------------------------------------------
CREATE SEQUENCE seq_unused;
CREATE SEQUENCE seq_used AS smallint INCREMENT 5 MINVALUE -100 MAXVALUE 100 START -10 CACHE 3 CYCLE;
SELECT nextval('seq_used') \gset ignored_

VACUUM (FREEZE, ANALYZE);

-- After the vacuum: live, updated, deleted and rolled back tuples, one page.
CREATE TABLE modified (id integer PRIMARY KEY, t text);
INSERT INTO modified SELECT g, 'v' || g FROM generate_series(1, 100) AS g;
UPDATE modified SET t = t || '+' WHERE id % 3 = 0;
DELETE FROM modified WHERE id % 5 = 0;
BEGIN;
INSERT INTO modified VALUES (1000, 'rolled back');
DELETE FROM modified WHERE id = 1;
ROLLBACK;
