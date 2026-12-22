package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// testDatabases returns PGICS_TEST_DSN and a second database created on the
// same server with the extension, both open, and a schema created in both
// and dropped at the end (needs CREATEDB).
type testDatabases struct {
	src, tgt       *sql.DB
	srcDSN, tgtDSN string
	schema         string
}

// withRuntimeParams appends settings to a key/value or URL DSN.
func withRuntimeParams(t *testing.T, dsn string, params ...string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + strings.Join(params, "&")
	}
	return dsn + " " + strings.Join(params, " ")
}

func newTestDatabases(t *testing.T) *testDatabases {
	t.Helper()
	srcDSN := os.Getenv("PGICS_TEST_DSN")
	if srcDSN == "" {
		t.Skip("PGICS_TEST_DSN is not set")
	}
	ctx := context.Background()
	src, err := pgdb.Open(ctx, srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { src.Close() })
	dbname := fmt.Sprintf("pgics_mcp_%d", time.Now().UnixNano())
	if _, err := src.ExecContext(ctx, "CREATE DATABASE "+dbname); err != nil {
		t.Skipf("cannot create a second database: %v", err)
	}
	t.Cleanup(func() { src.ExecContext(ctx, "DROP DATABASE "+dbname) })
	tgtDSN := withRuntimeParams(t, srcDSN, "dbname="+dbname)
	tgt, err := pgdb.Open(ctx, tgtDSN)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run in reverse: the connection closes before DROP DATABASE.
	t.Cleanup(func() { tgt.Close() })
	d := &testDatabases{src: src, tgt: tgt, srcDSN: srcDSN, tgtDSN: tgtDSN,
		schema: fmt.Sprintf("pgics_mcp_%d", time.Now().UnixNano())}
	d.exec(t, tgt, "CREATE EXTENSION pg_integrity_checksums")
	d.both(t, "CREATE SCHEMA "+d.schema)
	t.Cleanup(func() { src.ExecContext(ctx, "DROP SCHEMA "+d.schema+" CASCADE") })
	return d
}

