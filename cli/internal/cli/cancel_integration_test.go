package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// TestIntegrationCancel interrupts capture and compare while the server works
// (here: waits for a lock) for them.  When the command returns, the program
// exits, so the server must have ended the query by then.
func TestIntegrationCancel(t *testing.T) {
	db, schema := setupCLITestSchema(t)
	dsn := os.Getenv("PGICS_TEST_DSN")
	ctx := context.Background()
	locker, err := pgdb.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()

	lock, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE "+schema+".accounts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{"capture", []string{"capture", "--db", dsn}},
		{"compare", []string{"compare", "--source", dsn, "--target", dsn}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := schema + "_" + tc.name
			output := filepath.Join(t.TempDir(), "out.json")
			args := append(tc.args, "--schema", schema, "--application-name", app, "--output", output, "--quiet")

			running := func(where string) int {
				t.Helper()
				var n int
				if err := db.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity "+
					"WHERE application_name = $1 AND state = 'active' AND "+where, app).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			var out, errOut bytes.Buffer
			done := make(chan int, 1)
			go func() { done <- Run(runCtx, args, &out, &errOut) }()

			for deadline := time.Now().Add(20 * time.Second); running("wait_event_type = 'Lock'") == 0; {
				select {
				case code := <-done:
					t.Fatalf("ended before the lock: code=%d err=%s", code, errOut.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("does not wait for the lock")
				}
				time.Sleep(20 * time.Millisecond)
			}

			cancel()
			select {
			case code := <-done:
				if code != 2 {
					t.Errorf("code = %d, want 2; err=%s", code, errOut.String())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("does not end when canceled")
			}
			if n := running("true"); n != 0 {
				t.Errorf("%d queries still run on the server", n)
			}
			if data, err := os.ReadFile(output); err == nil && len(data) > 0 {
				t.Errorf("wrote a report: %s", data)
			}
		})
	}
}
