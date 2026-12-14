-- Index checksums for every supported index access method, and for
-- partitioned indexes (formerly tests A and B of safety).

-- Test A: logical and physical index checksums work for every supported AM
-- without crashes, and remain independent of the access method.
CREATE TABLE test_safety_index (
    id integer PRIMARY KEY,
    i integer NOT NULL,
    t text NOT NULL,
    r int4range,
    ts tsvector
);

INSERT INTO test_safety_index
SELECT gs, gs, 't_' || gs, int4range(gs, gs + 10), to_tsvector('item ' || gs)
FROM generate_series(1, 200) gs;

CREATE INDEX test_safety_btree ON test_safety_index (i);
CREATE INDEX test_safety_hash ON test_safety_index USING hash (t);
CREATE INDEX test_safety_gist ON test_safety_index USING gist (r);
CREATE INDEX test_safety_gin ON test_safety_index USING gin (ts);
CREATE INDEX test_safety_spgist ON test_safety_index USING spgist (r);
CREATE INDEX test_safety_brin ON test_safety_index USING brin (id);

SELECT
    pg_index_logical_checksum('test_safety_btree'::regclass) IS NOT NULL AS btree_logical,
    pg_index_logical_checksum('test_safety_hash'::regclass) IS NOT NULL AS hash_logical,
    pg_index_logical_checksum('test_safety_gist'::regclass) IS NOT NULL AS gist_logical,
    pg_index_logical_checksum('test_safety_gin'::regclass) IS NOT NULL AS gin_logical,
    pg_index_logical_checksum('test_safety_spgist'::regclass) IS NOT NULL AS spgist_logical,
    pg_index_logical_checksum('test_safety_brin'::regclass) IS NOT NULL AS brin_logical;

SELECT
    pg_index_physical_checksum('test_safety_btree'::regclass) IS NOT NULL AS btree_physical,
    pg_index_physical_checksum('test_safety_hash'::regclass) IS NOT NULL AS hash_physical,
    pg_index_physical_checksum('test_safety_gist'::regclass) IS NOT NULL AS gist_physical,
    pg_index_physical_checksum('test_safety_gin'::regclass) IS NOT NULL AS gin_physical,
    pg_index_physical_checksum('test_safety_spgist'::regclass) IS NOT NULL AS spgist_physical,
    pg_index_physical_checksum('test_safety_brin'::regclass) IS NOT NULL AS brin_physical;

-- Test B: partitioned indexes aggregate their leaf indexes.
CREATE TABLE test_safety_part (
    id integer,
    region text NOT NULL,
    PRIMARY KEY (id, region)
) PARTITION BY LIST (region);

CREATE TABLE test_safety_part_x PARTITION OF test_safety_part FOR VALUES IN ('x');
CREATE INDEX test_safety_part_region ON test_safety_part (region);

SELECT
    pg_index_physical_checksum('test_safety_part_region'::regclass) IS NOT NULL AS partitioned_physical_not_null,
    pg_index_logical_checksum('test_safety_part_region'::regclass) IS NOT NULL AS partitioned_logical_not_null;

-- Clean up.
DROP TABLE test_safety_index;
DROP TABLE test_safety_part;
