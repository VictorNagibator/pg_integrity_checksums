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

// Warnings go to stderr in the compare command; the JSON report must not
// change shape because of them.
func TestReportJSONOmitsWarnings(t *testing.T) {
	out, err := json.Marshal(Report{Warnings: []string{"w"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "warning") {
		t.Fatalf("warnings in JSON report: %s", out)
	}
}

func TestUnknownKeyTableError(t *testing.T) {
	err := &UnknownKeyTableError{Table: "public.t"}
	if got, want := err.Error(), "key: table public.t is not in the source scope"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}
