package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
)

// metricsFile writes the result of a verify or compare run in the Prometheus
// text format, for the textfile collector of node_exporter.
//
// Only a run that got a result writes the file.  After a failed run the last
// result stays, with its old timestamp: alerts have to check its age.
type metricsFile struct {
	path    string
	prefix  string // of the metric names
	labels  []metricLabel
	started time.Time
	buf     strings.Builder
}

type metricLabel struct{ name, value string }

// newMetricsFile checks the path before the run, so that a mistake in it does
// not cost a long one.  others are files of the same run, which the metrics
// must not replace.
func newMetricsFile(path, command string, others ...string) (*metricsFile, error) {
	if path == "" {
		return nil, nil
	}
	if path == "-" || !strings.HasSuffix(path, ".prom") {
		return nil, errors.New("--metrics-file must name a .prom file: the textfile collector reads no others")
	}
	for _, other := range others {
		if sameFilePath(path, other) {
			return nil, fmt.Errorf("--metrics-file must not overwrite %s", other)
		}
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("--metrics-file: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("--metrics-file: %s is not a directory", filepath.Dir(path))
	}
	return &metricsFile{
		path:    path,
		prefix:  "pg_integrity_checksums_" + command + "_",
		started: time.Now(),
	}, nil
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func (m *metricsFile) sample(name, value string, extra ...metricLabel) {
	m.buf.WriteString(m.prefix + name)
	for i, l := range append(append([]metricLabel(nil), m.labels...), extra...) {
		sep := ","
		if i == 0 {
			sep = "{"
		}
		fmt.Fprintf(&m.buf, `%s%s="%s"`, sep, l.name, labelEscaper.Replace(strings.ToValidUTF8(l.value, "\uFFFD")))
	}
	m.buf.WriteString("} " + value + "\n")
}

func (m *metricsFile) gauge(name, help string) {
	fmt.Fprintf(&m.buf, "# HELP %[1]s%[2]s %[3]s\n# TYPE %[1]s%[2]s gauge\n", m.prefix, name, help)
}

type labelledCount struct {
	label string
	count int
}

func (m *metricsFile) counts(name, help, label string, counts []labelledCount) {
	m.gauge(name, help)
	for _, c := range counts {
		m.sample(name, fmt.Sprint(c.count), metricLabel{label, c.label})
	}
}

// write adds the metrics that every command has and replaces the file.
func (m *metricsFile) write(failed bool) error {
	now := time.Now()
	value := "0"
	if failed {
		value = "1"
	}
	m.gauge("failed", "1 when the last completed run found differences (for verify, those chosen by --fail-on).")
	m.sample("failed", value)
	m.gauge("duration_seconds", "Duration of the last completed run.")
	m.sample("duration_seconds", fmt.Sprintf("%.3f", now.Sub(m.started).Seconds()))
	m.gauge("last_run_timestamp_seconds", "Unix time when the last completed run ended.")
	m.sample("last_run_timestamp_seconds", fmt.Sprint(now.Unix()))

	if err := replaceFile(m.path, m.buf.String()); err != nil {
		return fmt.Errorf("--metrics-file: %w", err)
	}
	return nil
}

// replaceFile writes a file in one step: the collector may read it at any
// time.  Everybody can read it, as the collector runs as another user.
func replaceFile(path, content string) error {
	// Not *.prom, which the collector would read.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pgics-metrics-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(content)
	if chmodErr := tmp.Chmod(0o644); err == nil {
		err = chmodErr
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// profileLabel is the profile named by the flag or the environment.
func profileLabel(name string) string {
	if name != "" {
		return name
	}
	return os.Getenv("PGICS_PROFILE")
}

// verify adds the result of a verify.  b is the current state, not the
// baseline: one baseline may be checked against several databases.  A nil
// receiver writes nothing.
func (m *metricsFile) verify(profile, baselinePath string, b *baseline.Baseline, s baseline.Summary, failed bool) error {
	if m == nil {
		return nil
	}
	m.labels = []metricLabel{
		{"profile", profileLabel(profile)},
		{"baseline", filepath.Base(baselinePath)},
		{"database", b.Database},
		{"kind", b.Kind},
	}
	m.counts("objects", "Objects of the last completed run by status.", "status", []labelledCount{
		{"ok", s.OK}, {"changed", s.Changed}, {"schema_changed", s.SchemaChanged},
		{"new", s.New}, {"missing", s.Missing}, {"skipped", s.Skipped},
	})
	return m.write(failed)
}

// compare adds the result of a compare.  A nil receiver writes nothing.
func (m *metricsFile) compare(profile string, r compare.Report, failed bool) error {
	if m == nil {
		return nil
	}
	m.labels = []metricLabel{
		{"profile", profileLabel(profile)},
		{"source_database", r.Source.Database},
		{"target_database", r.Target.Database},
	}
	s := r.Summary
	m.counts("tables", "Tables of the last completed run by status.", "status", []labelledCount{
		{compare.Equal, s.Equal}, {compare.Different, s.Different}, {compare.OnlyInSource, s.OnlyInSource},
		{compare.OnlyInTarget, s.OnlyInTarget}, {compare.SchemaDiffers, s.SchemaDiffers}, {compare.Error, s.Errors},
	})
	m.counts("differing_rows", "Listed differing rows of the last completed run by kind; "+
		"tables over --max-rows are not included.", "kind", []labelledCount{
		{"missing", s.MissingRows}, {"extra", s.ExtraRows}, {"changed", s.ChangedRows},
	})
	if q := r.SequenceSummary; q != nil {
		m.counts("sequences", "Sequences of the last completed run by status.", "status", []labelledCount{
			{compare.Equal, q.Equal}, {compare.Different, q.Different}, {compare.OnlyInSource, q.OnlyInSource},
			{compare.OnlyInTarget, q.OnlyInTarget}, {compare.Error, q.Errors},
		})
	}
	return m.write(failed)
}
