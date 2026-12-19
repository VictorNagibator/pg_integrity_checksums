#!/usr/bin/env python3
"""Claude Code PreToolUse hook: run the local checks before a `git push`.

Runs scripts/lint.sh, and scripts/golden.sh when src/ or third_party/ differs
from main.  A failed lint blocks the push.  Changed checksum values can be
intended (see "Compatibility rules" in AGENTS.md), so the user is asked.
"""
import json
import re
import subprocess
import sys

# `git push` at the start of a command, also after options such as -C DIR.
PUSH = re.compile(r"(?:^|[;&|(\n])\s*git(?:\s+-[cC]\s+\S+|\s+--?[\w=./-]+)*\s+push\b")


def run(*args, cwd):
    return subprocess.run(
        args, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT
    )


def decide(decision, reason):
    print(json.dumps({"hookSpecificOutput": {
        "hookEventName": "PreToolUse",
        "permissionDecision": decision,
        "permissionDecisionReason": reason,
    }}))
    sys.exit(0)


def main():
    event = json.load(sys.stdin)
    if not PUSH.search(event.get("tool_input", {}).get("command", "")):
        return
    # The checkout the command runs in, which can be a worktree.
    top = run("git", "rev-parse", "--show-toplevel", cwd=event["cwd"])
    if top.returncode != 0:
        return
    repo = top.stdout.strip()

    lint = run("scripts/lint.sh", cwd=repo)
    if lint.returncode != 0:
        decide("deny", "scripts/lint.sh failed, fix this before pushing:\n" + lint.stdout)

    base = run("git", "merge-base", "HEAD", "origin/main", cwd=repo)
    if base.returncode == 0:
        diff = run("git", "diff", "--quiet", base.stdout.strip(), "--",
                   "src", "third_party", cwd=repo)
        if diff.returncode == 0:
            return
    golden = run("scripts/golden.sh", cwd=repo)
    if golden.returncode != 0:
        what = ("checksum values changed" if golden.returncode == 1
                else "the golden values could not be compared")
        lines = golden.stdout.splitlines()
        if len(lines) > 30:
            # The summary is the last line.
            lines = lines[:25] + ["  ..."] + lines[-4:]
        decide("ask", f"scripts/golden.sh: {what}. Push anyway?\n" + "\n".join(lines))


main()
