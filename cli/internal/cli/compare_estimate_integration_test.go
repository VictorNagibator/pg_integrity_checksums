package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// TestIntegrationCompareUnknownEstimate compares a database with itself
// after giving a table the statistics that PostgreSQL 12 and 13 keep for a
// table never analyzed: reltuples 0 and relpages 0, while the table holds
// rows.  The automatic bucket count must treat that as unknown, as it does
// reltuples -1, instead of picking a single bucket.
func TestIntegrationCompareUnknownEstimate(t *testing.T) {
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

	schema := fmt.Sprintf("pgics_est_%d", time.Now().UnixNano())
	for _, q := range []string{
		"CREATE SCHEMA " + schema,
		// VACUUM of the empty table sets reltuples and relpages to 0 on
		// every version; the rows inserted afterwards are not counted
		// until the next VACUUM or ANALYZE, which autovacuum must not run.
		"CREATE TABLE " + schema + ".t (id int) WITH (autovacuum_enabled = false)",
		"VACUUM " + schema + ".t",
		"INSERT INTO " + schema + ".t SELECT generate_series(1, 5000)",
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	defer db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")

	var reltuples float64
	var relpages int64
	if err := db.QueryRowContext(ctx,
		"SELECT reltuples::float8, relpages::int8 FROM pg_class WHERE oid = $1::regclass",
		schema+".t").Scan(&reltuples, &relpages); err != nil {
		t.Fatal(err)
	}
	if reltuples != 0 || relpages != 0 {
		t.Skipf("statistics not reset by VACUUM: reltuples=%v relpages=%d", reltuples, relpages)
	}

	code, out, errOut := runCLI("compare", "--source", dsn, "--target", dsn,
		"--schema", schema, "--format", "json", "--quiet")
	if code != 0 {
		t.Fatalf("compare: code=%d out=%s err=%s", code, out, errOut)
	}
	var report struct {
		Tables []struct {
			Name    string `json:"name"`
			Buckets int    `json:"buckets"`
		} `json:"tables"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Tables) != 1 || report.Tables[0].Buckets != tablediff.AutoBuckets(-1) {
		t.Fatalf("buckets: got %+v, want %d (size unknown)", report.Tables, tablediff.AutoBuckets(-1))
	}
}