func (d *testDatabases) exec(t *testing.T, db *sql.DB, qs ...string) {
	t.Helper()
	for _, q := range qs {
		if _, err := db.ExecContext(context.Background(), strings.ReplaceAll(q, "$S", d.schema)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func (d *testDatabases) both(t *testing.T, qs ...string) {
	t.Helper()
	d.exec(t, d.src, qs...)
	d.exec(t, d.tgt, qs...)
}

// connect starts the server with cfg (source and target filled in) and
// returns a connected client session.
func (d *testDatabases) connect(t *testing.T, cfg Config, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	cfg.SourceDSN, cfg.TargetDSN = d.srcDSN, d.tgtDSN
	if cfg.Scope.Schemas == nil {
		cfg.Scope = baseline.Scope{Schemas: []string{d.schema}}
	}
	srv, state := New(cfg)
	t.Cleanup(func() { state.Close() })
	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, serverT, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, opts).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

// call calls a tool and decodes its structured result into out.  It returns
// the error text of a tool error, "" on success.
func call(t *testing.T, cs *mcp.ClientSession, params *mcp.CallToolParams, out any) string {
	t.Helper()
	res, err := cs.CallTool(context.Background(), params)
	if err != nil {
		t.Fatalf("%s: %v", params.Name, err)
	}
	if res.IsError {
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return b.String()
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s: decode %s: %v", params.Name, raw, err)
	}
	return ""
}

func tool(name string, args map[string]any) *mcp.CallToolParams {
	return &mcp.CallToolParams{Name: name, Arguments: args}
}

// setupOrders creates the tables of most tests: orders differs by one
// changed, one missing and one extra row; tags (no primary key) is equal;
// only_src is on the source only.
func setupOrders(t *testing.T, d *testDatabases) {
	d.both(t,
		"CREATE TABLE $S.orders (id int PRIMARY KEY, note text)",
		"INSERT INTO $S.orders SELECT g, 'n' || g FROM generate_series(1, 2000) g",
		"CREATE TABLE $S.tags (tag text)",
		"INSERT INTO $S.tags VALUES ('a'), ('a'), ('b')")
	d.exec(t, d.src, "CREATE TABLE $S.only_src (i int)")
	d.exec(t, d.tgt,
		"UPDATE $S.orders SET note = 'x' WHERE id = 7",
		"DELETE FROM $S.orders WHERE id = 8",
		"INSERT INTO $S.orders VALUES (9999, 'new')")
}

func TestIntegrationMCPListTools(t *testing.T) {
	d := newTestDatabases(t)
	cs := d.connect(t, Config{}, nil)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range res.Tools {
		names[tl.Name] = true
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("%s: not annotated read-only", tl.Name)
		}
		if tl.OutputSchema == nil {
			t.Errorf("%s: no output schema", tl.Name)
		}
	}
	for _, want := range []string{"compare_tables", "diff_table", "recheck_rows"} {
		if !names[want] {
			t.Errorf("tool %s missing (have %v)", want, names)
		}
	}
	if init := cs.InitializeResult(); init == nil || !strings.Contains(init.Instructions, "recheck_rows") {
		t.Errorf("instructions missing: %+v", init)
	}
}

func TestIntegrationMCPCompareTables(t *testing.T) {
	d := newTestDatabases(t)
	setupOrders(t, d)

	var progress []string
	var mu sync.Mutex
	cs := d.connect(t, Config{}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			defer mu.Unlock()
			progress = append(progress, req.Params.Message)
		},
	})

	params := tool("compare_tables", nil)
	params.SetProgressToken("p1")
	var out compareTablesOut
	if e := call(t, cs, params, &out); e != "" {
		t.Fatal(e)
	}
	want := tableSummary{Tables: 3, Equal: 1, Different: 1, OnlyInSource: 1}
	if out.Summary != want {
		t.Fatalf("summary %+v, want %+v", out.Summary, want)
	}
	if len(out.Tables) != 2 || out.Tables[0].Name != "only_src" || out.Tables[1].Name != "orders" {
		t.Fatalf("tables (equal ones left out): %+v", out.Tables)
	}
	o := out.Tables[1]
	if o.Status != "different" || o.SourceRows != 2000 || o.TargetRows != 2000 || o.DifferingBuckets == 0 ||
		len(o.Key) != 1 || o.Key[0] != "id" {
		t.Fatalf("orders: %+v", o)
	}
	if out.Source.ExtensionVersion == "" || out.Source.ExtensionVersion != out.Target.ExtensionVersion {
		t.Fatalf("side info: %+v %+v", out.Source, out.Target)
	}
	// Progress notifications arrive asynchronously; the tool call has
	// returned, so give them a moment.
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(progress)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	got := strings.Join(progress, ";")
	mu.Unlock()
	if !strings.Contains(got, "comparing "+d.schema+".orders") || !strings.Contains(got, "comparing "+d.schema+".tags") {
		t.Fatalf("progress: %q", got)
	}

	// include_equal, a narrowing pattern and a limit.
	out = compareTablesOut{}
	if e := call(t, cs, tool("compare_tables", map[string]any{"include_equal": true, "tables": []string{"tags"}}), &out); e != "" {
		t.Fatal(e)
	}
	if out.Summary.Tables != 1 || len(out.Tables) != 1 || out.Tables[0].Name != "tags" || out.Tables[0].Status != "equal" {
		t.Fatalf("narrowed: %+v", out)
	}
	out = compareTablesOut{}
	if e := call(t, cs, tool("compare_tables", map[string]any{"include_equal": true, "limit": 2}), &out); e != "" {
		t.Fatal(e)
	}
	if len(out.Tables) != 2 || !out.Truncated {
		t.Fatalf("limit: %+v", out)
	}
	if e := call(t, cs, tool("compare_tables", map[string]any{"limit": -1}), &out); !strings.Contains(e, "limit must be") {
		t.Fatalf("bad limit: %q", e)
	}
}

