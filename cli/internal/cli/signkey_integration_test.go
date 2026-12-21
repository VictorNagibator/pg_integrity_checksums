package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

func TestIntegrationSignedBaseline(t *testing.T) {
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
	schema := fmt.Sprintf("pgics_sign_%d", time.Now().UnixNano())
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema+" CREATE TABLE t (id int PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	defer db.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")

	path := filepath.Join(t.TempDir(), "baseline.json.gz")
	run := func(want int, args ...string) string {
		t.Helper()
		code, _, errOut := runCLI(append(args, "--db", dsn, "--quiet")...)
		if code != want {
			t.Fatalf("%s: code=%d, want %d\n%s", args[0], code, want, errOut)
		}
		return errOut
	}

	t.Setenv(keyEnv, "0123456789abcdef")
	run(0, "capture", "--schema", schema, "--output", path)
	run(0, "verify", "--baseline", path)
	run(0, "update", "--baseline", path, "--yes")
	run(0, "verify", "--baseline", path)

	t.Setenv(keyEnv, "another key 0123")
	if errOut := run(3, "verify", "--baseline", path); !strings.Contains(errOut, "does not match") {
		t.Fatalf("another key: %s", errOut)
	}
	run(0, "capture", "--schema", schema, "--output", path)
	os.Unsetenv(keyEnv)
	if errOut := run(0, "verify", "--baseline", path); !strings.Contains(errOut, "is not checked") {
		t.Fatalf("no key: %s", errOut)
	}
	run(2, "update", "--baseline", path, "--yes")
}
