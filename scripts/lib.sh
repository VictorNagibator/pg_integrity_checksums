# shellcheck shell=bash
# scripts/lib.sh - private PostgreSQL installs and throwaway clusters
#
# Sourced by the scripts next to it.  Nothing here writes to the PostgreSQL
# install that PG_CONFIG names, needs sudo or uses a TCP port: an install tree
# is relocatable, so the extension is installed into a copy of it, and the
# cluster listens only on a socket in its own directory.

die() {
    echo "error: $*" >&2
    exit 1
}

# local_pg_config BUILD - pg_config of a build in .tools/pg<BUILD>, where BUILD
# is a major version or <major>-<variant>.  .tools/ is ignored by git and kept
# in the main checkout only, so a worktree uses the one there.
local_pg_config() {
    local build="$1" major variant common prefix
    [[ "$build" =~ ^[0-9]+(-[a-z]+)?$ ]] ||
        die "--pg takes a major version or <major>-<variant>, such as 12 or 19-cassert"
    major="${build%%-*}"
    variant=plain
    if [ "$build" != "$major" ]; then variant="${build#*-}"; fi
    common="$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --path-format=absolute --git-common-dir)"
    prefix="$(dirname "$common")/.tools/pg$build"
    [ -x "$prefix/bin/pg_config" ] ||
        die "no PostgreSQL in $prefix; build it with: bash .github/scripts/build-postgres.sh $major $variant $prefix"
    echo "$prefix/bin/pg_config"
}

# Path of the pg_config to use: $PG_CONFIG, the one on PATH, or the default of
# run_tests.sh.
find_pg_config() {
    local found="${PG_CONFIG:-$(command -v pg_config || echo "$HOME/postgres-custom/bin/pg_config")}"
    [ -x "$found" ] || die "no pg_config at $found: set PG_CONFIG"
    echo "$found"
}

# copy_install PG_CONFIG DEST - copy the install tree PG_CONFIG belongs to.
copy_install() {
    local pg_config="$1" dest="$2" prefix dir
    prefix="$(dirname "$("$pg_config" --bindir)")"
    for dir in "$("$pg_config" --pkglibdir)" "$("$pg_config" --sharedir)" \
        "$("$pg_config" --includedir-server)"; do
        case "$dir" in
            "$prefix"/*) ;;
            *) die "$pg_config: $dir is outside $prefix, so the install cannot be copied (Debian and Ubuntu packages are laid out this way); use a PostgreSQL built from source" ;;
        esac
    done
    cp -a "$prefix" "$dest"
}

# copy_sources REPO DEST - copy the working tree as it is now: uncommitted and
# new files included, ignored ones (objects of other builds) left out.
copy_sources() {
    local repo="$1" dest="$2"
    mkdir -p "$dest"
    (
        cd "$repo"
        git ls-files -z --cached --others --exclude-standard |
            while IFS= read -r -d '' file; do
                # A tracked file deleted in the working tree is still listed.
                if [ -e "$file" ]; then printf '%s\0' "$file"; fi
            done |
            tar --null -T - -cf -
    ) | tar -C "$dest" -xf -
}

# build_extension SRC INSTALL - build SRC and install it into a copied install.
build_extension() {
    local src="$1" install="$2" log="$1.build.log"
    if ! {
        make -C "$src" PG_CONFIG="$install/bin/pg_config" with_llvm=no \
            -j"${JOBS:-$(getconf _NPROCESSORS_ONLN)}" &&
            make -C "$src" PG_CONFIG="$install/bin/pg_config" with_llvm=no install
    } >"$log" 2>&1; then
        cat "$log" >&2
        die "building the extension failed"
    fi
    # Warnings do not fail the build, but should not go unnoticed.
    grep -E 'warning:' "$log" >&2 || true
}

# init_cluster INSTALL DATADIR [INITDB OPTION...]
init_cluster() {
    local install="$1" data="$2"
    shift 2
    "$install/bin/initdb" -D "$data" -U postgres -A trust -E UTF8 --locale=C --no-sync "$@" >"$data.initdb.log" 2>&1 ||
        { cat "$data.initdb.log" >&2; die "initdb failed"; }
}

# start_cluster INSTALL DATADIR - start the server, with its socket in
# $PGHOST, which the caller sets to a short path (a socket path is limited to
# about 100 bytes).
start_cluster() {
    "$1/bin/pg_ctl" -D "$2" -l "$2.log" -w \
        -o "-c listen_addresses='' -c unix_socket_directories='$PGHOST' -c port=$PGPORT -c fsync=off" \
        start >/dev/null || { cat "$2.log" >&2; die "the server did not start"; }
}

# stop_cluster INSTALL DATADIR - stop the server if it is running.
stop_cluster() {
    if [ -f "$2/postmaster.pid" ]; then
        "$1/bin/pg_ctl" -D "$2" -m fast -w stop >/dev/null
    fi
}
