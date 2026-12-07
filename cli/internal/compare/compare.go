// Package compare compares the tables of two live databases row by row
// through the extension's bucket and row checksum functions, without moving
// the table data to the client.  The compare command and the MCP server
// share it; it neither parses flags nor writes output.
package compare

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// Table statuses.
const (
	Equal         = "equal"
	Different     = "different"
	OnlyInSource  = "only_in_source"
	OnlyInTarget  = "only_in_target"
	SchemaDiffers = "schema_differs"
	Error         = "error"
)

// Options configures Run.
type Options struct {
	// Scope selects the tables, as for capture.
	Scope baseline.Scope
	// Keys sets the row key of a table, by "schema.table".  An empty slice
	// selects the whole row.  Tables not listed use the source primary key,
	// or the whole row when there is none.
	Keys map[string][]string
	// Buckets is the number of buckets per table; 0 picks one from the
	// planner estimate (see tablediff.AutoBuckets).
	Buckets int
	// MaxRows lists the rows of a different table only when its differing
	// buckets hold at most this many rows.
	MaxRows int64
	// Progress, when set, is called before each table present on both sides
	// is compared.
	Progress func(schema, name string)
	// Warn, when set, is called with each warning as it arises.  Warnings
	// are also collected in Report.Warnings.
	Warn func(message string)
}

// Table is the result for one table.
type Table struct {
	Schema           string              `json:"schema"`
	Name             string              `json:"name"`
	Status           string              `json:"status"`
	Reason           string              `json:"reason,omitempty"`
	Key              []string            `json:"key"`
	Buckets          int                 `json:"buckets,omitempty"`
	SourceRows       int64               `json:"source_rows"`
	TargetRows       int64               `json:"target_rows"`
	DifferingBuckets []int               `json:"differing_buckets,omitempty"`
	RowsInBuckets    int64               `json:"rows_in_differing_buckets,omitempty"`
	RowsListed       bool                `json:"rows_listed"`
	Rows             []tablediff.RowDiff `json:"rows,omitempty"`
}

// Summary counts tables by status and differing rows by kind.
type Summary struct {
	Tables        int `json:"tables"`
	Equal         int `json:"equal"`
	Different     int `json:"different"`
	OnlyInSource  int `json:"only_in_source"`
	OnlyInTarget  int `json:"only_in_target"`
	SchemaDiffers int `json:"schema_differs"`
	Errors        int `json:"errors"`
	MissingRows   int `json:"missing_rows"`
	ExtraRows     int `json:"extra_rows"`
	ChangedRows   int `json:"changed_rows"`
}

// HasDifferences reports whether anything differs: a table that is different,
// on one side only, has other columns, or could not be compared.
func (s Summary) HasDifferences() bool {
	return s.Different+s.OnlyInSource+s.OnlyInTarget+s.SchemaDiffers+s.Errors > 0
}

// SideInfo describes one database of a compare.
type SideInfo struct {
	Database         string `json:"database"`
	ExtensionVersion string `json:"extension_version"`
	PostgresVersion  int    `json:"postgres_version"`
}

// Report is the result of Run.
type Report struct {
	Source  SideInfo `json:"source"`
	Target  SideInfo `json:"target"`
	Tables  []Table  `json:"tables"`
	Summary Summary  `json:"summary"`
	// Warnings are the messages also passed to Options.Warn.  They are not
	// part of the JSON report.
	Warnings []string `json:"-"`
}

// UnknownKeyTableError is returned by Run when Options.Keys names a table
// that is not in the source scope.
type UnknownKeyTableError struct {
	Table string
}

func (e *UnknownKeyTableError) Error() string {
	return fmt.Sprintf("key: table %s is not in the source scope", e.Table)
}

// tableName identifies a table.  Tables are matched by (schema, name): joined
// with a dot, "a.b"."c" and "a"."b.c" would be taken for the same table.
type tableName struct {
	schema string
	name   string
}

