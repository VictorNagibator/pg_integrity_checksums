package compare

import (
	"context"
	"slices"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// RecheckReport compares the listed rows of every different table again, in
// the snapshots of source and target, which must be newer than those of the
// report.  Rows that are equal or on neither side now were in flight: they
// are dropped and counted in Table.ResolvedRows, and a table without any
// other difference becomes equal.
//
// A table without listed rows (Options.MaxRows) stays different.  A table
// that cannot be read again becomes an error, never equal.
func RecheckReport(ctx context.Context, source, target *pgdb.Side, scope baseline.Scope, report *Report) {
	for i := range report.Tables {
		t := &report.Tables[i]
		if t.Status != Different || !t.RowsListed || len(t.Rows) == 0 {
			continue
		}
		bucketOf := make(map[string]int, len(t.Rows))
		var hashes []string
		for _, r := range t.Rows {
			if _, ok := bucketOf[r.KeyHash]; !ok {
				hashes = append(hashes, r.KeyHash)
			}
			bucketOf[r.KeyHash] = r.Bucket
		}
		// The key of the first pass, whatever it came from.
		rows, _, err := Recheck(ctx, source, target, t.Schema, t.Name,
			TableOptions{Scope: scope, Key: t.Key, ExplicitKey: true}, hashes)
		if err != nil {
			t.Status = Error
			t.Reason = "recheck: " + err.Error()
			continue
		}
		before := len(t.Rows)
		t.Rows = nil
		t.DifferingBuckets = nil
		for _, r := range rows {
			if r.Kind == RecheckEqual || r.Kind == RecheckAbsent {
				continue
			}
			b := bucketOf[r.KeyHash]
			t.Rows = append(t.Rows, tablediff.RowDiff{Kind: r.Kind, Key: r.Key, Bucket: b, KeyHash: r.KeyHash,
				SourceChecksum: r.SourceChecksum, TargetChecksum: r.TargetChecksum})
			if !slices.Contains(t.DifferingBuckets, b) {
				t.DifferingBuckets = append(t.DifferingBuckets, b)
			}
		}
		slices.Sort(t.DifferingBuckets)
		t.RowsInBuckets = 0
		for _, b := range t.DifferingBuckets {
			t.RowsInBuckets += t.bucketRows[b]
		}
		t.ResolvedRows = max(before-len(t.Rows), 0)
		if len(t.Rows) == 0 {
			t.Status = Equal
			t.RowsListed = false
		}
	}
	report.Rechecked = true
	report.Summary = Summarize(report.Tables)
}
