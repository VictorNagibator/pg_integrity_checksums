package compare

import (
	"context"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

// A table whose rows are not known must not become equal by a recheck.  The
// databases are not read for it.
func TestRecheckReportKeepsUnlistedTables(t *testing.T) {
	report := Report{Tables: []Table{
		{Schema: "s", Name: "many", Status: Different, RowsInBuckets: 20000, DifferingBuckets: []int{1}},
		{Schema: "s", Name: "none", Status: Different, RowsListed: true, DifferingBuckets: []int{2}},
		{Schema: "s", Name: "gone", Status: OnlyInSource},
	}}
	RecheckReport(context.Background(), nil, nil, baseline.Scope{}, &report)
	if s := report.Summary; s.Different != 2 || s.OnlyInSource != 1 || s.Equal != 0 || !report.HasDifferences() {
		t.Fatalf("summary: %+v", s)
	}
}
