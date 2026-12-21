package cli

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// metricValue returns the only sample whose name and labels contain all parts.
func metricValue(t *testing.T, path string, parts ...string) string {
	t.Helper()
	var values []string
	for key, value := range readMetrics(t, path) {
		match := true
		for _, p := range parts {
			match = match && strings.Contains(key, p)
		}
		if match {
			values = append(values, value)
		}
	}
	if len(values) != 1 {
		t.Fatalf("%v matches %d samples", parts, len(values))
	}
	return values[0]
}

func TestIntegrationMetricsFile(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	schema := fmt.Sprintf("pgics_metrics_%d", time.Now().UnixNano())
	for _, db := range []*sql.DB{src, tgt} {
		execAll(t, db, schema, "CREATE SCHEMA $S",
			"CREATE TABLE $S.a (id int PRIMARY KEY, v text)",
			"INSERT INTO $S.a SELECT g, 'v' || g FROM generate_series(1, 100) g")
	}
	defer src.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")

	dir := t.TempDir()
	base, prom := filepath.Join(dir, "base.json"), filepath.Join(dir, "v.prom")
	if code, _, errOut := runCLI("capture", "--db", srcDSN, "--schema", schema, "--output", base, "--quiet"); code != 0 {
		t.Fatalf("capture: %d %s", code, errOut)
	}
	verify := func(want int, dsn string) {
		t.Helper()
		if code, _, errOut := runCLI("verify", "--db", dsn, "--baseline", base, "--quiet", "--metrics-file", prom); code != want {
			t.Fatalf("verify: code=%d, want %d: %s", code, want, errOut)
		}
	}

	verify(0, srcDSN)
	if got := metricValue(t, prom, "verify_failed", `baseline="base.json"`); got != "0" {
		t.Errorf("clean verify: failed=%s", got)
	}
	// The label names the verified database, not that of the baseline.
	var target string
	if err := tgt.QueryRow("SELECT current_database()").Scan(&target); err != nil {
		t.Fatal(err)
	}
	verify(0, tgtDSN)
	if got := metricValue(t, prom, "verify_failed", `database="`+target+`"`); got != "0" {
		t.Errorf("verify of the target: failed=%s", got)
	}
	execAll(t, src, schema, "UPDATE $S.a SET v = 'x' WHERE id = 1")
	verify(1, srcDSN)
	if got := metricValue(t, prom, "verify_failed"); got != "1" {
		t.Errorf("changed verify: failed=%s", got)
	}
	if got := metricValue(t, prom, `status="changed"`); got != "1" {
		t.Errorf("changed objects: %s", got)
	}

	// A run without a result keeps the last one.
	before, _ := os.ReadFile(prom)
	verify(2, "host="+dir+" dbname=nope")
	if after, _ := os.ReadFile(prom); string(after) != string(before) {
		t.Errorf("a failed run changed the file:\n%s", after)
	}

	// --no-fail is about the exit code only.
	prom = filepath.Join(dir, "c.prom")
	code, _, errOut := runCLI("compare", "--source", srcDSN, "--target", tgtDSN, "--schema", schema,
		"--sequences", "--no-fail", "--quiet", "--metrics-file", prom)
	if code != 0 {
		t.Fatalf("compare: %d %s", code, errOut)
	}
	for want, parts := range map[string][]string{
		"1": {"compare_failed"},
		"0": {"compare_sequences", `status="different"`},
	} {
		if got := metricValue(t, prom, parts...); got != want {
			t.Errorf("%v = %s, want %s", parts, got, want)
		}
	}
	if got := metricValue(t, prom, "compare_differing_rows", `kind="changed"`); got != "1" {
		t.Errorf("changed rows: %s", got)
	}
}
