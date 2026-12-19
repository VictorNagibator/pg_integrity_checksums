#!/usr/bin/env bash
# Download, build and install the pinned PostgreSQL of a major version on
# Linux, for the setup-postgres action.
#
# Usage: build-postgres.sh <major version> <variant> <prefix>
#
#   plain     -O2, for tests and everything without special needs
#   cassert   -O2 with assertions
#   asan      assertions, AddressSanitizer and UBSan
#   valgrind  assertions, annotated for Valgrind (USE_VALGRIND)
#
# Besides the install, <prefix> gets src/test/perl as tap-perl/ ("make install"
# leaves out modules on old branches) and valgrind.supp.
set -euo pipefail

usage="usage: build-postgres.sh <major version> <variant> <prefix>"
major="${1:?$usage}"
variant="${2:?$usage}"
prefix="${3:?$usage}"
scripts="$(cd "$(dirname "$0")" && pwd)"

ref="$(bash "$scripts/pg-source-ref.sh" "$major")"
cflags="$(bash "$scripts/pg-cflags.sh" "$major")"

options=(
    --enable-tap-tests
    --disable-nls
    --without-icu
    --without-readline
    --without-zlib
    --without-llvm
)
case "$variant" in
    plain)
        options+=(CFLAGS="$cflags -O2 -g")
        ;;
    cassert)
        options+=(--enable-cassert --enable-debug CFLAGS="$cflags -O2")
        ;;
    asan)
        options+=(
            --enable-cassert --enable-debug
            CFLAGS="$cflags -O1 -g -fsanitize=address,undefined -fno-omit-frame-pointer"
            LDFLAGS="-fsanitize=address,undefined"
        )
        # The build runs programs it has just built.
        export ASAN_OPTIONS="detect_leaks=0:abort_on_error=1"
        ;;
    valgrind)
        options+=(
            --enable-cassert --enable-debug
            CFLAGS="$cflags -Og -g" CPPFLAGS="-DUSE_VALGRIND"
        )
        ;;
    *)
        echo "unknown variant: $variant" >&2
        exit 1
        ;;
esac

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
curl -sSfL --retry 3 -o "$work/pg.tar.gz" \
    "https://github.com/postgres/postgres/archive/${ref}.tar.gz"
mkdir "$work/src"
tar -xzf "$work/pg.tar.gz" -C "$work/src" --strip-components=1
cd "$work/src"

if [ "$variant" = asan ]; then
    # ASAN's fake stack makes the stack-depth check ineffective on
    # PostgreSQL 12-17.  This is a sanitizer harness workaround, not a
    # production change.
    if [ "$major" -lt 18 ]; then
        stack_file=src/backend/tcop/postgres.c
    else
        stack_file=src/backend/utils/misc/stack_depth.c
    fi
    sed -i 's/if (stack_depth > max_stack_depth_bytes/if (false \&\& stack_depth > max_stack_depth_bytes/' \
        "$stack_file"
fi

./configure --prefix="$prefix" "${options[@]}"
make -j"$(getconf _NPROCESSORS_ONLN)"
make install
cp -R src/test/perl "$prefix/tap-perl"
cp src/tools/valgrind.supp "$prefix/valgrind.supp"
