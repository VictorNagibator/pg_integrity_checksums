# Contributing

Thanks for taking the time to contribute to `pg_integrity_checksums`.

## Reporting bugs and requesting features

Use the GitHub issue templates. For security issues, follow
[SECURITY.md](SECURITY.md) and do not open a public issue.

## Development

Requirements:

- PostgreSQL 12 or newer with server headers;
- PGXS;
- a C compiler;
- Perl and `IPC::Run` for the TAP tests;
- Go (the version in `cli/go.mod`) for the CLI;
- Python 3 for the documentation site.

The repository contains:

| Path | What |
|---|---|
| `src/` | the extension's C sources |
| `sql/`, `*.control` | install and upgrade scripts, control file |
| `test/sql/`, `test/expected/` | regression tests |
| `test/t/` | TAP tests |
| `third_party/` | vendored code (xxHash) |
| `bench/` | benchmark for performance changes |
| `cli/` | the Go CLI and the GitHub Action (`cli/action.yml`) |
| `docs/`, `mkdocs.yml` | the documentation site |
| `docker/` | the PostgreSQL image with the extension |
| `scripts/` | helpers for local development |
| `demo/` | the recorded terminal demo in the README |
| `.github/` | workflows, release scripts, templates, this guide, the security policy and the code of conduct |

Build and install:

```bash
make PG_CONFIG=/path/to/pg_config
make PG_CONFIG=/path/to/pg_config install
```

The shortest way to test a change is `scripts/dev.sh`.  It needs neither
`sudo` nor a running server: it installs the extension into a temporary copy of
the PostgreSQL install, starts a temporary cluster there and removes both at
the end (see [Testing](../docs/testing.md#throwaway-server)):

```bash
scripts/dev.sh                  # every regression test
scripts/dev.sh types fnv64      # these tests
scripts/dev.sh --tap            # regression and TAP tests
```

To do the same by hand, run the regression tests against a running PostgreSQL
instance:

```bash
make PG_CONFIG=/path/to/pg_config installcheck
```

Run the TAP suite:

```bash
make PG_CONFIG=/path/to/pg_config installcheck \
     enable_tap_tests=yes PROVE=prove
```

Use `PG_CONFIG` for non-default PostgreSQL installations. If the test server
is not on the default socket or port, set `PGHOST`, `PGPORT`, and `PGUSER`
for `make installcheck`.  `run_tests.sh` builds, installs, starts a server if
needed and runs the suite in one go.

Test the CLI:

```bash
cd cli
go test ./...
go vet ./...
```

Run the quick checks of CI (C whitespace, spelling, release metadata,
workflows, `gofmt`, `go vet`, `staticcheck`) before pushing:

```bash
make lint                       # or scripts/lint.sh CHECK... for some of them
```

To run them on every push, make them a Git hook:

```bash
printf '#!/bin/sh\nexec scripts/lint.sh\n' > .git/hooks/pre-push
chmod +x .git/hooks/pre-push
```

Preview the documentation site at http://127.0.0.1:8000:

```bash
python3 -m venv .venv && . .venv/bin/activate
pip install --require-hashes -r requirements-docs.txt
mkdocs serve        # CI runs: mkdocs build --strict
```

The Makefile turns on PGXS header dependency tracking (`.deps/`), so a
change to `checksum_internal.h` rebuilds every module that includes it.  Run
`make clean` after switching to another `PG_CONFIG`, since objects built
against one server's headers must not be linked for another.

For changes to a hot path, compare the old and the new build with the
benchmark in `bench/` (see [Testing](../docs/testing.md#benchmark)).  It also
prints every checksum value, so it doubles as a check that a performance
change did not change a result.

## Branches and commits

`main` is release-ready. Create a short-lived branch for each change:

- `feat/<topic>` — new behavior;
- `fix/<topic>` — bug fix;
- `docs/<topic>` — documentation only;
- `test/<topic>` — tests only;
- `refactor/<topic>` — behavior-preserving cleanup;
- `ci/<topic>` — workflows and tooling;
- `chore/<topic>` — maintenance;
- `release/<version>` — release preparation.

Every behavior change comes with a test: a regression test in `test/sql/` and
`test/expected/` (the Makefile picks up every file in `test/sql`), a TAP test in `test/t/`, or a Go
test in `cli/`.  A pull request without one needs a stated reason.  CI must be
green before merge.

Use Conventional Commits:

```text
<type>(<scope>): <imperative summary>
```

Common types: `feat`, `fix`, `docs`, `test`, `refactor`, `perf`,
`build`, `ci`, `chore`, `revert`.

Common scopes: `cli`, `extension`, `ci`, `docs`, `workflow`, `release`, `deps`.

Examples:

```text
feat(cli): add init and config commands
fix(release): use the cosign bundle format
docs(cli): document configuration validation
ci(actions): pin checkout to a commit SHA
test(cli): cover DSN masking
chore(deps): bump pgx to 5.12.0
```

Keep the subject in the imperative mood, lowercase, without a trailing period,
and under about 72 characters. Put details in the body. Mark a breaking change
with `!` and a `BREAKING CHANGE:` footer.

Pull request titles must also use Conventional Commits. Use squash merge so the
PR title becomes the commit on `main`. Do not commit directly to `main`; the
exception is an emergency fix, followed by a normal commit on the next branch.

Tags are created only from `main` after the relevant CI is green:

- `cli-vX.Y.Z` for CLI releases;
- `vX.Y.Z` for extension releases.

The full release checklist is in [Releasing](../docs/testing.md#releasing).

## Pull requests

- Keep each pull request focused on one change.
- Add a regression test for every behavior change.
- Update `test/expected/*.out` only after reviewing the actual diff. Run the tests,
  inspect `results/` or `regression.diffs`, and confirm that the new output is
  correct.
- Update the documentation in `docs/` and `Changes` (or `cli/Changes`) when
  user-visible behavior changes.
- If the SQL API changes, add an install script and an upgrade script, and
  update `pg_integrity_checksums.control` and `META.json`.
- Do not commit build artifacts such as `*.o`, `*.so`, or test output.
- Make sure the code builds without new compiler warnings.
- Describe how the change was tested and on which PostgreSQL versions.

## Logical checksum changes

Logical checksum values are a compatibility boundary: changing them invalidates
existing baselines. Do not change the logical format silently. Open an issue
first and describe:

- why the change is necessary;
- whether it affects table, index, or database checksums;
- how users should migrate or recompute baselines;
- which release and version should contain it.

Breaking changes must be called out explicitly in `Changes` and in
[Upgrading](../docs/upgrading.md#which-upgrades-change-checksum-values).

## Code style

Follow PostgreSQL C style and the conventions already used in
`src/`, indented with 4 spaces (no tabs, no trailing whitespace; the Style
workflow checks it). Go code is `gofmt`-formatted and passes `staticcheck`. Keep functions focused, remove dead code, and document
non-obvious checksum semantics. Prefer clear names over abbreviations.
