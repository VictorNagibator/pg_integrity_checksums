package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// TestIntegrationCompare compares the database of PGICS_TEST_DSN with a
// second database (see compareTestDatabases).
func TestIntegrationCompare(t *testing.T) {
	src, tgt, dsn, targetDSN := compareTestDatabases(t)
	ctx := context.Background()

	schema := fmt.Sprintf("pgics_cmp_%d", time.Now().UnixNano())
	setup := []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".orders (id int PRIMARY KEY, note text)",
		"INSERT INTO " + schema + ".orders SELECT g, 'n' || g FROM generate_series(1, 5000) g",
		"CREATE TABLE " + schema + ".tags (tag text)",
		"INSERT INTO " + schema + ".tags VALUES ('a'), ('a'), ('b')",
	}
	for _, q := range setup {
		if _, err := src.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
		if _, err := tgt.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer src.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")

	args := []string{"compare", "--source", dsn, "--target", targetDSN, "--schema", schema, "--quiet"}
	code, out, errOut := runCLI(args...)
	if code != 0 || !strings.Contains(out, "no differences") {
		t.Fatalf("equal: code=%d out=%s err=%s", code, out, errOut)
	}

	for _, q := range []string{
		"UPDATE " + schema + ".orders SET note = 'x' WHERE id = 42",
		"DELETE FROM " + schema + ".orders WHERE id = 4242",
		"INSERT INTO " + schema + ".orders VALUES (9999, 'new')",
		"DELETE FROM " + schema + ".tags WHERE ctid = (SELECT min(ctid) FROM " + schema + ".tags WHERE tag = 'a')",
	} {
		if _, err := tgt.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	code, out, errOut = runCLI(append(args, "--format", "json", "--workers", "2")...)
	if code != 1 {
		t.Fatalf("different: code=%d out=%s err=%s", code, out, errOut)
	}
	var report compare.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	s := report.Summary
	if s.Tables != 2 || s.Different != 2 || s.ChangedRows != 1 || s.MissingRows != 2 || s.ExtraRows != 1 {
		t.Fatalf("summary: %+v\n%s", s, out)
	}
	got := map[string]string{}
	for _, tbl := range report.Tables {
		for _, r := range tbl.Rows {
			got[tbl.Name+" "+r.Key] = r.Kind
		}
	}
	want := map[string]string{
		"orders (42)":   "changed",
		"orders (4242)": "missing",
		"orders (9999)": "extra",
		"tags (a)":      "missing",
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("row %s: got %q, want %q (all: %v)", k, got[k], v, got)
		}
	}

	code, _, errOut = runCLI(append(args, "--no-fail")...)
	if code != 0 {
		t.Fatalf("--no-fail: code=%d err=%s", code, errOut)
	}
}

// TestIntegrationCompareSearchPath compares a database with itself through
// two sessions with different search_path settings.  format_type() spells a
// type with its schema only when the type is not visible, so the column lists
// used to differ ("mood" against "app.mood") and the table was reported as
// schema_differs.
func TestIntegrationCompareSearchPath(t *testing.T) {
	dsn := os.Getenv("PGICS_TEST_DSN")
	if dsn == "" {
		t.Skip("PGICS_TEST_DSN is not set")
	}
	ctx := context.Background()
	db, err := pgdb.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	schema := fmt.Sprintf("pgics_sp_%d", time.Now().UnixNano())
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		"CREATE TYPE " + schema + ".mood AS ENUM ('sad', 'happy')",
		"CREATE TABLE " + schema + ".t (id int PRIMARY KEY, m " + schema + ".mood)",
		"INSERT INTO " + schema + ".t VALUES (1, 'sad'), (2, 'happy')",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	defer db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")

	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["search_path"] = schema + ", public"
	sourceDSN := stdlib.RegisterConnConfig(cfg)
	defer stdlib.UnregisterConnConfig(sourceDSN)

	code, out, errOut := runCLI("compare", "--source", sourceDSN, "--target", dsn,
		"--schema", schema, "--quiet")
	if code != 0 || !strings.Contains(out, "no differences") {
		t.Fatalf("compare: code=%d out=%s err=%s", code, out, errOut)
	}
}

