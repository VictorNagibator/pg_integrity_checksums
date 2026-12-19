#!/usr/bin/env bash
# scripts/lint.sh - the quick checks of CI, without a server (also: make lint)
#
#   scripts/lint.sh              every check below except govulncheck
#   scripts/lint.sh CHECK...     these checks
#
#   whitespace   no tabs or trailing whitespace in src/
#   typos        spell check (.typos.toml)
#   metadata     version files agree (control file, META.json, Changes, sql/)
#   workflows    actionlint on .github/workflows
#   gofmt, vet, staticcheck, govulncheck
#                the Go CLI in cli/
#
# Every check runs even when an earlier one fails.  Without arguments, a check
# whose tool is missing is skipped with a message; a check asked for by name
# fails then.  The first run downloads the Go tools.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

STATICCHECK=honnef.co/go/tools/cmd/staticcheck@2026.2.2
GOVULNCHECK=golang.org/x/vuln/cmd/govulncheck@v1.11.0

# Status of a check that cannot run here.
MISSING=99

need() {
    command -v "$1" >/dev/null || { echo "$1 is not installed"; return "$MISSING"; }
}

check_whitespace() {
    local status=0
    if grep -nP '\t' src/*.c src/*.h; then
        echo "indent C sources with 4 spaces, not tabs"
        status=1
    fi
    if grep -nP '[ \t]+$' src/*.c src/*.h; then
        echo "remove trailing whitespace from C sources"
        status=1
    fi
    return "$status"
}

# CI runs the action pinned in style.yml; use the same version here.
check_typos() {
    local version
    version="$(sed -n 's/.*crate-ci\/typos@.* # v//p' .github/workflows/style.yml)"
    if command -v typos >/dev/null; then
        typos
    elif command -v uvx >/dev/null; then
        uvx "typos@$version"
    elif command -v pipx >/dev/null; then
        pipx run "typos==$version"
    else
        echo "typos is not installed (pip install typos==$version, or install uv or pipx)"
        return "$MISSING"
    fi
}

check_metadata() {
    need python3 || return
    python3 .github/scripts/check_release_metadata.py
}

check_workflows() {
    local version
    if command -v actionlint >/dev/null; then
        actionlint
    else
        need go || return
        version="$(sed -n 's/.*releases\/download\/\(v[0-9.]*\)\/actionlint_.*/\1/p' .github/workflows/actionlint.yml)"
        go run "github.com/rhysd/actionlint/cmd/actionlint@$version"
    fi
}

check_gofmt() {
    local unformatted
    need gofmt || return
    unformatted="$(gofmt -l cli)" || return
    if [ -n "$unformatted" ]; then
        echo "run gofmt -w on:"
        echo "$unformatted"
        return 1
    fi
}

check_vet() {
    need go || return
    (cd cli && go vet ./...)
}

check_staticcheck() {
    need go || return
    (cd cli && go run "$STATICCHECK" ./...)
}

check_govulncheck() {
    need go || return
    (cd cli && go run "$GOVULNCHECK" ./...)
}

asked=yes
if [ "$#" -eq 0 ]; then
    asked=no
    set -- whitespace typos metadata workflows gofmt vet staticcheck
fi
for check in "$@"; do
    if ! declare -F "check_$check" >/dev/null; then
        sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p}' "$0" >&2
        exit 2
    fi
done

failed=()
for check in "$@"; do
    status=0
    output="$("check_$check" 2>&1)" || status=$?
    if [ "$status" -eq 0 ]; then
        echo "ok       $check"
    elif [ "$status" -eq "$MISSING" ] && [ "$asked" = no ]; then
        echo "SKIPPED  $check: $output"
    else
        echo "FAILED   $check"
        echo "$output"
        failed+=("$check")
        if [ "${GITHUB_ACTIONS:-}" = true ]; then
            echo "::error::$check failed, run scripts/lint.sh $check"
        fi
    fi
done

[ "${#failed[@]}" -eq 0 ]
