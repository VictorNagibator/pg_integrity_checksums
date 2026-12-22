package pgdb

import (
	"context"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

func TestMatchesScopeDefaults(t *testing.T) {
	scope := baseline.NewScope()
	tests := []struct {
		name string
		c    Candidate
		want bool
	}{
		{"user-table", Candidate{Kind: baseline.ObjectTable, Schema: "public", Name: "t"}, true},
		{"user-index", Candidate{Kind: baseline.ObjectIndex, Schema: "public", Name: "i", TableSchema: "public", TableName: "t"}, true},
		{"system-table", Candidate{Kind: baseline.ObjectTable, Schema: "pg_catalog", Name: "pg_class"}, false},
		{"toast-table", Candidate{Kind: baseline.ObjectTable, Schema: "pg_toast", Name: "x"}, false},
		{"information", Candidate{Kind: baseline.ObjectTable, Schema: "information_schema", Name: "tables"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchesScope(tc.c, scope); got != tc.want {
				t.Fatalf("matchesScope = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchesScopeFilters(t *testing.T) {
	scope := baseline.NewScope()
	scope.Schemas = []string{"app"}
	scope.ExcludeTables = []string{"app.secret"}
	scope.IncludeIndexes = false
	if !matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "app", Name: "t"}, scope) {
		t.Fatal("expected app.t")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "other", Name: "t"}, scope) {
		t.Fatal("unexpected other.t")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectIndex, Schema: "app", Name: "i", TableSchema: "app", TableName: "t"}, scope) {
		t.Fatal("indexes should be disabled")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "app", Name: "secret"}, scope) {
		t.Fatal("secret should be excluded")
	}
}

func TestMatchesScopeGlobs(t *testing.T) {
	scope := baseline.NewScope()
	scope.Schemas = []string{"app_*"}
	scope.Tables = []string{"orders_*"}
	scope.ExcludeTables = []string{"orders_tmp_*"}
	if !matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "app_prod", Name: "orders_2026"}, scope) {
		t.Fatal("glob should match")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "app_prod", Name: "customers"}, scope) {
		t.Fatal("table glob should not match")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "other", Name: "orders_2026"}, scope) {
		t.Fatal("schema glob should not match")
	}
	if matchesScope(Candidate{Kind: baseline.ObjectTable, Schema: "app_prod", Name: "orders_tmp_1"}, scope) {
		t.Fatal("excluded glob should not match")
	}
}

// A slash is an ordinary character of a name, not a separator of a path.
func TestMatchesScopeSlash(t *testing.T) {
	c := Candidate{Kind: baseline.ObjectTable, Schema: "app/eu", Name: "a/b"}
	for _, tc := range []struct {
		schema, table string
		want          bool
	}{
		{"*", "*", true},
		{"app*", "*", true},
		{"app?eu", "a?b", true},
		{"app/eu", "a/b", true},
		{"app/*", "app/eu.a/*", true},
		{"*", "a[/]b", true},
		{"*", "*.*", true},
		{"app", "*", false},
		{"*", "a", false},
	} {
		scope := baseline.NewScope()
		scope.Schemas = []string{tc.schema}
		scope.Tables = []string{tc.table}
		if got := matchesScope(c, scope); got != tc.want {
			t.Errorf("schema %q, table %q: match = %v, want %v", tc.schema, tc.table, got, tc.want)
		}
	}
	scope := baseline.NewScope()
	scope.ExcludeTables = []string{"a*"}
	if matchesScope(c, scope) {
		t.Error("the table is not excluded")
	}
}

func TestMatchesScopeTableFilterAppliesToIndexes(t *testing.T) {
	scope := baseline.NewScope()
	scope.Tables = []string{"app.orders"}
	idx := Candidate{Kind: baseline.ObjectIndex, Schema: "app", Name: "orders_pkey", TableSchema: "app", TableName: "orders"}
	other := Candidate{Kind: baseline.ObjectIndex, Schema: "app", Name: "x", TableSchema: "app", TableName: "other"}
	if !matchesScope(idx, scope) {
		t.Fatal("index on selected table should match")
	}
	if matchesScope(other, scope) {
		t.Fatal("index on other table should not match")
	}
}

func TestStatsEqual(t *testing.T) {
	base := &baseline.TableStats{Relfilenode: 1, Inserted: 2, Updated: 3, Deleted: 4}
	if !statsEqual(base, &baseline.TableStats{Relfilenode: 1, Inserted: 2, Updated: 3, Deleted: 4}) {
		t.Fatal("equal stats should match")
	}
	if statsEqual(&baseline.TableStats{Relfilenode: 1}, &baseline.TableStats{Relfilenode: 1}) {
		t.Fatal("all-zero counters must not be used as proof")
	}
	if statsEqual(base, &baseline.TableStats{Relfilenode: 1, Inserted: 1}) {
		t.Fatal("counter regression must not match")
	}
	if statsEqual(base, &baseline.TableStats{Relfilenode: 2, Inserted: 2, Updated: 3, Deleted: 4}) {
		t.Fatal("relfilenode change must not match")
	}
}

