#!/usr/bin/env bash
# Wait until the CI of a tagged commit has finished, then fail if it did not
# pass.  Release workflows run this before they publish anything.
#
# Only runs started by a push to main count, so a tag on a commit that is not
# on main is rejected.  Two things must hold:
#
#   1. every workflow that ran for the tagged commit succeeded;
#   2. so did the newest run of each workflow in REQUIRED, on the tagged
#      commit or the nearest ancestor that has one.  The workflows use path
#      filters, so a commit without a run changed nothing the workflow tests
#      (for example a release of the CLI, tagged for the extension as well).
#
# Environment:
#   REPO           owner/name                         (required)
#   SHA            tagged commit                      (required)
#   REQUIRED       workflow files, space separated    (required)
#   GH_TOKEN       token with actions:read            (required by gh)
#   INITIAL_DELAY  seconds before the first poll      (default: 30)
#   INTERVAL       seconds between polls              (default: 30)
set -euo pipefail

: "${REPO:?REPO is required}"
: "${SHA:?SHA is required}"
: "${REQUIRED:?REQUIRED is required}"
INITIAL_DELAY="${INITIAL_DELAY:-30}"
INTERVAL="${INTERVAL:-30}"

# Prints name, status, conclusion and URL of the runs to look at.  A re-run
# keeps its run and replaces the conclusion.
runs_to_check() {
    local workflow fields='[.name, .status, (.conclusion // "none"), .html_url] | @tsv'
    gh api "repos/$REPO/actions/runs?head_sha=$SHA&branch=main&event=push&per_page=100" \
        --jq ".workflow_runs[] | $fields"
    for workflow in $REQUIRED; do
        gh api "repos/$REPO/actions/workflows/$workflow/runs?branch=main&event=push&per_page=100" --jq "
            .workflow_runs as \$runs
            | first(${commits}[] as \$c | \$runs[] | select(.head_sha == \$c))
              // {name: \"$workflow\", status: \"completed\", conclusion: \"no run found\", html_url: \"\"}
            | $fields"
    done
}

# A tag pushed together with main: let the workflows of that push register.
sleep "$INITIAL_DELAY"

if [ "$(gh api "repos/$REPO/actions/runs?head_sha=$SHA&branch=main&event=push" --jq .total_count)" -eq 0 ]; then
    echo "::error::no CI run of a push to main for $SHA: tag a commit of main"
    exit 1
fi

# The tagged commit and its ancestors, newest first.
commits="$(gh api "repos/$REPO/commits?sha=$SHA&per_page=100" --jq '[.[].sha]')"

while :; do
    runs="$(runs_to_check | sort -u)"
    pending="$(awk -F '\t' '$2 != "completed"' <<<"$runs")"
    [ -n "$pending" ] || break
    echo "$(date -u +%H:%M:%S) waiting for:"
    awk -F '\t' '{ print "  - " $1 " (" $2 ")" }' <<<"$pending"
    sleep "$INTERVAL"
done

awk -F '\t' '{ print "  " toupper($3) "  " $1 "  " $4 }' <<<"$runs"
failed="$(awk -F '\t' '$3 != "success" && $3 != "skipped" && $3 != "neutral" { print $1 ": " $3 " " $4 }' <<<"$runs")"
if [ -n "$failed" ]; then
    while IFS= read -r line; do
        echo "::error::$line"
    done <<<"$failed"
    echo "Nothing was published.  Re-run the failed workflow, then the failed jobs of this one; if the code is at fault, fix it on main and tag that commit instead."
    exit 1
fi
echo "CI of $SHA passed."
