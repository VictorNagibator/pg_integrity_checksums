# Testing and releases

## Test Suite

The pg_integrity_checksums extension includes a comprehensive test suite that validates functionality at all granularity levels and ensures algorithm correctness. The tests are divided into two categories: regression tests (SQL-based) and TAP tests (Perl-based).

```bash
# Run the regression tests
make installcheck

# Run the regression and TAP tests (TAP needs the IPC::Run Perl module and the
# PostgreSQL test modules shipped with the matching server release)
make installcheck enable_tap_tests=yes PROVE=prove
```

### Throwaway server

`scripts/dev.sh` builds the working tree and tests it without `sudo` and
without a running server.  It copies the PostgreSQL install to a temporary
directory (an install tree is relocatable), installs the extension into the
copy, starts a cluster that listens only on a socket and removes everything at
the end; when a test fails, the directory is kept and its path printed.

```bash
scripts/dev.sh                              # every regression test
scripts/dev.sh types fnv64                  # these regression tests
scripts/dev.sh test/t/008_strict.pl         # one TAP test
scripts/dev.sh --tap                        # every regression and TAP test
scripts/dev.sh --psql                       # psql with the extension installed
PG_CONFIG=/path/to/pg_config scripts/dev.sh # another PostgreSQL
scripts/dev.sh --pg 12 types                # the build in .tools/pg12
scripts/dev.sh --pg 19-cassert --tap        # the one in .tools/pg19-cassert
```

`--pg` (also of `scripts/golden.sh`) uses the builds in `.tools/`, which git
ignores; a worktree uses those of the main checkout.  Make them with the script
CI uses; the variants are `plain`, `cassert`, `asan` and `valgrind`:

```bash
bash .github/scripts/build-postgres.sh 12 plain "$PWD/.tools/pg12"
bash .github/scripts/build-postgres.sh 19 cassert "$PWD/.tools/pg19-cassert"
```

It needs an install whose files are all under one prefix, as a build from
source has; the Debian and Ubuntu packages are split over several directories.
TAP tests need the Perl modules that `--enable-tap-tests` installs; for an
install without them, set `TAP_PERL_DIR` to `src/test/perl` of the matching
PostgreSQL source.  The builds of `build-postgres.sh` include them.

