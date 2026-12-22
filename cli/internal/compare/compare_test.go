package compare

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

func TestSummarize(t *testing.T) {
	tables := []Table{
		{Status: Equal},
		{Status: Different, Rows: []tablediff.RowDiff{
			{Kind: tablediff.Missing}, {Kind: tablediff.Missing},
			{Kind: tablediff.Extra}, {Kind: tablediff.Changed},
		}},
		{Status: OnlyInSource},
		{Status: OnlyInTarget},
		{Status: SchemaDiffers},
		{Status: Error},
	}
	got := Summarize(tables)
	want := Summary{Tables: 6, Equal: 1, Different: 1, OnlyInSource: 1, OnlyInTarget: 1,
		SchemaDiffers: 1, Errors: 1, MissingRows: 2, ExtraRows: 1, ChangedRows: 1}
	if got != want {
		t.Fatalf("Summarize = %+v, want %+v", got, want)
	}
}

func TestHasDifferences(t *testing.T) {
	if (Summary{Tables: 2, Equal: 2}).HasDifferences() {
		t.Fatal("all equal: HasDifferences = true")
	}
	for _, s := range []Summary{
		{Different: 1}, {OnlyInSource: 1}, {OnlyInTarget: 1}, {SchemaDiffers: 1}, {Errors: 1},
	} {
		if !s.HasDifferences() {
			t.Fatalf("%+v: HasDifferences = false", s)
		}
	}
}

// --preflight finds some of what Run warns about too; a report has it once.
func TestAddWarnings(t *testing.T) {
	r := Report{Warnings: []string{"a", "b"}}
	r.AddWarnings([]string{"b", "c"})
	if got := strings.Join(r.Warnings, ","); got != "a,b,c" {
		t.Errorf("warnings = %s", got)
	}
}

// The JSON report has the warnings, which --quiet hides on stderr, and no
// empty field without them.
func TestReportJSONWarnings(t *testing.T) {
	for _, tc := range []struct {
		warnings []string
		want     bool
	}{{[]string{"w"}, true}, {nil, false}} {
		out, err := json.Marshal(Report{Warnings: tc.warnings})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(out), `"warnings":["w"]`); got != tc.want {
			t.Errorf("warnings %q in %s: %v, want %v", tc.warnings, out, got, tc.want)
		}
	}
}

func TestUnknownKeyTableError(t *testing.T) {
	err := &UnknownKeyTableError{Table: "public.t"}
	if got, want := err.Error(), "key: table public.t is not in the source scope"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
