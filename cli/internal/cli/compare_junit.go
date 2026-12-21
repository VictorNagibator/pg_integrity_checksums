package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// writeCompareJUnit writes one test case per table and compared sequence.
// Every status but equal is a failure, as for the exit code.
func writeCompareJUnit(w io.Writer, r compare.Report) error {
	suite := junitSuite{Name: "compare " + r.Source.Database + " -> " + r.Target.Database}
	add := func(kind, schema, name, status, body, note string) {
		tc := junitCase{Name: kind + " " + schema + "." + name, ClassName: kind, SystemOut: note}
		if status != compare.Equal {
			tc.Failure = &junitFailure{Message: status, Body: body}
			suite.Failures++
		}
		suite.Tests++
		suite.Cases = append(suite.Cases, tc)
	}
	for _, t := range r.Tables {
		note := ""
		if t.ResolvedRows > 0 {
			note = fmt.Sprintf("resolved_rows=%d", t.ResolvedRows)
		}
		var b strings.Builder
		b.WriteString(t.Status)
		if t.Reason != "" {
			b.WriteString(" reason=" + t.Reason)
		}
		if t.Status == compare.Different {
			fmt.Fprintf(&b, " source_rows=%d target_rows=%d differing_buckets=%d/%d",
				t.SourceRows, t.TargetRows, len(t.DifferingBuckets), t.Buckets)
			if !t.RowsListed {
				fmt.Fprintf(&b, "\n%d rows in the differing buckets; raise --max-rows to list them", t.RowsInBuckets)
			}
			for _, d := range t.Rows {
				b.WriteString("\n" + d.Kind + " " + d.Key)
			}
		}
		add("table", t.Schema, t.Name, t.Status, b.String(), note)
	}
	for _, q := range r.Sequences {
		body := fmt.Sprintf("%s source_last_value=%s target_last_value=%s",
			q.Status, lastValue(q.SourceLastValue), lastValue(q.TargetLastValue))
		if q.Reason != "" {
			body += " reason=" + q.Reason
		}
		add("sequence", q.Schema, q.Name, q.Status, body, "")
	}
	return encodeJUnit(w, junitTestSuites{Suites: []junitSuite{suite}})
}