// compareTestDatabases returns PGICS_TEST_DSN and a second database it
// creates on the same server with the extension, both open, dropped at the
// end of the test (needs CREATEDB and the extension available on the server).
func compareTestDatabases(t *testing.T) (src, tgt *sql.DB, srcDSN, tgtDSN string) {
	t.Helper()
	srcDSN = os.Getenv("PGICS_TEST_DSN")
	if srcDSN == "" {
		t.Skip("PGICS_TEST_DSN is not set")
	}
	ctx := context.Background()
	src, err := pgdb.Open(ctx, srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })

	dbname := fmt.Sprintf("pgics_cmp_%d", time.Now().UnixNano())
	if _, err := src.ExecContext(ctx, "CREATE DATABASE "+dbname); err != nil {
		t.Skipf("cannot create a second database: %v", err)
	}
	t.Cleanup(func() { src.ExecContext(ctx, "DROP DATABASE "+dbname) })

	cfg, err := pgx.ParseConfig(srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = dbname
	tgtDSN = stdlib.RegisterConnConfig(cfg)
	t.Cleanup(func() { stdlib.UnregisterConnConfig(tgtDSN) })
	tgt, err = pgdb.Open(ctx, tgtDSN)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run in reverse: the connection closes before DROP DATABASE.
	t.Cleanup(func() { tgt.Close() })
	if _, err := tgt.ExecContext(ctx, "CREATE EXTENSION pg_integrity_checksums"); err != nil {
		t.Fatal(err)
	}
	return src, tgt, srcDSN, tgtDSN
}

