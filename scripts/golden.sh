#!/usr/bin/env bash
# scripts/golden.sh - compare checksum values with another revision
#
#   scripts/golden.sh [--allow-changes] [--pg BUILD] [BASE]
#
# Builds BASE (a git revision; default: the merge base with origin/main) and
# the working tree, computes every checksum of test/golden/setup.sql with both,
# serially and with parallel workers, and lists the values that differ.  Both
# read copies of one data directory, so physical checksums are comparable too.
#
# Exit status: 0 when no value changed, 1 when some did (0 with
# --allow-changes), 2 when the comparison could not be made.
#
# --pg and the environment variables PG_CONFIG, JOBS and KEEP are those of
# scripts/dev.sh.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/lib.sh
source "$repo/scripts/lib.sh"

usage() {
    sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p}' "${BASH_SOURCE[0]}"
}

allow=no
base=
while [ "$#" -gt 0 ]; do
    arg="$1"
    shift
    case "$arg" in
        --pg)
            [ "$#" -gt 0 ] || { echo "error: --pg needs a version" >&2; exit 2; }
            PG_CONFIG="$(local_pg_config "$1")" || exit 2
            shift
            ;;
        --allow-changes) allow=yes ;;
        -h | --help) usage; exit 0 ;;
        -*) usage >&2; exit 2 ;;
        *) base="$arg" ;;
    esac
done

# Until the comparison is made, any failure is "could not be made".
changed=no
work=
PGHOST=
cleanup() {
    local status=$?
    if [ -n "$work" ]; then
        stop_cluster "$work/base" "$work/data-base" || true
        stop_cluster "$work/head" "$work/data-head" || true
        if [ "${KEEP:-no}" = yes ]; then
            echo ">>> Kept $work" >&2
        else
            rm -rf "$work"
        fi
    fi
    rm -rf "$PGHOST"
    if [ "$status" -ne 0 ] && [ "$changed" = no ]; then
        exit 2
    fi
}
trap cleanup EXIT

if [ -z "$base" ]; then
    base="$(git -C "$repo" merge-base HEAD origin/main)"
fi
base_commit="$(git -C "$repo" rev-parse --verify "$base^{commit}")"
pg_config="$(find_pg_config)"

work="$(mktemp -d "${TMPDIR:-/tmp}/pgics-golden.XXXXXX")"
PGHOST="$(mktemp -d /tmp/pgics-sock.XXXXXX)"
export PGHOST PGPORT=5432 PGUSER=postgres PGDATABASE=postgres PGCLIENTENCODING=UTF8
unset PGSERVICE PGOPTIONS PGPASSWORD PGHOSTADDR

echo ">>> Base: $(git -C "$repo" log -1 --format='%h %s' "$base_commit")"
echo ">>> Building both for $("$pg_config" --version)"
mkdir "$work/src-base"
git -C "$repo" archive "$base_commit" | tar -C "$work/src-base" -xf -
copy_sources "$repo" "$work/src-head"
for side in base head; do
    copy_install "$pg_config" "$work/$side"
    build_extension "$work/src-$side" "$work/$side"
done

# run SIDE FILE - run a script of test/golden with the psql of that build.
run() {
    "$work/$1/bin/psql" -X -q -f "$repo/test/golden/$2"
}

echo ">>> Creating the data"
# Page checksums are only the default since PostgreSQL 18.
init_cluster "$work/base" "$work/data-base" --data-checksums
# Nothing but the scans may touch the pages.
echo "autovacuum = off" >>"$work/data-base/postgresql.conf"
start_cluster "$work/base" "$work/data-base"
run base setup.sql >/dev/null
stop_cluster "$work/base" "$work/data-base"
cp -a "$work/data-base" "$work/data-head"

for side in base head; do
    echo ">>> Computing checksums: $side"
    start_cluster "$work/$side" "$work/data-$side"
    "$work/$side/bin/psql" -X -q -v ON_ERROR_STOP=1 \
        -c "SET client_min_messages = warning" \
        -c "ALTER EXTENSION pg_integrity_checksums UPDATE"
    run "$side" run.sql >"$work/$side.tsv"
    stop_cluster "$work/$side" "$work/data-$side"
done

# A case that fails with the new build tests nothing.
if grep -P '\tERROR ' "$work/head.tsv"; then
    die "these cases fail: fix the change, or test/golden/run.sql"
fi

# A function or an overload that BASE does not have (undefined_function) is
# new, not changed.
awk -F '\t' '
    NR == FNR { base[$1] = $2; next }
    base[$1] == "ERROR 42883" { new++; next }
    { compared++ }
    base[$1] != $2 { print "  " $1 ": " base[$1] " -> " $2; changed++ }
    END {
        printf "%d values compared, %d changed, %d new\n", compared, changed, new
        exit (compared == 0) ? 2 : (changed > 0) ? 1 : 0
    }' "$work/base.tsv" "$work/head.tsv" >"$work/report" && status=0 || status=$?
cat "$work/report"
[ "$status" -le 1 ] || exit 2

if [ "$status" -eq 1 ]; then
    changed=yes
    if [ "$allow" = no ]; then
        exit 1
    fi
fi
