# Makefile
#
# The extension is built with PGXS. That is what the PGXN client relies on:
# it runs `make` and `make install` with nothing but PG_CONFIG in the
# environment, so PGXS must be the default (there is no in-tree contrib build
# path any more).

EXTENSION = pg_integrity_checksums
MODULE_big = pg_integrity_checksums

# Every translation unit in src/.
OBJS = $(patsubst %.c,%.o,$(wildcard src/*.c))

# The control file is the single source of truth for the extension version;
# the distribution archive name derives from it.
EXTVERSION = $(shell sed -n "s/^default_version[[:space:]]*=[[:space:]]*'\([^']*\)'/\1/p" $(EXTENSION).control)

# sql/ holds every versioned install script and every upgrade script between them.
DATA = $(wildcard sql/$(EXTENSION)--*.sql)

REGRESS = \
	checksum_basic \
	checksum_database \
	checksum_index \
	checksum_table \
	checksum_stability \
	checksum_parallel \
	checksum_partition \
	checksum_safety \
	checksum_logical \
	checksum_types \
	checksum_crossversion \
	checksum_catalog \
	checksum_ddl \
	checksum_access \
	checksum_toast \
	checksum_errors \
	checksum_fnv64 \
	checksum_fnv64_extra \
	checksum_algorithms \
	checksum_page_status \
	checksum_portability \
	checksum_strict \
	checksum_physical_hints \
	checksum_buffer_locks \
	checksum_upgrade \
	checksum_fastpath \
	checksum_dbgroup \
	checksum_security \
	checksum_robustness \
	checksum_visibility \
	checksum_relations \
	checksum_diff \
	checksum_sequence

# Vendored xxHash (XXH3), compiled into src/checksum_hash.c only.
PG_CPPFLAGS = -I$(srcdir)/third_party

# Regression tests live in test/sql and test/expected; results/ and
# regression.diffs are still written to the top directory.
REGRESS_OPTS = \
    --inputdir=test \
    --load-extension=pg_integrity_checksums

# TAP tests are opt-in: they need the PostgreSQL test modules and IPC::Run.
# Run "make installcheck enable_tap_tests=yes PROVE=prove" to include them.
ifdef enable_tap_tests
TAP_TESTS = 1
endif

# PGXS runs t/*.pl unless PROVE_TESTS names other files.
PROVE_TESTS ?= test/t/*.pl

# Track header dependencies. PGXS only does this for servers configured with
# --enable-depend; without it, editing checksum_internal.h leaves stale objects
# linked against the old struct layouts. `override` keeps Makefile.global from
# resetting it.
override autodepend = yes

PG_CONFIG ?= pg_config
PGXS := $(shell $(PG_CONFIG) --pgxs)
include $(PGXS)

# Build the PGXN distribution archive. `git archive` packs HEAD, so commit
# (and ideally tag) the release before running this.
dist:
	git archive --format zip --prefix=$(EXTENSION)-$(EXTVERSION)/ \
		-o $(EXTENSION)-$(EXTVERSION).zip HEAD

.PHONY: dist

# Print the regression test list; CI derives the sanitizer subset from it.
print-regress:
	@echo $(REGRESS)

.PHONY: print-regress
