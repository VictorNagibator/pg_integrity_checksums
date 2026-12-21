package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// readMetrics checks the syntax of every line and returns the samples.
func readMetrics(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sample := regexp.MustCompile(`^([a-z_]+\{[a-z_]+="(?:[^"\\]|\\.)*"(?:,[a-z_]+="(?:[^"\\]|\\.)*")*\}) ([0-9.]+)$`)
	out := map[string]string{}
	described := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if f := strings.Fields(line); f[0] == "#" {
			if described[f[1]+f[2]] {
				t.Errorf("second %s of %s", f[1], f[2])
			}
			described[f[1]+f[2]] = true
			continue
		}
		m := sample.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("not a sample: %q", line)
		}
		if name, _, _ := strings.Cut(m[1], "{"); !described["HELP"+name] || !described["TYPE"+name] {
			t.Errorf("%s has no HELP or TYPE", name)
		}
		if _, dup := out[m[1]]; dup {
			t.Errorf("duplicate sample %s", m[1])
		}
		out[m[1]] = m[2]
	}
	return out
}

func TestMetricsVerify(t *testing.T) {
	t.Setenv("PGICS_PROFILE", "")
	path := filepath.Join(t.TempDir(), "pgics.prom")
	if err := os.WriteFile(path, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := newMetricsFile(path, "verify", "dir/prod.json", "-")
	if err != nil {
		t.Fatal(err)
	}
	b := &baseline.Baseline{Database: "a\"b\\c\nd", Kind: "logical"}
	if err := m.verify("prod", "dir/prod.json", b, baseline.Summary{OK: 7, Changed: 2, SchemaChanged: 3, New: 4, Missing: 5, Skipped: 6}, true); err != nil {
		t.Fatal(err)
	}
	got := readMetrics(t, path)
	labels := `{profile="prod",baseline="prod.json",database="a\"b\\c\nd",kind="logical"`
	for status, want := range map[string]string{"ok": "7", "changed": "2", "schema_changed": "3", "new": "4", "missing": "5", "skipped": "6"} {
		if key := `pg_integrity_checksums_verify_objects` + labels + `,status="` + status + `"}`; got[key] != want {
			t.Errorf("%s = %q, want %s", key, got[key], want)
		}
	}
	if got["pg_integrity_checksums_verify_failed"+labels+"}"] != "1" {
		t.Errorf("failed is not 1: %v", got)
	}
	if got["pg_integrity_checksums_verify_last_run_timestamp_seconds"+labels+"}"] == "" {
		t.Errorf("no timestamp: %v", got)
	}

	// The collector runs as another user, and no temporary file stays.
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Errorf("files left: %v", entries)
	}
}

func TestMetricsCompare(t *testing.T) {
	t.Setenv("PGICS_PROFILE", "replica")
	path := filepath.Join(t.TempDir(), "pgics.prom")
	m, err := newMetricsFile(path, "compare", "-")
	if err != nil {
		t.Fatal(err)
	}
	r := compare.Report{
		Source:          compare.SideInfo{Database: "app"},
		Target:          compare.SideInfo{Database: "app2"},
		Summary:         compare.Summary{Equal: 1, Different: 2, OnlyInSource: 3, OnlyInTarget: 4, SchemaDiffers: 5, Errors: 6, MissingRows: 7, ExtraRows: 8, ChangedRows: 9},
		SequenceSummary: &compare.SequenceSummary{Equal: 10, Different: 11},
	}
	if err := m.compare("", r, false); err != nil {
		t.Fatal(err)
	}
	got := readMetrics(t, path)
	labels := `{profile="replica",source_database="app",target_database="app2"`
	for key, want := range map[string]string{
		"tables" + labels + `,status="equal"}`:          "1",
		"tables" + labels + `,status="different"}`:      "2",
		"tables" + labels + `,status="only_in_source"}`: "3",
		"tables" + labels + `,status="only_in_target"}`: "4",
		"tables" + labels + `,status="schema_differs"}`: "5",
		"tables" + labels + `,status="error"}`:          "6",
		"differing_rows" + labels + `,kind="missing"}`:  "7",
		"differing_rows" + labels + `,kind="extra"}`:    "8",
		"differing_rows" + labels + `,kind="changed"}`:  "9",
		"sequences" + labels + `,status="equal"}`:       "10",
		"sequences" + labels + `,status="different"}`:   "11",
		"failed" + labels + "}":                         "0",
	} {
		if key = "pg_integrity_checksums_compare_" + key; got[key] != want {
			t.Errorf("%s = %q, want %s", key, got[key], want)
		}
	}
}

func TestMetricsFilePath(t *testing.T) {
	dir := t.TempDir()
	for _, bad := range [][]string{
		{"-"},
		{filepath.Join(dir, "metrics.txt")},
		{filepath.Join(dir, "missing", "m.prom")},
		{filepath.Join(dir, "m.prom"), filepath.Join(dir, "m.prom")},
	} {
		if _, err := newMetricsFile(bad[0], "verify", bad[1:]...); err == nil || !strings.Contains(err.Error(), "--metrics-file") {
			t.Errorf("%v: %v", bad, err)
		}
	}
	m, err := newMetricsFile("", "verify")
	if m != nil || err != nil {
		t.Fatalf("no path: %v, %v", m, err)
	}
	if err := m.verify("", "", nil, baseline.Summary{}, true); err != nil {
		t.Errorf("nil metrics: %v", err)
	}
}