See [Continuous integration](#continuous-integration) for where these suites
run automatically.

Logical checksums are canonical across endianness: the same schema and data
produce the same logical values on little-endian and big-endian systems.
Physical checksums are storage- and architecture-dependent by design.

**Tests cover:**

1. Basic functionality at all granularity levels
2. Physical and logical checksum differences
3. NULL handling and type support
4. MVCC behavior and concurrency
5. Stability of logical checksums across physical reorganizations (VACUUM, CLUSTER, REINDEX)
6. Error conditions and edge cases
7. Parallel vs serial checksum consistency at table, index and database levels
8. Partitioned tables and indexes (single- and multi-level, with and without
   primary keys)
9. Safety and validation: logical index checksums work for every access
   method; invalid block numbers/TIDs are rejected; views/sequences/indexes
   are rejected by table functions; SELECT privileges and RLS are enforced;
   and TOAST physical checksums are computed from raw pages
10. Corrupt page handling: unsafe page headers and line pointers produce clean
    errors; database scans skip the affected relation with a warning
11. Partitioned index aggregation, including deterministic physical and
    logical checksums for partitioned indexes
12. Canonical logical checksums: no-PK tables, duplicate rows, empty and
    partitioned tables, enum/numeric/array/composite/range values, all logical
    index AMs, expression/partial/INCLUDE indexes, and serial/parallel database
    consistency
13. System-catalog checksums, including anyarray/aclitem values in
    pg_statistic and pg_attribute; Hash index logical checksums match B-tree
    checksums for the same input and are independent of the index AM
14. DDL stability: table/column/index renames, added/dropped columns, type
    changes, fillfactor, index creation, TRUNCATE and enum value additions
15. Cross-database portability: identical schema/data in two databases with
    different type, table and index OIDs produces equal logical checksums and
    different physical checksums
16. Privilege boundaries: column-only SELECT is rejected; table SELECT is
    required for table, page, index, tuple and cell checksums
17. TOAST, zero-column tables, all-dropped-column tables, materialized views,
    invalid indexes and empty partitioned indexes
18. Fixed cross-version logical baselines: the same schema/data gives the same
    table, index, tuple and cell checksums on every supported major version
19. Property/fuzz coverage of canonical encodings: numeric scale, array
    literals, ranges, composites and enums, plus repeated scans of random data
20. Endian-stable logical checksums for arrays, composites and multiranges,
    with fixed baselines checked on a big-endian Linux s390x test
21. FNV-1a 64-bit vectors, generic `fnv32`/`fnv64` overloads, empty/NULL
    inputs, TOAST, partitioning, and serial/parallel 64-bit consistency
22. CLI v2 baselines: `capture --hash fnv64`, verify/update inheritance and
    rejection of mixed-hash diffs
23. Streaming standby: logical table, index and database checksums match the
    primary after WAL replay
24. Strict mode (default on): every database-level function rejects an invalid
    index and a corrupt page, parallel scans follow the same rules, and
    `strict = off` skips the relation with a warning and returns the checksum
    of everything else; an unlogged table on a standby behaves the same
25. Portability: logical checksums ignore dropped columns and the session's
    `search_path`, and tuple checksums with the header ignore hint bits
26. Direct encodings: for every built-in type encoded without its send
    function, cell and tuple checksums are recomputed in SQL from the real
    send function (`int4send()`, `textsend()`, ...) and must match, including
    extreme values, dropped and added columns, a domain, and a client
    encoding that differs from the server encoding
27. Grouped logical database scan: serial (grouped) and parallel
    (per-relation) results agree, and an index whose expression fails is
    retried per relation, so strict mode names it and `strict = off` skips
    only that index

### Golden values

Logical checksum values are a compatibility boundary, and the regression tests
do not pin all of them: most compare values with each other, so a mistake that
changes every value the same way passes.  `scripts/golden.sh` compares the
values themselves with another revision:

```bash
scripts/golden.sh              # working tree against its merge base with main
scripts/golden.sh v2.10.0      # against a release
```

It builds both, creates the objects of `test/golden/setup.sql` (types, storage,
partitions, index access methods, sequences) in a temporary cluster and runs
`test/golden/run.sql` with each build on a copy of the same data directory:
every function, algorithm and mode, serially and with 4 workers.  It lists the
values that differ and then exits with 1.  Like `scripts/dev.sh` it needs no
server and no `sudo`, and takes about half a minute.

The Golden values workflow runs it on pull requests.  When a change of values
is intended, describe it in `Changes` and `docs/upgrading.md` and give the pull
request the `changes-values` label: the differences are still listed, but do
not fail the check.  If CI Gate had already failed, re-run it after the new
check has passed.

### Static analysis and Valgrind

`clang-tidy` reads `.clang-tidy` from the repository root.  Give it the
server headers of any PostgreSQL install (`pg_config --includedir-server`);
`-DUSE_ASSERT_CHECKING` lets the analyzer treat `Assert()` as a fact:

```bash
for f in src/*.c; do
    clang-tidy --quiet "$f" -- -DUSE_ASSERT_CHECKING \
        -I"$(pg_config --includedir-server)" -Ithird_party -Isrc
done
```

For Valgrind, build PostgreSQL with `CPPFLAGS=-DUSE_VALGRIND` (and
`--enable-cassert`), start the postmaster under
`valgrind --trace-children=yes --suppressions=src/tools/valgrind.supp`
from the PostgreSQL source tree and run `make installcheck`; the steps are in
`.github/workflows/analysis.yml`.  The whole suite takes about 15-30 minutes
under memcheck.

### Damaged pages

`test/fuzz/corrupt_pages.py` overwrites small tables and indexes with damaged
copies of their pages and calls every checksum function on them.  An error or a
checksum is a good answer; a backend that crashes, or a call that a 30 second
timeout has to stop, is a bug.  Build PostgreSQL and the extension with
sanitizers, which turn a stray read into a crash:

```bash
bash .github/scripts/build-postgres.sh 19 asan "$PWD/.tools/pg19-asan"
export PG_CONFIG="$PWD/.tools/pg19-asan/bin/pg_config"
export ASAN_OPTIONS=detect_leaks=0:abort_on_error=1
make clean
make install with_llvm=no LDFLAGS="-fsanitize=address,undefined" \
    CFLAGS="-O1 -g -fPIC -fsanitize=address,undefined -fno-omit-frame-pointer"
test/fuzz/corrupt_pages.py --minutes 5
make clean      # the objects need the sanitizer runtime
```

It starts its own server in a temporary directory.  The damage depends on the
seed, the round and the relation only: repeat a failure with
`--seed N --first-round R --rounds 1`.  The damaged file and the server's report
are kept in `fuzz-failures/`.  The values of a column are only damaged for the
physical checksums, because a type's send function in PostgreSQL trusts them.
Add a fixed bug to `test/t/018_corrupt_tuple.pl`.

It runs nightly for 10 minutes on PostgreSQL 12 and 19, and on a pull request
labelled `fuzz`.

### Quick checks

`make lint` runs the checks of CI that need no server: C whitespace, spelling,
release metadata, `actionlint`, `gofmt`, `go vet` and `staticcheck`.  It takes
seconds after the first run, which downloads the Go tools; a check whose tool
is missing is skipped with a message.  `scripts/lint.sh govulncheck` looks for
known vulnerabilities as well.

## Benchmark

`bench/` measures the checksum functions on a generated data set (about
400 MB at scale 1: a 1M-row table with fixed-width columns, a text/numeric/
array table, a 60-column table with NULLs, a TOAST table, and expression,
partial and INCLUDE indexes).  It reports the median time of each function
and its value:

```bash
# against a running server with the extension installed (libpq environment)
bench/run_bench.sh                     # load the data set and time everything
SETUP=no WORKERS=4 bench/run_bench.sh  # reuse the data set, 4 parallel workers
SCALE=4 RUNS=3 bench/run_bench.sh      # larger data set, fewer runs
```

To compare two builds, run it once per build on the same data set
(`SETUP=no` for the second run) and diff the output: the `result` column must
be identical; only `median_ms` may change.  Restart the server with `pg_ctl
stop` and `pg_ctl start` from the other installation; `pg_ctl restart`
reuses the `postgres` binary recorded in `postmaster.opts`.

`bench/compare.sh` compares the checksums with a sequential scan and a
hand-written SQL hash on pgbench data; its results are in
[Benchmarks](benchmarks.md).

## Continuous integration

Workflows are in `.github/workflows`.  Pull requests and merges to `main` run
a reduced PostgreSQL matrix (12, 16 and 19: the oldest, a middle and the newest
version); macOS runs only 19 there, and FreeBSD arm64 (emulated, 15-30 minutes a
job) does not run.  CI, Quality and CLI Integration run all of 12 to 19 on every platform
nightly and when started by hand.  A workflow only runs on a pull request or
push when the files it tests change.

Linux jobs get PostgreSQL from the `setup-postgres` action
(`.github/actions/setup-postgres`): the release pinned in
`.github/scripts/pg-source-ref.sh`, built by `.github/scripts/build-postgres.sh`
in one of four variants (plain, assertions, ASAN/UBSAN, Valgrind) and cached.
Jobs that use the same version and variant share the cache entry, and a change
of the pinned release or of the build scripts makes a new one.

| Workflow | When | What |
|---|---|---|
| CI | PRs, `main`, nightly | Regression and TAP tests on Linux x86_64 and arm64, macOS arm64, Windows x64 (MinGW-w64, UCRT), FreeBSD amd64 and (nightly) arm64 |
| Quality | PRs, `main`, nightly | Coverage (regression tests, uploaded to Codecov) and an ASAN/UBSAN build running every regression test except `parallel` |
| Golden values | PRs | `scripts/golden.sh` against the target branch on PostgreSQL 12 and 19: fails when a checksum value changes, unless the PR is labelled `changes-values` |
| CodeQL | every PR and `main` push, weekly | Static analysis of the C and Go sources |
| C analysis | PRs, `main`, nightly | `clang-tidy` (`.clang-tidy`) against PostgreSQL 12 and 19 headers; nightly, by hand and on PRs labelled `valgrind`, every regression test under Valgrind memcheck on a PostgreSQL 19 built with `USE_VALGRIND`; nightly, by hand and on PRs labelled `fuzz`, checksums of [damaged pages](#damaged-pages) with ASAN and UBSan |
| Big-endian | weekly, manual | Fixed logical baselines (arrays, ranges, multiranges, composites, enums, numeric, text) on s390x (QEMU, PostgreSQL 16) |
| Release Metadata | PRs, `main` | Version in the control file, `META.json`, `Changes` and upgrade scripts agree |
| Docs | PRs, `main` | `mkdocs build --strict`; deploys the site from `main` |
| CI Gate | every PR | Waits for all other checks on the PR and fails if any failed; the single required check |
| Workflow Lint | PRs, `main` | `actionlint` on the workflows |
| Cache Cleanup | closed PRs | Deletes the PR's caches, which no other branch can read, to keep the repository under GitHub's 10 GB limit |
| Style | every PR and `main` push | No tabs or trailing whitespace in `src/`; spell check with `typos` (`.typos.toml`) |
| Scorecard | `main`, weekly | OpenSSF Scorecard supply-chain checks, results in code scanning |
| CLI | PRs, `main`, weekly | Go unit tests, `-race`, `go vet`, build, Codecov upload; `gofmt`, `staticcheck` and `govulncheck` |
| CLI Integration | PRs, `main`, nightly | CLI against a real server for each PostgreSQL version, plus the composite action |
| Rerun without runner | After a nightly run | Runs the jobs that GitHub had no runner for again, once |
| CLI Docker | PRs, `main` | Builds and smoke-tests the CLI image |
| Docker images | PRs (smoke test), `v*` tags | PostgreSQL 12–19 images with the extension, pushed to GHCR on a tag |
| Release | `v*` tags | Extension release: GitHub Release and PGXN upload |
| CLI Release | `cli-v*` tags | CLI binaries, `SHA256SUMS`, Sigstore bundle and SBOM |
| CLI Container | `cli-v*` tags | Signed multi-arch CLI image on GHCR |

Most workflows only run when the files they test change, so a branch ruleset
cannot require them by name: a pull request that does not start a required
check waits for it forever.  Require only **CI Gate**, which runs on every pull
request, waits for the checks that did start and fails if any of them failed.
A job that GitHub cancels because no hosted runner picked it up (it happens to
macOS arm64 jobs) is reported as a warning and does not fail the gate.

Actions are pinned to commit SHAs, the CLI image's base images to digests and
the documentation dependencies to hashes (`requirements-docs.txt` is generated
from `requirements-docs.in` with `pip-compile --generate-hashes`).  Workflows
get a read-only token; write permissions are granted per job.  Dependabot
updates the actions (including the composite action in `cli/action.yml`), the
Go modules, the CLI base images and the documentation dependencies.  The Go
toolchain the CLI is tested and released with is the `toolchain` line in
`cli/go.mod`; Dependabot does not bump it, `govulncheck` (weekly) fails when
that toolchain has a vulnerability the CLI can reach.

## Releasing

Tags are created from `main` after its CI is green.  The extension and the
CLI are released independently.

The release workflows check that before they publish anything
(`.github/scripts/release-gate.sh`): every workflow that ran for the tagged
commit on `main` must have succeeded, and so must the newest run, on that
commit or an ancestor, of CI and Quality for the extension, and of CLI and CLI
Integration for the CLI.  Runs still in progress are waited for.  After a
failure that is not the code's fault, re-run the failed workflow, then the
failed jobs of the release workflows.

### Extension (`vX.Y.Z`)

1. In a `release/X.Y.Z` branch:
    - set `default_version` in `pg_integrity_checksums.control` and both
      versions in `META.json`;
    - add `sql/pg_integrity_checksums--X.Y.Z.sql` (the full install script) and
      `sql/pg_integrity_checksums--PREV--X.Y.Z.sql` (the upgrade script; it may
      contain only a comment when no SQL object changes);
    - rename the `Unreleased` section of `Changes` to `X.Y.Z   YYYY-MM-DD`;
    - add the release to [Upgrading](upgrading.md), including any checksum
      value change, and update the supported versions in `.github/SECURITY.md`.
2. Open a pull request.  The Release Metadata workflow checks the version
   files; you can run it locally with
   `python3 .github/scripts/check_release_metadata.py`.
3. After the merge, tag `main` and push the tag:

    ```bash
    git tag -a vX.Y.Z -m "pg_integrity_checksums X.Y.Z"
    git push origin vX.Y.Z
    ```

The Release workflow then checks that the tag, the control file and
`META.json` agree, builds the PGXN archive with `make dist` and verifies its
contents, signs it with Sigstore, takes the release notes from the `Changes` entry (it fails rather
than publish empty notes), creates the GitHub Release (tags with `-rc`,
`-beta` or `-alpha` become pre-releases) and uploads the archive to
[PGXN](https://manager.pgxn.org/) when the `PGXN_USERNAME` and
`PGXN_PASSWORD` secrets are set.  The Docker images workflow publishes and
signs the `pgNN-vX.Y.Z` and `pgNN` images.

`make dist` packs `HEAD` into `pg_integrity_checksums-<version>.zip`, so it can
also be run locally to inspect the archive.

### CLI (`cli-vX.Y.Z`)

1. Rename the `Unreleased` section of `cli/Changes` to `X.Y.Z   YYYY-MM-DD`
   and update the version examples in [CLI](cli.md) (installation, GitHub
   Action) and the supported versions in `.github/SECURITY.md`.
2. After the merge, tag `main` with `cli-vX.Y.Z` and push the tag.

The CLI Release workflow builds the binaries with the version stamped in,
writes `SHA256SUMS`, signs it with Sigstore, generates an SBOM and publishes
the release with the notes from `cli/Changes`.  The CLI Container workflow
publishes the signed image.