// Run compares every table in scope.  Each side is read in the snapshot of
// its CompareSide; an error in one table is reported in that table and the
// others are still compared.  An error is returned only when the tables
// cannot be listed or a key names an unknown table.
func Run(ctx context.Context, source, target *pgdb.CompareSide, opts Options) (Report, error) {
	var report Report
	warn := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		report.Warnings = append(report.Warnings, msg)
		if opts.Warn != nil {
			opts.Warn(msg)
		}
	}

	sourceTables, err := source.Tables(ctx, opts.Scope)
	if err != nil {
		return Report{}, fmt.Errorf("source: %w", err)
	}
	targetTables, err := target.Tables(ctx, opts.Scope)
	if err != nil {
		return Report{}, fmt.Errorf("target: %w", err)
	}
	for name := range opts.Keys {
		if !slices.ContainsFunc(sourceTables, func(t pgdb.CompareTable) bool {
			return t.Schema+"."+t.Name == name
		}) {
			return Report{}, &UnknownKeyTableError{Table: name}
		}
	}

	report.Source = SideInfo{source.Database, source.ExtensionVersion, source.PostgresVersion}
	report.Target = SideInfo{target.Database, target.ExtensionVersion, target.PostgresVersion}
	if source.ExtensionVersion != target.ExtensionVersion {
		warn("source extension %s, target extension %s; a release that changed checksum values makes equal rows differ",
			source.ExtensionVersion, target.ExtensionVersion)
	}

	targetByName := make(map[tableName]pgdb.CompareTable, len(targetTables))
	for _, t := range targetTables {
		targetByName[tableName{t.Schema, t.Name}] = t
	}
	sourceNames := make(map[tableName]bool, len(sourceTables))
	for _, s := range sourceTables {
		sourceNames[tableName{s.Schema, s.Name}] = true
		t, ok := targetByName[tableName{s.Schema, s.Name}]
		if !ok {
			report.Tables = append(report.Tables, Table{Schema: s.Schema, Name: s.Name, Status: OnlyInSource})
			continue
		}
		if opts.Progress != nil {
			opts.Progress(s.Schema, s.Name)
		}
		key, explicit := opts.Keys[s.Schema+"."+s.Name]
		report.Tables = append(report.Tables, compareOne(ctx, source, target, s, t, key, explicit, opts.Buckets, opts.MaxRows, warn))
	}
	for _, t := range targetTables {
		if !sourceNames[tableName{t.Schema, t.Name}] {
			report.Tables = append(report.Tables, Table{Schema: t.Schema, Name: t.Name, Status: OnlyInTarget})
		}
	}
	slices.SortFunc(report.Tables, func(a, b Table) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	report.Summary = Summarize(report.Tables)
	return report, nil
}

// compareOne compares one table present on both sides.
func compareOne(ctx context.Context, source, target *pgdb.CompareSide, s, t pgdb.CompareTable,
	key []string, explicitKey bool, buckets int, maxRows int64, warn func(string, ...any)) Table {
	res := Table{Schema: s.Schema, Name: s.Name}
	if !slices.Equal(s.Columns, t.Columns) {
		res.Status = SchemaDiffers
		res.Reason = fmt.Sprintf("columns differ: source (%s), target (%s)",
			strings.Join(s.Columns, ", "), strings.Join(t.Columns, ", "))
		return res
	}
	if !explicitKey {
		// The same key on both sides, or the key hashes do not match.
		key = s.PrimaryKey
		if key == nil {
			key = []string{}
		}
		if !slices.Equal(s.PrimaryKey, t.PrimaryKey) {
			warn("%s.%s: primary keys differ (source %v, target %v); using the source key",
				s.Schema, s.Name, s.PrimaryKey, t.PrimaryKey)
		}
	}
	res.Key = key
	if buckets == 0 {
		buckets = tablediff.AutoBuckets(max(s.EstimatedRows, t.EstimatedRows))
	}
	res.Buckets = buckets

	var srcBuckets, tgtBuckets []tablediff.Bucket
	fail := func(side string, err error) Table {
		res.Status = Error
		res.Reason = side + ": " + err.Error()
		return res
	}
	if err := source.Guard(ctx, func() (err error) {
		srcBuckets, err = source.Buckets(ctx, s.OID, buckets, key)
		return err
	}); err != nil {
		return fail("source", err)
	}
	if err := target.Guard(ctx, func() (err error) {
		tgtBuckets, err = target.Buckets(ctx, t.OID, buckets, key)
		return err
	}); err != nil {
		return fail("target", err)
	}
	for _, b := range srcBuckets {
		res.SourceRows += b.Count
	}
	for _, b := range tgtBuckets {
		res.TargetRows += b.Count
	}

	differing, rowsIn := tablediff.DifferingBuckets(srcBuckets, tgtBuckets)
	if len(differing) == 0 {
		res.Status = Equal
		return res
	}
	res.Status = Different
	res.DifferingBuckets = differing
	res.RowsInBuckets = rowsIn
	if rowsIn > maxRows {
		return res
	}

	var srcRows, tgtRows []tablediff.Row
	if err := source.Guard(ctx, func() (err error) {
		srcRows, err = source.Rows(ctx, s.OID, buckets, differing, key)
		return err
	}); err != nil {
		return fail("source", err)
	}
	if err := target.Guard(ctx, func() (err error) {
		tgtRows, err = target.Rows(ctx, t.OID, buckets, differing, key)
		return err
	}); err != nil {
		return fail("target", err)
	}
	res.Rows = tablediff.CompareRows(srcRows, tgtRows)
	res.RowsListed = true
	return res
}

// Summarize counts tables by status and listed rows by kind.
func Summarize(tables []Table) Summary {
	var s Summary
	s.Tables = len(tables)
	for _, t := range tables {
		switch t.Status {
		case Equal:
			s.Equal++
		case Different:
			s.Different++
		case OnlyInSource:
			s.OnlyInSource++
		case OnlyInTarget:
			s.OnlyInTarget++
		case SchemaDiffers:
			s.SchemaDiffers++
		case Error:
			s.Errors++
		}
		for _, r := range t.Rows {
			switch r.Kind {
			case tablediff.Missing:
				s.MissingRows++
			case tablediff.Extra:
				s.ExtraRows++
			case tablediff.Changed:
				s.ChangedRows++
			}
		}
	}
	return s
}