func TestReusableObject(t *testing.T) {
	hash := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	table := Candidate{Kind: baseline.ObjectTable, Schema: "app", Name: "t"}
	tableKey := candidateKey(table)
	stats := &baseline.TableStats{Relfilenode: 10, Inserted: 1}
	prior := map[string]baseline.Object{
		tableKey: {Kind: baseline.ObjectTable, Schema: "app", Name: "t", Status: baseline.StatusOK, Checksum: "7", SchemaHash: hash, Stats: stats},
	}
	hashes := map[string]objectHashes{tableKey: {schema: hash}}
	statsByKey := map[string]*baseline.TableStats{tableKey: {Relfilenode: 10, Inserted: 1}}
	current := baseline.Object{Kind: baseline.ObjectTable, Schema: "app", Name: "t", SchemaHash: hash, Stats: statsByKey[tableKey]}
	reused, ok := reusableObject(table, current, prior, hashes, statsByKey)
	if !ok || reused.Checksum != "7" {
		t.Fatalf("table should be reusable: %#v %v", reused, ok)
	}

	current.SchemaHash = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if _, ok := reusableObject(table, current, prior, hashes, statsByKey); ok {
		t.Fatal("schema change must prevent reuse")
	}

	idx := Candidate{Kind: baseline.ObjectIndex, Schema: "app", Name: "t_pkey", TableSchema: "app", TableName: "t"}
	idxKey := candidateKey(idx)
	prior[idxKey] = baseline.Object{Kind: baseline.ObjectIndex, Schema: "app", Name: "t_pkey", TableSchema: "app", TableName: "t", Status: baseline.StatusOK, Checksum: "8", SchemaHash: hash}
	hashes[idxKey] = objectHashes{schema: hash}
	idxCurrent := baseline.Object{Kind: baseline.ObjectIndex, Schema: "app", Name: "t_pkey", TableSchema: "app", TableName: "t", SchemaHash: hash}
	if reused, ok := reusableObject(idx, idxCurrent, prior, hashes, statsByKey); !ok || reused.Checksum != "8" {
		t.Fatalf("index should be reusable: %#v %v", reused, ok)
	}

	// The expressions of a table are only in the hash of the table.
	hashes[tableKey] = objectHashes{schema: hash, definition: hash}
	if _, ok := reusableObject(idx, idxCurrent, prior, hashes, statsByKey); ok {
		t.Fatal("a changed expression of the table must prevent reuse of its index")
	}
}

func TestIsSystemSchema(t *testing.T) {
	for _, name := range []string{"pg_catalog", "information_schema", "pg_toast", "pg_temp_3", "pg_toast_temp_3"} {
		if !isSystemSchema(name) {
			t.Fatalf("%s should be system", name)
		}
	}
	for _, name := range []string{"public", "app", "pg_custom"} {
		if isSystemSchema(name) {
			t.Fatalf("%s should not be system", name)
		}
	}
}

func TestMatchesScopeSequences(t *testing.T) {
	owned := Candidate{Kind: baseline.ObjectSequence, Schema: "app", Name: "orders_id_seq", TableSchema: "app", TableName: "orders"}
	free := Candidate{Kind: baseline.ObjectSequence, Schema: "app", Name: "invoice_no"}

	scope := baseline.NewScope()
	if !matchesScope(owned, scope) || !matchesScope(free, scope) {
		t.Fatal("sequences are in the default scope")
	}

	// Table filters apply to the owning table, like for indexes.
	scope.Tables = []string{"app.orders"}
	if !matchesScope(owned, scope) {
		t.Fatal("owned sequence should follow its table")
	}
	if matchesScope(free, scope) {
		t.Fatal("unowned sequence matches by its own name only")
	}
	scope.Tables = []string{"app.invoice_no"}
	if !matchesScope(free, scope) {
		t.Fatal("unowned sequence should match by name")
	}
	scope.Tables = nil
	scope.ExcludeTables = []string{"app.orders"}
	if matchesScope(owned, scope) {
		t.Fatal("excluding a table excludes its sequences")
	}

	scope = baseline.NewScope()
	scope.IncludeSequences = false
	if matchesScope(owned, scope) || matchesScope(free, scope) {
		t.Fatal("sequences should be disabled")
	}
}

func TestObjectKind(t *testing.T) {
	for relkind, want := range map[string]string{
		"r": baseline.ObjectTable, "p": baseline.ObjectTable, "m": baseline.ObjectTable,
		"i": baseline.ObjectIndex, "I": baseline.ObjectIndex,
		"S": baseline.ObjectSequence, "v": "", "f": "",
	} {
		if got := objectKind(relkind); got != want {
			t.Errorf("objectKind(%q) = %q, want %q", relkind, got, want)
		}
	}
}

func TestVersionLess(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"2.8.0", "2.9.0", true},
		{"2.9.0", "2.9.0", false},
		{"2.10.0", "2.9.0", false},
		{"2.9.1", "2.9.0", false},
		{"2.2", "2.9.0", true},
		{"3.0.0", "2.9.0", false},
		{"2.9", "2.9.0", false},
		{"1.99.99", "2.0.0", true},
		// A non-numeric component stops the comparison: equal from there on.
		{"2.9.0dev", "2.9.0", false},
		{"2.8.0", "2.x.0", false},
		{"1.0.0", "2.x", true},
	} {
		if got := versionLess(tc.a, tc.b); got != tc.want {
			t.Fatalf("versionLess(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestValidateScope(t *testing.T) {
	ok := baseline.Scope{Schemas: []string{"app_*"}, ExcludeTables: []string{"app.[st]*"}}
	if err := ValidateScope(ok); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []baseline.Scope{
		{Schemas: []string{"app["}},
		{ExcludeSchemas: []string{"[a-"}},
		{Tables: []string{"app.t", "app.[t"}},
		{ExcludeTables: []string{"app.[secret"}},
	} {
		if err := ValidateScope(bad); err == nil {
			t.Errorf("%+v: malformed pattern accepted", bad)
		}
		// Discover must fail before it runs a query.
		if _, err := Discover(context.Background(), nil, bad); err == nil {
			t.Errorf("%+v: Discover accepted a malformed pattern", bad)
		}
	}
}
