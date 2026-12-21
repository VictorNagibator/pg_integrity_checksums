package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// onMessage is a stderr that calls fn once, when text is written to it.
type onMessage struct {
	bytes.Buffer
	text string
	fn   func()
}

func (o *onMessage) Write(p []byte) (int, error) {
	if o.fn != nil && strings.Contains(string(p), o.text) {
		fn := o.fn
		o.fn = nil
		fn()
	}
	return o.Buffer.Write(p)
}

func execAll(t *testing.T, db *sql.DB, schema string, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := db.ExecContext(context.Background(), strings.ReplaceAll(q, "$S", schema)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// TestIntegrationCompareRecheck repairs some of the differing rows between
// the comparison and the recheck, as if they had been in flight.
func TestIntegrationCompareRecheck(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	schema := fmt.Sprintf("pgics_re_%d", time.Now().UnixNano())
	for _, db := range []*sql.DB{src, tgt} {
		execAll(t, db, schema, "CREATE SCHEMA $S",
			"CREATE TABLE $S.flight (id int PRIMARY KEY, v text)",
			"INSERT INTO $S.flight SELECT g, 'v' || g FROM generate_series(1, 100) g",
			"CREATE TABLE $S.mixed (id int PRIMARY KEY, v text)",
			"INSERT INTO $S.mixed SELECT g, 'v' || g FROM generate_series(1, 100) g",
			"CREATE TABLE $S.gone (id int PRIMARY KEY)")
	}
	defer src.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	// Not on target yet: a change, an insert and a delete.
	execAll(t, src, schema,
		"UPDATE $S.flight SET v = 'new' WHERE id = 1",
		"INSERT INTO $S.flight VALUES (101, 'new')",
		"DELETE FROM $S.flight WHERE id = 2",
		"UPDATE $S.mixed SET v = 'new' WHERE id = 1",
		"UPDATE $S.mixed SET v = 'lost' WHERE id = 2",
		"INSERT INTO $S.gone VALUES (1)")
	repair := func() {
		execAll(t, tgt, schema,
			"UPDATE $S.flight SET v = 'new' WHERE id = 1",
			"INSERT INTO $S.flight VALUES (101, 'new')",
			"DELETE FROM $S.flight WHERE id = 2",
			"UPDATE $S.mixed SET v = 'new' WHERE id = 1",
			// Reading it again fails: an error, not equal.
			"DROP TABLE $S.gone")
	}

	var out bytes.Buffer
	stderr := &onMessage{text: "rechecking the differing rows", fn: repair}
	code := Run(context.Background(), []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", schema,
		"--recheck", "1ms", "--format", "json"}, &out, stderr)
	if code != 1 {
		t.Fatalf("code=%d out=%s err=%s", code, out.String(), stderr.String())
	}
	var report compare.Report
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	byName := map[string]compare.Table{}
	for _, tbl := range report.Tables {
		byName[tbl.Name] = tbl
	}
	if f := byName["flight"]; f.Status != compare.Equal || f.ResolvedRows != 3 || len(f.Rows) != 0 || len(f.DifferingBuckets) != 0 {
		t.Fatalf("flight: %+v", f)
	}
	// The rows of the remaining bucket only, not of those that were dropped.
	var wantInBucket int64
	if b := byName["mixed"].DifferingBuckets; len(b) == 1 {
		if err := src.QueryRowContext(context.Background(),
			"SELECT row_count FROM pg_table_bucket_checksums($1::regclass, $2, '{id}') WHERE bucket = $3",
			schema+".mixed", byName["mixed"].Buckets, b[0]).Scan(&wantInBucket); err != nil {
			t.Fatal(err)
		}
	}
	if m := byName["mixed"]; m.Status != compare.Different || m.ResolvedRows != 1 || len(m.Rows) != 1 ||
		m.Rows[0].Key != "(2)" || m.Rows[0].Kind != "changed" || m.Rows[0].SourceChecksum == "" || len(m.DifferingBuckets) != 1 || m.RowsInBuckets != wantInBucket {
		t.Fatalf("mixed: %+v", m)
	}
	if g := byName["gone"]; g.Status != compare.Error || !strings.HasPrefix(g.Reason, "recheck: ") {
		t.Fatalf("gone: %+v", g)
	}
	if !report.Rechecked || report.Summary.ResolvedRows != 4 {
		t.Fatalf("summary: %+v", report.Summary)
	}

	// Only rows in flight: equal, exit code 0, and the text report says so.
	execAll(t, src, schema, "UPDATE $S.flight SET v = 'newer' WHERE id = 1")
	out.Reset()
	stderr = &onMessage{text: "rechecking the differing rows", fn: func() {
		execAll(t, tgt, schema, "UPDATE $S.flight SET v = 'newer' WHERE id = 1")
	}}
	code = Run(context.Background(), []string{"compare", "--source", srcDSN, "--target", tgtDSN,
		"--table", schema + ".flight", "--recheck", "1ms"}, &out, stderr)
	if code != 0 || !strings.Contains(out.String(), "EQUAL          "+schema+".flight rows=100 resolved_rows=1\n") ||
		!strings.Contains(out.String(), " changed_rows=0 resolved_rows=1\n") {
		t.Fatalf("text: code=%d out=%s err=%s", code, out.String(), stderr.String())
	}
}

func TestIntegrationCompareSequencesAndJUnit(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	schema := fmt.Sprintf("pgics_sq_%d", time.Now().UnixNano())
	for _, db := range []*sql.DB{src, tgt} {
		execAll(t, db, schema, "CREATE SCHEMA $S",
			"CREATE TABLE $S.eq (id int PRIMARY KEY)",
			"CREATE TABLE $S.t (id int PRIMARY KEY, v text)",
			"INSERT INTO $S.t VALUES (1, 'a')",
			"CREATE SEQUENCE $S.same", "CREATE SEQUENCE $S.moved")
	}
	defer src.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	execAll(t, src, schema, "SELECT setval('$S.moved', 7)")

	args := []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", schema, "--quiet"}
	if code, out, errOut := runCLI(args...); code != 0 || strings.Contains(out, "sequence") {
		t.Fatalf("without --sequences: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut := runCLI(append(args, "--sequences")...)
	if code != 1 ||
		!strings.Contains(out, "DIFFERENT      sequence "+schema+".moved source_last_value=7 target_last_value=-\n") ||
		!strings.Contains(out, "sequences=2 equal=1 different=1 only_in_source=0 only_in_target=0 errors=0\n") {
		t.Fatalf("--sequences: code=%d out=%s err=%s", code, out, errOut)
	}

	execAll(t, tgt, schema, "UPDATE $S.t SET v = 'b'")
	code, out, errOut = runCLI(append(args, "--sequences", "--format", "junit")...)
	if code != 1 {
		t.Fatalf("junit: code=%d out=%s err=%s", code, out, errOut)
	}
	var doc junitTestSuites
	if err := xml.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Suites) != 1 || doc.Suites[0].Tests != 4 || doc.Suites[0].Failures != 2 || len(doc.Suites[0].Cases) != 4 {
		t.Fatalf("junit: %s", out)
	}
	for _, c := range doc.Suites[0].Cases {
		failed := c.Name == "table "+schema+".t" || c.Name == "sequence "+schema+".moved"
		if failed != (c.Failure != nil) {
			t.Fatalf("junit case %s: %+v\n%s", c.Name, c.Failure, out)
		}
		if c.Name == "table "+schema+".t" && !strings.Contains(c.Failure.Body, "\nchanged (1)") {
			t.Fatalf("junit rows: %q", c.Failure.Body)
		}
	}
}

// TestIntegrationCompareLogicalReplica runs --preflight and --wait-catchup
// against a subscription (needs wal_level=logical).
func TestIntegrationCompareLogicalReplica(t *testing.T) {
	src, tgt, srcDSN, tgtDSN := compareTestDatabases(t)
	ctx := context.Background()
	var walLevel string
	if err := src.QueryRowContext(ctx, "SELECT current_setting('wal_level')").Scan(&walLevel); err != nil {
		t.Fatal(err)
	}
	if walLevel != "logical" {
		t.Skipf("wal_level is %s, not logical", walLevel)
	}
	name := fmt.Sprintf("pgics_lr_%d", time.Now().UnixNano())
	for _, db := range []*sql.DB{src, tgt} {
		execAll(t, db, name, "CREATE SCHEMA $S", "CREATE TABLE $S.t (id int PRIMARY KEY, v text)")
	}
	t.Cleanup(func() { src.ExecContext(ctx, "DROP SCHEMA "+name+" CASCADE") })
	args := []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", name, "--preflight", "--wait-catchup"}

	// Not a replica: there is nothing to wait for.
	if code, _, errOut := runCLI(append(args, "1s")...); code != 2 || !strings.Contains(errOut, "--wait-catchup: target has no subscription") {
		t.Fatalf("no subscription: code=%d err=%s", code, errOut)
	}

	execAll(t, src, name, "INSERT INTO $S.t SELECT g, 'v' || g FROM generate_series(1, 100) g",
		"CREATE PUBLICATION $S FOR TABLE $S.t",
		"SELECT pg_create_logical_replication_slot('$S', 'pgoutput')")
	t.Cleanup(func() {
		src.ExecContext(ctx, "DROP PUBLICATION IF EXISTS "+name)
		src.ExecContext(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", name)
	})
	execAll(t, tgt, name, "CREATE SUBSCRIPTION $S CONNECTION '"+strings.ReplaceAll(os.Getenv("PGICS_TEST_DSN"), "'", "''")+
		"' PUBLICATION $S WITH (create_slot = false, slot_name = '$S')")
	t.Cleanup(func() {
		tgt.ExecContext(ctx, "ALTER SUBSCRIPTION "+name+" DISABLE")
		tgt.ExecContext(ctx, "ALTER SUBSCRIPTION "+name+" SET (slot_name = NONE)")
		tgt.ExecContext(ctx, "DROP SUBSCRIPTION "+name)
	})
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		var ready bool
		if err := tgt.QueryRowContext(ctx, "SELECT bool_and(srsubstate = 'r') FROM pg_subscription_rel").Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initial copy not done")
		}
	}

	execAll(t, src, name, "UPDATE $S.t SET v = 'changed' WHERE id = 5", "INSERT INTO $S.t VALUES (1000, 'new')")
	if code, out, errOut := runCLI(append(args, "60s", "--recheck", "1ms")...); code != 0 || !strings.Contains(out, "no differences") {
		t.Fatalf("caught up: code=%d out=%s err=%s", code, out, errOut)
	}

	// What concerns only tables outside the scope is a warning.
	other := name + "_o"
	for _, db := range []*sql.DB{src, tgt} {
		execAll(t, db, name, "CREATE SCHEMA $S_o", "CREATE TABLE $S_o.u (id int PRIMARY KEY, v text)")
	}
	t.Cleanup(func() {
		src.ExecContext(ctx, "DROP PUBLICATION IF EXISTS "+other)
		src.ExecContext(ctx, "DROP SCHEMA "+other+" CASCADE")
	})
	execAll(t, src, name, "CREATE PUBLICATION $S_o FOR TABLE $S_o.u WITH (publish = 'insert')")
	execAll(t, tgt, name, "ALTER SUBSCRIPTION $S SET PUBLICATION $S, $S_o WITH (refresh = false)")
	preflight := func(schema string) (int, string) {
		code, _, errOut := runCLI("compare", "--source", srcDSN, "--target", tgtDSN, "--schema", schema, "--preflight")
		return code, errOut
	}
	if code, errOut := preflight(name); code != 0 || !strings.Contains(errOut, "warning: publication "+other+" does not publish update") {
		t.Fatalf("operations out of scope: code=%d err=%s", code, errOut)
	}
	if code, errOut := preflight(other); code != 2 || !strings.Contains(errOut, "does not publish update") {
		t.Fatalf("operations in scope: code=%d err=%s", code, errOut)
	}
	var version int
	if err := src.QueryRowContext(ctx, "SELECT current_setting('server_version_num')::int").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version >= 150000 {
		execAll(t, src, name, "ALTER PUBLICATION $S_o SET (publish = 'insert, update, delete, truncate')",
			"ALTER PUBLICATION $S_o SET TABLE $S_o.u (id)")
		if code, errOut := preflight(name); code != 0 || !strings.Contains(errOut, "warning: publication "+other+" sends only some columns") {
			t.Fatalf("column list out of scope: code=%d err=%s", code, errOut)
		}
		if code, errOut := preflight(other); code != 2 || !strings.Contains(errOut, "--preflight: publication "+other+" sends only some columns") {
			t.Fatalf("column list in scope: code=%d err=%s", code, errOut)
		}
	}

	// A subscription to another publisher: its slot is not on source.
	wait := []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", name, "--wait-catchup", "60s"}
	execAll(t, tgt, name, "CREATE SUBSCRIPTION $S_x CONNECTION 'dbname=none' PUBLICATION none WITH (connect = false, slot_name = '$S_x')")
	dropOther := func() {
		tgt.ExecContext(ctx, "ALTER SUBSCRIPTION "+name+"_x SET (slot_name = NONE)")
		tgt.ExecContext(ctx, "DROP SUBSCRIPTION IF EXISTS "+name+"_x")
	}
	t.Cleanup(dropOther)
	if code, _, errOut := runCLI(wait...); code != 2 || !strings.Contains(errOut, "no replication slot "+name+"_x") {
		t.Fatalf("other publisher: code=%d err=%s", code, errOut)
	}
	if code, out, errOut := runCLI(append(wait, "--slot", name)...); code != 0 {
		t.Fatalf("--slot: code=%d out=%s err=%s", code, out, errOut)
	}
	dropOther()

	// The slot is gone before the recheck: exit code 2, with the report of
	// the first comparison.  A slot that only lags would make this depend on
	// time: an idle subscriber can take 10 s to confirm a position.
	execAll(t, tgt, name, "UPDATE $S.t SET v = 'corrupt' WHERE id = 7")
	var report bytes.Buffer
	stderr := &onMessage{text: "rechecking the differing rows", fn: func() {
		execAll(t, tgt, name, "ALTER SUBSCRIPTION $S DISABLE")
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			var active bool
			if err := src.QueryRowContext(ctx, "SELECT active FROM pg_replication_slots WHERE slot_name = $1", name).Scan(&active); err != nil {
				t.Fatal(err)
			}
			if !active {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the subscription did not stop")
			}
		}
		execAll(t, src, name, "SELECT pg_drop_replication_slot('$S')")
	}}
	code := Run(ctx, []string{"compare", "--source", srcDSN, "--target", tgtDSN, "--schema", name,
		"--wait-catchup", "60s", "--recheck", "1ms"}, &report, stderr)
	if code != 2 || !strings.Contains(report.String(), "CHANGED  (7)") || !strings.Contains(stderr.String(), "no replication slot "+name+"; the report is that of the first comparison") {
		t.Fatalf("recheck without catch-up: code=%d out=%s err=%s", code, report.String(), stderr.String())
	}
	if _, errOut := preflight(other); !strings.Contains(errOut, "warning: subscription "+name+" is disabled") {
		t.Fatalf("disabled, out of scope: %s", errOut)
	}
	execAll(t, src, name, "SELECT pg_create_logical_replication_slot('$S', 'pgoutput')")

	// A disabled subscription fails the preflight, and the wait without it.
	execAll(t, tgt, name, "ALTER SUBSCRIPTION $S DISABLE")
	execAll(t, src, name, "INSERT INTO $S.t VALUES (1001, 'late')")
	if code, out, errOut := runCLI(append(args, "1s")...); code != 2 || out != "" || !strings.Contains(errOut, "--preflight: subscription "+name+" is disabled") {
		t.Fatalf("preflight: code=%d out=%s err=%s", code, out, errOut)
	}
	if code, out, errOut := runCLI("compare", "--source", srcDSN, "--target", tgtDSN, "--schema", name, "--wait-catchup", "1s"); code != 2 || out != "" ||
		!strings.Contains(errOut, "the replica did not confirm") {
		t.Fatalf("wait: code=%d out=%s err=%s", code, out, errOut)
	}
}
