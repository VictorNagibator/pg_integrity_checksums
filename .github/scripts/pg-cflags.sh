#!/usr/bin/env bash
# Print the CFLAGS to build a PostgreSQL branch from source with a current
# GCC (ubuntu-26.04 ships GCC 15, MSYS2 GCC 16).
#
#   CFLAGS="$(bash .github/scripts/pg-cflags.sh 12) -O2"
#
# - GCC 15 defaults to C23, where bool is a keyword; PostgreSQL 12-16 still
#   define "typedef unsigned char bool" in some configurations, so every
#   branch is built as C17.
# - GCC 14 turned several warnings (implicit function declarations,
#   incompatible pointer types, int conversion) into errors.  PostgreSQL 12
#   and 13 predate that, so they stay warnings there.
#
# Usage: pg-cflags.sh <major version>
set -euo pipefail
major="${1:?usage: pg-cflags.sh <major version>}"

flags="-std=gnu17"
case "$major" in
	12|13)
		flags="$flags -Wno-error=implicit-function-declaration -Wno-error=incompatible-pointer-types -Wno-error=int-conversion"
		;;
esac
echo "$flags"