func TestIntegrationMCPDiffAndRecheck(t *testing.T) {
	d := newTestDatabases(t)
	setupOrders(t, d)
	cs := d.connect(t, Config{}, nil)
	args := map[string]any{"schema": d.schema, "name": "orders"}

	var out diffTableOut
	if e := call(t, cs, tool("diff_table", args), &out); e != "" {
		t.Fatal(e)
	}
	if out.Status != "different" || !out.RowsListed || out.TotalRows != 3 || len(out.Rows) != 3 || out.NextCursor != "" {
		t.Fatalf("diff: %+v", out)
	}
	if out.KeysShown {
		t.Fatal("keys shown without show_keys")
	}
	kinds := map[string]string{} // kind -> key hash
	for _, r := range out.Rows {
		if r.Key != nil {
			t.Fatalf("key returned without show_keys: %+v", r)
		}
		if b, err := tablediff.BucketOf(r.KeyHash, out.Buckets); err != nil || b != r.Bucket {
			t.Fatalf("row %+v: BucketOf = %d, %v", r, b, err)
		}
		kinds[r.Kind] = r.KeyHash
	}
	if len(kinds) != 3 {
		t.Fatalf("kinds: %v", kinds)
	}

	// Paging.
	var page1, page2 diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders", "limit": 2}), &page1); e != "" {
		t.Fatal(e)
	}
	if len(page1.Rows) != 2 || page1.NextCursor != "2" {
		t.Fatalf("page 1: %+v", page1)
	}
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders", "limit": 2, "cursor": page1.NextCursor}), &page2); e != "" {
		t.Fatal(e)
	}
	if len(page2.Rows) != 1 || page2.NextCursor != "" || page2.Rows[0].KeyHash == page1.Rows[0].KeyHash {
		t.Fatalf("page 2: %+v", page2)
	}

	// Repair the changed row and delete the extra one on the target: the
	// changed key is equal now, the extra key absent, the missing one still
	// missing.
	d.exec(t, d.tgt,
		"UPDATE $S.orders SET note = 'n7' WHERE id = 7",
		"DELETE FROM $S.orders WHERE id = 9999")
	var re recheckOut
	hashes := []string{kinds["changed"], kinds["extra"], kinds["missing"], strings.ToUpper(kinds["missing"])}
	if e := call(t, cs, tool("recheck_rows", map[string]any{"schema": d.schema, "name": "orders", "key_hashes": hashes}), &re); e != "" {
		t.Fatal(e)
	}
	got := []string{}
	for _, r := range re.Rows {
		got = append(got, r.Kind)
		if r.Key != nil {
			t.Fatalf("key returned without show_keys: %+v", r)
		}
	}
	if strings.Join(got, ",") != "equal,absent,missing" || re.Resolved != 2 || re.StillDiffer != 1 {
		t.Fatalf("recheck: %+v", re)
	}

	// Argument errors are tool errors.
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"diff_table", map[string]any{"schema": d.schema, "name": "nope"}, "not found"},
		{"diff_table", map[string]any{"schema": "public", "name": "orders"}, "not found"},
		{"diff_table", map[string]any{"schema": d.schema, "name": "orders", "cursor": "x"}, "invalid cursor"},
		{"recheck_rows", map[string]any{"schema": d.schema, "name": "orders", "key_hashes": []string{"12"}}, "16 hex digits"},
		{"recheck_rows", map[string]any{"schema": d.schema, "name": "orders", "key_hashes": []string{}}, "key_hashes must hold"},
		{"recheck_rows", map[string]any{"schema": d.schema, "name": "only_src", "key_hashes": []string{kinds["missing"]}}, "only_in_source"},
	} {
		var ignored any
		if e := call(t, cs, tool(tc.name, tc.args), &ignored); !strings.Contains(e, tc.want) {
			t.Errorf("%s %v: error %q, want %q", tc.name, tc.args, e, tc.want)
		}
	}

	// An unknown key column is an error of the table, as in compare.
	var badKey diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders", "key": []string{"nope"}}), &badKey); e != "" ||
		badKey.Status != "error" || !strings.Contains(badKey.Reason, "nope") {
		t.Fatalf("unknown key column: %q %+v", e, badKey)
	}

	// An empty key selects the whole row: a changed row becomes a missing
	// and an extra one (row 8 is still missing).
	d.exec(t, d.tgt, "UPDATE $S.orders SET note = 'y' WHERE id = 10")
	var whole diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders", "key": []string{}}), &whole); e != "" {
		t.Fatal(e)
	}
	wholeKinds := map[string]int{}
	for _, r := range whole.Rows {
		wholeKinds[r.Kind]++
	}
	if whole.Key == nil || len(whole.Key) != 0 || wholeKinds["missing"] != 2 || wholeKinds["extra"] != 1 || wholeKinds["changed"] != 0 {
		t.Fatalf("whole-row key: %v %+v", wholeKinds, whole)
	}

	// diff_table of a table with no differing rows, and on one side only.
	var eq, one diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "tags"}), &eq); e != "" || eq.Status != "equal" || len(eq.Rows) != 0 {
		t.Fatalf("equal table: %q %+v", e, eq)
	}
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "only_src"}), &one); e != "" || one.Status != "only_in_source" {
		t.Fatalf("one side: %q %+v", e, one)
	}
}

