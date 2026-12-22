package cli

import (
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// compare.Run warns about the extension versions itself, so the JSON report
// must not have the finding of --preflight as well.
func TestReportedByPreflightOnly(t *testing.T) {
	for _, tc := range []struct {
		severity, check string
		want            bool
	}{
		{compare.SeverityWarning, "publications", true},
		{compare.SeverityWarning, "extension_version", false},
		{compare.SeverityInfo, "sequences", false},
	} {
		if got := reportedByPreflightOnly(compare.Finding{Severity: tc.severity, Check: tc.check}); got != tc.want {
			t.Errorf("%s %s: %v, want %v", tc.severity, tc.check, got, tc.want)
		}
	}
}
