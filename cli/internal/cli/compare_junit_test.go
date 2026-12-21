package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// A table that became equal by a recheck passes, and the report says so.
func TestCompareJUnitResolvedRows(t *testing.T) {
	var out bytes.Buffer
	if err := writeCompareJUnit(&out, compare.Report{Tables: []compare.Table{
		{Schema: "s", Name: "flight", Status: compare.Equal, ResolvedRows: 3},
		{Schema: "s", Name: "same", Status: compare.Equal},
	}}); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, `failures="0"`) || strings.Count(s, "<system-out>") != 1 ||
		!strings.Contains(s, "<system-out>resolved_rows=3</system-out>") {
		t.Fatalf("junit: %s", s)
	}
}