func TestIntegrationMCPShowKeysAndMaxRows(t *testing.T) {
	d := newTestDatabases(t)
	setupOrders(t, d)
	d.exec(t, d.tgt, "DELETE FROM $S.tags WHERE tag = 'b'")

	cs := d.connect(t, Config{ShowKeys: []string{d.schema + ".orders"}}, nil)
	var out diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders"}), &out); e != "" {
		t.Fatal(e)
	}
	keys := map[string]string{}
	for _, r := range out.Rows {
		if r.Key == nil {
			t.Fatalf("key left out: %+v", r)
		}
		keys[*r.Key] = r.Kind
	}
	if !out.KeysShown || keys["(7)"] != "changed" || keys["(8)"] != "missing" || keys["(9999)"] != "extra" {
		t.Fatalf("keys: %v (%+v)", keys, out)
	}
	// tags is not in show_keys: its key is the whole row.
	var tags diffTableOut
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "tags"}), &tags); e != "" {
		t.Fatal(e)
	}
	if tags.KeysShown || len(tags.Rows) != 1 || tags.Rows[0].Key != nil {
		t.Fatalf("tags: %+v", tags)
	}
	var re recheckOut
	if e := call(t, cs, tool("recheck_rows", map[string]any{"schema": d.schema, "name": "orders",
		"key_hashes": []string{out.Rows[0].KeyHash}}), &re); e != "" {
		t.Fatal(e)
	}
	if !re.KeysShown || len(re.Rows) != 1 || re.Rows[0].Key == nil {
		t.Fatalf("recheck keys: %+v", re)
	}

	// Above max-rows only the counts are returned, with a hint.
	cs = d.connect(t, Config{MaxRows: 1}, nil)
	out = diffTableOut{}
	if e := call(t, cs, tool("diff_table", map[string]any{"schema": d.schema, "name": "orders", "buckets": 1}), &out); e != "" {
		t.Fatal(e)
	}
	if out.RowsListed || len(out.Rows) != 0 || out.RowsInDifferingBuckets != 2000 ||
		!strings.Contains(out.Hint, "the 1 differing buckets hold 2000 rows, more than this server reads (1)") ||
		!strings.Contains(out.Hint, "more buckets (now 1)") {
		t.Fatalf("max rows: %+v", out)
	}
}

// TestIntegrationMCPBucketOf checks tablediff.BucketOf against the bucket the
// extension assigns, for several bucket counts.
func TestIntegrationMCPBucketOf(t *testing.T) {
	d := newTestDatabases(t)
	d.exec(t, d.src,
		"CREATE TABLE $S.h (id bigint PRIMARY KEY)",
		"INSERT INTO $S.h SELECT g FROM generate_series(1, 3000) g")
	for _, n := range []int{1, 7, 1024, tablediff.MaxBuckets} {
		rows, err := d.src.QueryContext(context.Background(),
			"SELECT bucket, encode(key_hash, 'hex') FROM pg_table_row_checksums($1::regclass, $2)",
			d.schema+".h", n)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for rows.Next() {
			var bucket int
			var hash string
			if err := rows.Scan(&bucket, &hash); err != nil {
				t.Fatal(err)
			}
			if got, err := tablediff.BucketOf(hash, n); err != nil || got != bucket {
				t.Fatalf("n=%d hash %s: BucketOf = %d, %v; extension %d", n, hash, got, err, bucket)
			}
			count++
		}
		rows.Close()
		if count != 3000 {
			t.Fatalf("n=%d: %d rows", n, count)
		}
	}
}
