#!/usr/bin/env bash
# action.sh - the steps of the GitHub action in action.yml
#
#   action.sh resolve    which release to download; none: build from source
#   action.sh download   download the binary of $TAG and check its signature
#   action.sh build      build the CLI from this checkout
#   action.sh run        run it with the inputs of the action
#
# Inputs come in the environment, never as text pasted into a script.
set -euo pipefail

repository=VictorNagibator/pg_integrity_checksums
bin="$RUNNER_TEMP/pg_integrity_checksums${EXE:-}"

die() {
    echo "::error::$*"
    exit 1
}

# The name of the release asset for this runner, or nothing.
asset() {
    local os arch ext=""
    case "$RUNNER_OS" in
        Linux) os=linux ;;
        macOS) os=darwin ;;
        Windows) os=windows ext=.exe ;;
        *) return 0 ;;
    esac
    case "$RUNNER_ARCH" in
        X64) arch=amd64 ;;
        ARM64) arch=arm64 ;;
        *) return 0 ;;
    esac
    [ "$os-$arch" != windows-arm64 ] || return 0
    echo "pg_integrity_checksums-$1-$os-$arch$ext"
}

resolve() {
    local tag="$INPUT_VERSION"
    if [ "$tag" = source ]; then
        tag=""
    elif [ -n "$tag" ]; then
        [[ "$tag" == cli-v* ]] || tag="cli-v${tag#v}"
        [[ "$tag" =~ ^cli-v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] ||
            die "invalid version '$INPUT_VERSION' (want X.Y.Z or source)"
        [ -n "$(asset "$tag")" ] ||
            die "no release binary for $RUNNER_OS $RUNNER_ARCH; use version: source"
    elif [ "${ACTION_REPOSITORY:-}" = "$repository" ] &&
         [[ "${ACTION_REF:-}" =~ ^cli-v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] &&
         [ -n "$(asset "$ACTION_REF")" ]; then
        # Used as ...@cli-vX.Y.Z: that release has the binary of this source.
        tag="$ACTION_REF"
    fi
    echo "tag=$tag" >> "$GITHUB_OUTPUT"
}

download() {
    local name url dir
    name="$(asset "$TAG")"
    url="https://github.com/$repository/releases/download/$TAG"
    dir="$(mktemp -d "$RUNNER_TEMP/pgics.XXXXXX")"
    cd "$dir"
    local file
    for file in "$name" SHA256SUMS SHA256SUMS.bundle; do
        curl -fsSL --retry 3 -o "$file" "$url/$file" || die "cannot download $url/$file"
    done
    cosign verify-blob --bundle SHA256SUMS.bundle \
        --certificate-identity "https://github.com/$repository/.github/workflows/cli-release.yml@refs/tags/$TAG" \
        --certificate-oidc-issuer https://token.actions.githubusercontent.com \
        SHA256SUMS || die "the signature of $TAG is not valid"

    # One line, by exact name: --ignore-missing would accept a list without it.
    awk -v n="$name" '{ f = $2; sub(/^\*/, "", f) } f == n' SHA256SUMS > sum
    [ "$(wc -l < sum)" -eq 1 ] || die "SHA256SUMS does not list $name"
    if command -v sha256sum > /dev/null; then
        sha256sum -c sum
    else
        shasum -a 256 -c sum
    fi || die "the checksum of $name does not match"
    install -m 0755 "$name" "$bin"
}

build() {
    cd "$(dirname "${BASH_SOURCE[0]}")"
    go build -trimpath -o "$bin" ./cmd/pg_integrity_checksums
}

run() {
    local args=("$INPUT_COMMAND" --format "$INPUT_FORMAT") line
    case "$INPUT_COMMAND" in
        verify)
            [ -n "$INPUT_BASELINE" ] || die "verify needs the input baseline"
            [ -z "$INPUT_SOURCE$INPUT_TARGET" ] || die "source and target are inputs of command: compare"
            args+=(--baseline "$INPUT_BASELINE" --fail-on "$INPUT_FAIL_ON")
            if [ -n "$INPUT_DSN" ]; then args+=(--dsn "$INPUT_DSN"); fi
            if [ "$INPUT_CHANGED_SINCE" = true ]; then args+=(--changed-since); fi
            ;;
        compare)
            [ -n "$INPUT_SOURCE" ] && [ -n "$INPUT_TARGET" ] || die "compare needs the inputs source and target"
            [ -z "$INPUT_BASELINE$INPUT_DSN" ] || die "baseline and dsn are inputs of command: verify"
            args+=(--source "$INPUT_SOURCE" --target "$INPUT_TARGET")
            case "$INPUT_FAIL_ON" in
                any) ;;
                none) args+=(--no-fail) ;;
                *) die "fail_on of command: compare is any or none" ;;
            esac
            ;;
        *) die "invalid command '$INPUT_COMMAND' (want verify or compare)" ;;
    esac
    if [ -n "$INPUT_OUTPUT" ]; then args+=(--output "$INPUT_OUTPUT"); fi
    if [ "$INPUT_QUIET" = true ]; then args+=(--quiet); fi
    # One argument per line, so that values may hold spaces.
    while IFS= read -r line; do
        line="${line%$'\r'}"
        if [ -n "$line" ]; then args+=("$line"); fi
    done <<< "$INPUT_ARGS"
    exec "$bin" "${args[@]}"
}

case "${1:-}" in
    resolve|download|build|run) "$1" ;;
    *) die "usage: action.sh resolve|download|build|run" ;;
esac
