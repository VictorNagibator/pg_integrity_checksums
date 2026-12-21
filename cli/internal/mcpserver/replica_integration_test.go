package mcpserver

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

func findingsOf(out compare.Prerequisites) map[string]string {
	m := map[string]string{}
	for _, f := range out.Findings {
		m[f.Check] = f.Severity
	}
	return m
}

func TestIntegrationMCPPrerequisitesNoReplica(t *testing.T) {
	d := newTestDatabases(t)
	cs := d.connect(t, Config{}, nil)
	var out compare.Prerequisites
	if e := call(t, cs, tool("check_prerequisites", nil), &out); e != "" {
		t.Fatal(e)
	}
	f := findingsOf(out)
	if !out.OK || f["subscriptions"] != "info" || len(out.Subscriptions) != 0 ||
		out.Source.ServerEncoding == "" || out.Source.ServerEncoding != out.Target.ServerEncoding || out.Source.InRecovery {
		t.Fatalf("prerequisites: %+v", out)
	}
	if e := call(t, cs, tool("wait_for_catchup", nil), &catchupOut{}); !strings.Contains(e, "no subscription") {
		t.Fatalf("wait without subscription: %q", e)
	}
	if e := call(t, cs, tool("wait_for_catchup", map[string]any{"slots": []string{"pgics_no_such_slot"}}), &catchupOut{}); !strings.Contains(e, "no replication slot pgics_no_such_slot") {
		t.Fatalf("wait for unknown slot: %q", e)
	}
	if e := call(t, cs, tool("wait_for_catchup", map[string]any{"timeout_seconds": 601}), &catchupOut{}); !strings.Contains(e, "timeout_seconds") {
		t.Fatalf("bad timeout: %q", e)
	}
}

// TestIntegrationMCPLogicalReplica subscribes the second database to a
// publication of the first one on the same server (needs wal_level=logical)
// and checks check_prerequisites and wait_for_catchup on it.
func TestIntegrationMCPLogicalReplica(t *testing.T) {
	d := newTestDatabases(t)
	ctx := context.Background()
	var walLevel string
	var version int
	if err := d.src.QueryRowContext(ctx, "SELECT current_setting('wal_level'), current_setting('server_version_num')::int").Scan(&walLevel, &version); err != nil {
		t.Fatal(err)
	}
	if walLevel != "logical" {
		t.Skipf("wal_level is %s, not logical", walLevel)
	}
	name := strings.ReplaceAll(d.schema, "pgics_mcp_", "pgics_rep_")
	d.both(t, "CREATE TABLE $S.t (id int PRIMARY KEY, v text)")
	d.exec(t, d.src,
		"INSERT INTO $S.t SELECT g, 'v' || g FROM generate_series(1, 100) g",
		// Without truncate: check_prerequisites warns about it.
		"CREATE PUBLICATION "+name+" FOR TABLE $S.t WITH (publish = 'insert, update, delete')",
		// A subscription to the same server cannot create its slot itself.
		"SELECT pg_create_logical_replication_slot('"+name+"', 'pgoutput')")
	t.Cleanup(func() {
		d.src.ExecContext(ctx, "DROP PUBLICATION IF EXISTS "+name)
		d.src.ExecContext(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name = $1", name)
	})
	conninfo := strings.ReplaceAll(os.Getenv("PGICS_TEST_DSN"), "'", "''")
	d.exec(t, d.tgt, "CREATE SUBSCRIPTION "+name+" CONNECTION '"+conninfo+"' PUBLICATION "+name+
		" WITH (create_slot = false, slot_name = '"+name+"')")
	// Runs before the databases are dropped; a database with a subscription
	// cannot be.  Detach the slot first, or DROP SUBSCRIPTION waits for it.
	t.Cleanup(func() {
		d.tgt.ExecContext(ctx, "ALTER SUBSCRIPTION "+name+" DISABLE")
		d.tgt.ExecContext(ctx, "ALTER SUBSCRIPTION "+name+" SET (slot_name = NONE)")
		d.tgt.ExecContext(ctx, "DROP SUBSCRIPTION "+name)
	})

	cs := d.connect(t, Config{}, nil)
	var out compare.Prerequisites
	// The initial copy runs in the background: until it is done the table is
	// reported as not ready.
	deadline := time.Now().Add(60 * time.Second)
	for {
		out = compare.Prerequisites{}
		if e := call(t, cs, tool("check_prerequisites", nil), &out); e != "" {
			t.Fatal(e)
		}
		if _, notReady := findingsOf(out)["subscription_tables_not_ready"]; !notReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("initial copy not done: %+v", out)
		}
		time.Sleep(200 * time.Millisecond)
	}
	f := findingsOf(out)
	if !out.OK || len(out.Subscriptions) != 1 || out.Subscriptions[0].Slot != name || !out.Subscriptions[0].Enabled ||
		f["publication_operations"] != "warning" || f["sequences"] != "info" {
		t.Fatalf("prerequisites: %+v", out)
	}

	// Rows written on source are on target once wait_for_catchup returns.
	d.exec(t, d.src, "UPDATE $S.t SET v = 'changed' WHERE id = 5", "INSERT INTO $S.t VALUES (1000, 'new')")
	var wait catchupOut
	if e := call(t, cs, tool("wait_for_catchup", map[string]any{"timeout_seconds": 60}), &wait); e != "" {
		t.Fatal(e)
	}
	if !wait.CaughtUp || len(wait.Slots) != 1 || wait.Slots[0].Name != name || wait.TargetLSN == "" {
		t.Fatalf("wait: %+v", wait)
	}
	var cmp compareTablesOut
	if e := call(t, cs, tool("compare_tables", nil), &cmp); e != "" {
		t.Fatal(e)
	}
	if cmp.Summary.Equal != 1 || cmp.Summary.Tables != 1 {
		t.Fatalf("after catch-up: %+v", cmp)
	}

	// A disabled subscription: an error finding, and the wait times out.
	d.exec(t, d.tgt, "ALTER SUBSCRIPTION "+name+" DISABLE")
	d.exec(t, d.src, "INSERT INTO $S.t VALUES (1001, 'late')")
	out = compare.Prerequisites{}
	if e := call(t, cs, tool("check_prerequisites", nil), &out); e != "" {
		t.Fatal(e)
	}
	if out.OK || findingsOf(out)["subscription_disabled"] != "error" {
		t.Fatalf("disabled: %+v", out)
	}
	old := compare.CatchupPoll
	compare.CatchupPoll = 50 * time.Millisecond
	defer func() { compare.CatchupPoll = old }()
	wait = catchupOut{}
	if e := call(t, cs, tool("wait_for_catchup", map[string]any{"slots": []string{name}, "timeout_seconds": 1}), &wait); e != "" {
		t.Fatal(e)
	}
	if wait.CaughtUp || wait.Hint == "" || wait.WaitedSeconds < 1 {
		t.Fatalf("wait on a disabled subscription: %+v", wait)
	}

	if version >= 150000 {
		d.exec(t, d.src, "ALTER PUBLICATION "+name+" SET TABLE $S.t WHERE (id > 10)")
		out = compare.Prerequisites{}
		if e := call(t, cs, tool("check_prerequisites", nil), &out); e != "" {
			t.Fatal(e)
		}
		if findingsOf(out)["publication_row_filter"] != "error" {
			t.Fatalf("row filter: %+v", out)
		}
	}
}