// TestIntegrationCompareStatuses covers every table status of compare, the
// differing primary key warning, --key and --max-rows.
func TestIntegrationCompareStatuses(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	ctx := context.Background()
	schema := fmt.Sprintf("pgics_st_%d", time.Now().UnixNano())
	exec := func(db *sql.DB, qs ...string) {
		t.Helper()
		for _, q := range qs {
			if _, err := db.ExecContext(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
	both := []string{
		"CREATE SCHEMA " + schema,
		"CREATE TABLE " + schema + ".eq (id int PRIMARY KEY, v text)",
		"INSERT INTO " + schema + ".eq SELECT g, g::text FROM generate_series(1, 300) g",
		"CREATE TABLE " + schema + ".nopk (t text)",
		"INSERT INTO " + schema + ".nopk VALUES ('x'), ('x'), ('y')",
	}
	exec(src, both...)
	exec(tgt, both...)
	defer src.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
	exec(src,
		"CREATE TABLE "+schema+".only_a (i int)",
		"CREATE TABLE "+schema+".sch (i int, j int)",
		"CREATE TABLE "+schema+".pk (id int PRIMARY KEY)",
		"INSERT INTO "+schema+".pk VALUES (1), (2)")
	exec(tgt,
		"CREATE TABLE "+schema+".only_b (i int)",
		"CREATE TABLE "+schema+".sch (i int, j text)",
		"CREATE TABLE "+schema+".pk (id int)",
		"INSERT INTO "+schema+".pk VALUES (1), (2)",
		"DELETE FROM "+schema+".nopk WHERE t = 'y'")

	args := []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", schema}

	// Text report: every status, progress and the primary key warning.
	code, out, errOut := runCLI(append(args, "--show-ok")...)
	if code != 1 {
		t.Fatalf("text: code=%d out=%s err=%s", code, out, errOut)
	}
	for _, want := range []string{
		"EQUAL          " + schema + ".eq rows=300\n",
		"DIFFERENT      " + schema + ".nopk source_rows=3 target_rows=2 ",
		"  MISSING  (y)\n",
		"ONLY_IN_SOURCE " + schema + ".only_a\n",
		"ONLY_IN_TARGET " + schema + ".only_b\n",
		"EQUAL          " + schema + ".pk rows=2\n",
		"SCHEMA_DIFFERS " + schema + ".sch reason=\"columns differ: source (i integer, j integer), target (i integer, j text)\"\n",
		"tables=6 equal=2 different=1 only_in_source=1 only_in_target=1 schema_differs=1 errors=0 missing_rows=1 extra_rows=0 changed_rows=0\n",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("text: missing %q in\n%s", want, out)
		}
	}
	for _, want := range []string{
		"comparing " + schema + ".eq\n",
		"warning: " + schema + ".pk: primary keys differ (source [id], target []); using the source key\n",
	} {
		if !strings.Contains(errOut, want) {
			t.Fatalf("stderr: missing %q in\n%s", want, errOut)
		}
	}
	if strings.Contains(errOut, "comparing "+schema+".only_a") {
		t.Fatalf("stderr: progress for a table on one side only:\n%s", errOut)
	}

	// --quiet silences progress and warnings.
	if code, _, errOut = runCLI(append(args, "--quiet")...); code != 1 || errOut != "" {
		t.Fatalf("--quiet: code=%d err=%q", code, errOut)
	}

	// An explicit key: an unknown column is an error of that table only, an
	// empty key selects the whole row and skips the primary key warning.
	code, out, errOut = runCLI(append(args, "--format", "json",
		"--key", schema+".eq=nope", "--key", schema+".pk=")...)
	if code != 1 {
		t.Fatalf("--key: code=%d out=%s err=%s", code, out, errOut)
	}
	var report compare.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	byName := map[string]compare.Table{}
	for _, tbl := range report.Tables {
		byName[tbl.Name] = tbl
	}
	if eq := byName["eq"]; eq.Status != compare.Error || !strings.HasPrefix(eq.Reason, "source: ") {
		t.Fatalf("--key eq=nope: %+v", eq)
	}
	if pk := byName["pk"]; pk.Status != compare.Equal || pk.Key == nil || len(pk.Key) != 0 {
		t.Fatalf("--key pk=: %+v", pk)
	}
	if report.Summary.Errors != 1 || report.Summary.Different != 1 {
		t.Fatalf("--key summary: %+v", report.Summary)
	}
	if strings.Contains(errOut, "primary keys differ") {
		t.Fatalf("--key pk=: primary key warning despite an explicit key:\n%s", errOut)
	}

	// A key for a table that is not compared is an operational error.
	code, _, errOut = runCLI(append(args, "--key", schema+".nope=id")...)
	if code != 2 || !strings.Contains(errOut, "error: --key: table "+schema+".nope is not in the source scope\n") {
		t.Fatalf("unknown --key table: code=%d err=%s", code, errOut)
	}

	// --max-rows 0: bucket counts only.  The bucket count is fixed: the
	// automatic one comes from reltuples, which is 0 for a table never
	// analyzed before PostgreSQL 14 and -1 since.
	code, out, errOut = runCLI(append(args, "--max-rows", "0", "--buckets", "1", "--table", schema+".nopk")...)
	if code != 1 || !strings.Contains(out, "  3 rows in the differing buckets; raise --max-rows to list them\n") {
		t.Fatalf("--max-rows 0: code=%d out=%s err=%s", code, out, errOut)
	}
}

// TestIntegrationCompareProfile runs compare with the source, target and
// scope of a profile, and checks that flags override it.
func TestIntegrationCompareProfile(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	ctx := context.Background()
	schema := fmt.Sprintf("pgics_prof_%d", time.Now().UnixNano())
	for _, db := range []*sql.DB{src, tgt} {
		for _, q := range []string{
			"CREATE SCHEMA " + schema,
			"CREATE TABLE " + schema + ".a (id int PRIMARY KEY)",
			"CREATE TABLE " + schema + ".b (id int PRIMARY KEY)",
			"INSERT INTO " + schema + ".a SELECT generate_series(1, 10)",
		} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
	}
	defer src.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
	if _, err := tgt.ExecContext(ctx, "INSERT INTO "+schema+".b VALUES (1)"); err != nil {
		t.Fatal(err)
	}

	cfg := filepath.Join(t.TempDir(), "pgics.yaml")
	if err := os.WriteFile(cfg, []byte("profiles:\n  replica:\n"+
		"    source: env:PGICS_TEST_CMP_SOURCE\n"+
		"    target: env:PGICS_TEST_CMP_TARGET\n"+
		"    schema: ["+schema+"]\n"+
		"    exclude_table: ["+schema+".b]\n"+
		"    format: junit\n"+ // a verify format: ignored by compare
		"    show_ok: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_TEST_CMP_SOURCE", srcDSN)
	t.Setenv("PGICS_TEST_CMP_TARGET", tgtDSN)

	// The profile leaves out b, the only table that differs.
	code, out, errOut := runCLI("compare", "--config", cfg, "--profile", "replica", "--quiet")
	if code != 0 || !strings.Contains(out, "EQUAL          "+schema+".a rows=10") || strings.Contains(out, ".b") {
		t.Fatalf("profile: code=%d out=%s err=%s", code, out, errOut)
	}
	// --exclude-table replaces the profile's list, so b is compared.
	code, out, errOut = runCLI("compare", "--config", cfg, "--profile", "replica", "--quiet", "--exclude-table", "none")
	if code != 1 || !strings.Contains(out, "DIFFERENT      "+schema+".b") {
		t.Fatalf("flag override: code=%d out=%s err=%s", code, out, errOut)
	}
	// --target overrides the profile: the source compared with itself.
	code, out, errOut = runCLI("compare", "--config", cfg, "--profile", "replica", "--quiet",
		"--exclude-table", "none", "--target", srcDSN, "--format", "json")
	if code != 0 || !strings.Contains(out, `"different": 0`) {
		t.Fatalf("--target override: code=%d out=%s err=%s", code, out, errOut)
	}
}
