#!/usr/bin/env bash
# scripts/dev.sh - build the working tree and test it on a throwaway server
#
#   scripts/dev.sh                          every regression test
#   scripts/dev.sh types fnv64              these regression tests
#   scripts/dev.sh test/t/008_strict.pl     this TAP test
#   scripts/dev.sh --tap                    every regression and TAP test
#   scripts/dev.sh --psql                   no tests: psql with the extension
#   scripts/dev.sh --pg 12 [...]            with the build in .tools/pg12
#   scripts/dev.sh --pg 19-cassert [...]    with the one in .tools/pg19-cassert
#
# Needs no sudo and no running server, and leaves the PostgreSQL install and
# the working tree alone: everything happens in a temporary directory, which is
# removed at the end, or kept when a test fails.
#
# Environment:
#   PG_CONFIG     PostgreSQL to test with (default: pg_config on PATH, then
#                 ~/postgres-custom/bin/pg_config)
#   TAP_PERL_DIR  src/test/perl of the matching PostgreSQL source, for TAP
#                 tests with an install built without --enable-tap-tests
#                 (default: tap-perl/ of the install, if it is there)
#   JOBS          build parallelism (default: number of CPUs)
#   KEEP          set to "yes" to keep the temporary directory
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=scripts/lib.sh
source "$repo/scripts/lib.sh"

usage() {
    sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p}' "${BASH_SOURCE[0]}"
}

regress=()
tap=()
all_tap=no
psql=no
while [ "$#" -gt 0 ]; do
    arg="$1"
    shift
    case "$arg" in
        --pg)
            [ "$#" -gt 0 ] || die "--pg needs a version"
            PG_CONFIG="$(local_pg_config "$1")"
            shift
            ;;
        --tap) all_tap=yes ;;
        --psql) psql=yes ;;
        -h | --help) usage; exit 0 ;;
        -*) usage >&2; exit 2 ;;
        *.pl)
            [ -f "$repo/$arg" ] || die "no TAP test $arg"
            tap+=("$arg")
            ;;
        *)
            [ -f "$repo/test/sql/$arg.sql" ] || die "no regression test test/sql/$arg.sql"
            regress+=("$arg")
            ;;
    esac
done

pg_config="$(find_pg_config)"

work="$(mktemp -d "${TMPDIR:-/tmp}/pgics-dev.XXXXXX")"
PGHOST="$(mktemp -d /tmp/pgics-sock.XXXXXX)"
export PGHOST PGPORT=5432 PGUSER=postgres PGDATABASE=postgres
unset PGSERVICE PGOPTIONS PGPASSWORD PGHOSTADDR

cleanup() {
    local status=$?
    stop_cluster "$work/pg" "$work/data" || true
    rm -rf "$PGHOST"
    if [ "${KEEP:-no}" = yes ] || [ "$status" -ne 0 ]; then
        echo ">>> Kept $work (sources and test output in src/, server log in data.log)" >&2
    else
        rm -rf "$work"
    fi
}
trap cleanup EXIT

echo ">>> Building for $("$pg_config" --version)"
copy_install "$pg_config" "$work/pg"
copy_sources "$repo" "$work/src"
build_extension "$work/src" "$work/pg"
init_cluster "$work/pg" "$work/data"
start_cluster "$work/pg" "$work/data"
export PATH="$work/pg/bin:$PATH"

if [ "$psql" = yes ]; then
    psql -X -q -c "CREATE EXTENSION pg_integrity_checksums"
    psql || true
    exit 0
fi

args=(PG_CONFIG="$work/pg/bin/pg_config" with_llvm=no)
if [ "${#regress[@]}" -gt 0 ]; then
    args+=(REGRESS="${regress[*]}")
elif [ "${#tap[@]}" -gt 0 ]; then
    args+=(REGRESS=)
fi
if [ "$all_tap" = yes ] || [ "${#tap[@]}" -gt 0 ]; then
    pgxs_mk="$("$work/pg/bin/pg_config" --pgxs)" # .../pgxs/src/makefiles/pgxs.mk
    perl_dir="${pgxs_mk%/makefiles/pgxs.mk}/test/perl"
    # Left by .github/scripts/build-postgres.sh.
    if [ -d "$work/pg/tap-perl" ]; then perl_dir="$work/pg/tap-perl"; fi
    perl_dir="${TAP_PERL_DIR:-$perl_dir}"
    [ -d "$perl_dir" ] ||
        die "$pg_config was built without --enable-tap-tests: set TAP_PERL_DIR to src/test/perl of its source"
    args+=(enable_tap_tests=yes PROVE=prove PROVE_FLAGS="-I $perl_dir")
    if [ "$all_tap" = no ]; then
        args+=(PROVE_TESTS="${tap[*]}")
    fi
fi

if ! make -C "$work/src" installcheck "${args[@]}"; then
    if [ -f "$work/src/regression.diffs" ]; then
        cat "$work/src/regression.diffs"
    fi
    exit 1
fi