func TestIntegrationMCPCompareSequences(t *testing.T) {
	d := newTestDatabases(t)
	d.both(t,
		"CREATE SEQUENCE $S.same",
		"CREATE SEQUENCE $S.moved",
		"CREATE SEQUENCE $S.unused",
		"SELECT setval('$S.same', 42)",
		"CREATE TABLE $S.t (id serial PRIMARY KEY)")
	d.exec(t, d.src, "SELECT setval('$S.moved', 100)", "CREATE SEQUENCE $S.only_src")
	d.exec(t, d.tgt, "SELECT setval('$S.moved', 50)")

	ctx := context.Background()
	var hasSeq bool
	if err := d.src.QueryRowContext(ctx,
		"SELECT to_regprocedure('pg_sequence_logical_checksum(regclass,text)') IS NOT NULL").Scan(&hasSeq); err != nil {
		t.Fatal(err)
	}
	if !hasSeq {
		t.Skip("extension older than 2.9.0")
	}

	cs := d.connect(t, Config{}, nil)
	var out sequencesOut
	if e := call(t, cs, tool("compare_sequences", nil), &out); e != "" {
		t.Fatal(e)
	}
	want := compare.SequenceSummary{Sequences: 5, Equal: 3, Different: 1, OnlyInSource: 1}
	if out.Summary != want {
		t.Fatalf("summary %+v, want %+v (%+v)", out.Summary, want, out.Sequences)
	}
	if len(out.Sequences) != 2 {
		t.Fatalf("listed: %+v", out.Sequences)
	}
	moved := out.Sequences[0]
	if moved.Name != "moved" || moved.Status != "different" || moved.SourceLastValue == nil || *moved.SourceLastValue != 100 ||
		moved.TargetLastValue == nil || *moved.TargetLastValue != 50 {
		t.Fatalf("moved: %+v", moved)
	}
	if out.Sequences[1].Name != "only_src" || out.Sequences[1].Status != "only_in_source" {
		t.Fatalf("only_src: %+v", out.Sequences[1])
	}

	out = sequencesOut{}
	if e := call(t, cs, tool("compare_sequences", map[string]any{"include_equal": true, "limit": 4}), &out); e != "" {
		t.Fatal(e)
	}
	names := []string{}
	for _, s := range out.Sequences {
		names = append(names, s.Name)
	}
	// Sorted by name; t_id_seq is owned by t and follows it.
	if strings.Join(names, ",") != "moved,only_src,same,t_id_seq" || !out.Truncated {
		t.Fatalf("include_equal: %v %+v", names, out)
	}
	for _, s := range out.Sequences {
		if s.Name == "t_id_seq" && (s.SourceLastValue != nil || s.TargetLastValue != nil) {
			t.Fatalf("unused sequence has a last value: %+v", s)
		}
	}
}
