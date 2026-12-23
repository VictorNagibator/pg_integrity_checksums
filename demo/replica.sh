#!/usr/bin/env bash
# demo/replica.sh - record the values shown by the diagram on the home page
#
#   demo/replica.sh                   with pg_config on PATH
#   demo/replica.sh --pg 18           with the build in .tools/pg18
#
# Builds the working tree, creates a "source" and a "replica" database that
# hold the same eight rows in a different physical order, applies every
# scenario of the diagram to a fresh copy of the replica, and writes what the
# checksum functions return to docs/javascripts/replica-demo-data.js.  Then it
# prints the bucket and row checksums quoted in docs/index.md.
#
# Logical values are the same in every run; physical ones contain transaction
# IDs and file numbers and may differ.  Needs no sudo and no running server.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/lib.sh
source "$repo/scripts/lib.sh"

out="$repo/docs/javascripts/replica-demo-data.js"
if [ "${1:-}" = --pg ]; then
    [ "$#" -gt 1 ] || die "--pg needs a version"
    PG_CONFIG="$(local_pg_config "$2")"
fi
pg_config="$(find_pg_config)"

work="$(mktemp -d "${TMPDIR:-/tmp}/pgics-replica.XXXXXX")"
PGHOST="$(mktemp -d /tmp/pgics-sock.XXXXXX)"
export PGHOST PGPORT=5432 PGUSER=postgres
unset PGSERVICE PGOPTIONS PGPASSWORD PGHOSTADDR PGDATABASE
cleanup() {
    stop_cluster "$work/pg" "$work/data" || true
    rm -rf "$PGHOST" "$work"
}
trap cleanup EXIT

copy_install "$pg_config" "$work/pg"
copy_sources "$repo" "$work/src"
build_extension "$work/src" "$work/pg"
init_cluster "$work/pg" "$work/data" --data-checksums
start_cluster "$work/pg" "$work/data"
export PATH="$work/pg/bin:$PATH"

sql() { psql -X -q -At -v ON_ERROR_STOP=1 -d "$@"; }

rows="(1,'Ada',120.00),(2,'Grace',75.50),(3,'Edsger',310.00),(4,'Barbara',42.90),
      (5,'Donald',99.99),(6,'Tony',18.25),(7,'Leslie',560.00),(8,'Radia',205.10)"
version="$(sql postgres -c 'SHOW server_version')"
for db in source replica; do
    sql postgres -c "CREATE DATABASE $db"
    sql "$db" -c "CREATE EXTENSION pg_integrity_checksums" \
        -c "CREATE TABLE orders (id int PRIMARY KEY, customer text NOT NULL,
              amount numeric(10,2) NOT NULL) WITH (autovacuum_enabled = off)"
done
sql source -c "INSERT INTO orders VALUES $rows"
# The replica: another order, spread over three blocks between deleted rows.
sql replica <<SQL
CREATE TEMP TABLE r (id int, customer text, amount numeric(10,2));
INSERT INTO r VALUES $rows;
DO \$\$
DECLARE i int; o int[] := ARRAY[6,2,7,4,1,8,3,5];
BEGIN
    FOR i IN 1..8 LOOP
        INSERT INTO orders SELECT 100 + 58 * i + g, 'filler', 0 FROM generate_series(1, 58) g;
        INSERT INTO orders SELECT * FROM r WHERE id = o[i];
    END LOOP;
END \$\$;
DELETE FROM orders WHERE id > 100;
SQL
for db in source replica; do sql "$db" -c 'VACUUM orders' -c 'CHECKPOINT'; done
file="$(sql replica -c "SELECT pg_relation_filepath('orders')")"
stop_cluster "$work/pg" "$work/data"
mv "$work/data" "$work/base"

# checksum DB FUNCTION-CALL - its value, or the error up to the block number
checksum() {
    local value
    if value="$(sql "$1" -c "SELECT $2" 2>&1)"; then
        echo "$value"
    else
        sed -n 's/^ERROR:  \(invalid page in block [0-9]*\).*/ERROR: \1/p' <<<"$value"
    fi
}

# record NAME DB - one line of the data file.  The rows of a damaged table
# cannot be read, so they are left out.
record() {
    local rows=null
    if [ "$1" != damage ]; then
        rows="$(sql "$2" -c "SELECT json_agg(json_build_array(id, customer, amount::text,
            (ctid::text::point)[0]::int, (ctid::text::point)[1]::int) ORDER BY ctid) FROM orders" |
            tr -d '\n')"
    fi
    printf '  "%s": {\n    "logical": "%s",\n    "physical": "%s",\n    "pages": %s,\n    "rows": %s\n  }' "$1" \
        "$(checksum "$2" "pg_table_logical_checksum('orders'::regclass)")" \
        "$(checksum "$2" "pg_table_physical_checksum('orders'::regclass, false)")" \
        "$(sql "$2" -c "SELECT json_agg(status ORDER BY blkno)
            FROM pg_relation_page_checksum_status('orders', 'main', true)")" \
        "$rows"
}

{
    echo "// Written by demo/replica.sh, do not edit."
    echo "window.replicaDemo = {"
    echo "  \"version\": \"$version\","
    first=yes
    for name in source start vacuum rollback update lose damage; do
        rm -rf "$work/data"
        cp -a "$work/base" "$work/data"
        if [ "$name" = damage ]; then
            python3 - "$work/data/$file" <<'PY'
import sys

with open(sys.argv[1], "r+b") as f:
    offset = f.read().index(b"Barbara")
    f.seek(offset)
    f.write(b"C")
PY
        fi
        start_cluster "$work/pg" "$work/data"
        db=replica
        case "$name" in
            source) db=source ;;
            vacuum) sql replica -c 'VACUUM FULL orders' ;;
            rollback) sql replica -c 'BEGIN; DELETE FROM orders WHERE id = 5; ROLLBACK' ;;
            update) sql replica -c 'UPDATE orders SET amount = 24.90 WHERE id = 4' ;;
            lose) sql replica -c 'DELETE FROM orders WHERE id = 7' ;;
        esac
        if [ "$name" != damage ]; then sql replica -c CHECKPOINT; fi
        [ "$first" = yes ] || echo ","
        first=no
        record "$name" "$db"
        if [ "$name" = update ]; then
            for db in source replica; do
                echo "--- $db"
                sql "$db" -c "SELECT bucket, encode(checksum, 'hex') FROM pg_table_bucket_checksums('orders', 4)"
                sql "$db" -c "SELECT key, encode(row_checksum, 'hex')
                    FROM pg_table_row_checksums('orders', 4, ARRAY[2]) ORDER BY key"
            done >"$work/buckets"
        fi
        stop_cluster "$work/pg" "$work/data"
    done
    echo
    echo "};"
} >"$work/data.js"
cp "$work/data.js" "$out"
echo "Wrote ${out#"$repo"/}; checksums for docs/index.md, after the update:"
cat "$work/buckets"
