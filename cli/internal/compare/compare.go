// Package compare compares the tables of two live databases row by row
// through the extension's bucket and row checksum functions, without moving
// the table data to the client.  The compare command and the MCP server
// share it; it neither parses flags nor writes output.
package compare

import (
	"context"
	"errors"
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
	// Match, when set, keeps only the tables of the scope for which it
	// returns true.  It narrows the scope; it cannot widen it.
	Match func(schema, name string) bool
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
	// ResolvedRows counts the rows RecheckReport found to be equal.  The row
	// counts are still those of the first snapshot.
	ResolvedRows int `json:"resolved_rows,omitempty"`
	// bucketRows holds the part of RowsInBuckets of each differing bucket.
	bucketRows map[int]int64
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
	ResolvedRows  int `json:"resolved_rows,omitempty"`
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
	// Rechecked is set by RecheckReport.
	Rechecked bool `json:"rechecked,omitempty"`
	// Sequences and SequenceSummary are set by callers that also ran
	// Sequences.
	Sequences       []Sequence       `json:"sequences,omitempty"`
	SequenceSummary *SequenceSummary `json:"sequence_summary,omitempty"`
	// Warnings are the messages also passed to Options.Warn.
	Warnings []string `json:"warnings,omitempty"`
}

// AddWarnings adds the warnings that the report does not have yet.
func (r *Report) AddWarnings(warnings []string) {
	for _, w := range warnings {
		if !slices.Contains(r.Warnings, w) {
			r.Warnings = append(r.Warnings, w)
		}
	}
}

// HasDifferences reports whether a table or a compared sequence differs.
func (r Report) HasDifferences() bool {
	return r.Summary.HasDifferences() || (r.SequenceSummary != nil && r.SequenceSummary.HasDifferences())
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
// its Side; an error in one table is reported in that table and the
// others are still compared.  An error is returned only when the tables
// cannot be listed, a key names an unknown table or ctx is canceled.
func Run(ctx context.Context, source, target *pgdb.Side, opts Options) (Report, error) {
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
	if opts.Match != nil {
		keep := func(t pgdb.SideTable) bool { return !opts.Match(t.Schema, t.Name) }
		sourceTables = slices.DeleteFunc(sourceTables, keep)
		targetTables = slices.DeleteFunc(targetTables, keep)
	}
	for name := range opts.Keys {
		if !slices.ContainsFunc(sourceTables, func(t pgdb.SideTable) bool {
			return t.Schema+"."+t.Name == name
		}) {
			return Report{}, &UnknownKeyTableError{Table: name}
		}
	}

	report.Source = SideInfo{source.Database, source.ExtensionVersion, source.PostgresVersion}
	report.Target = SideInfo{target.Database, target.ExtensionVersion, target.PostgresVersion}
	if source.ExtensionVersion != target.ExtensionVersion {
		warn(extensionVersionsDiffer, source.ExtensionVersion, target.ExtensionVersion)
	}

	targetByName := make(map[tableName]pgdb.SideTable, len(targetTables))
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
		// Not an error of this table: a report of an interrupted comparison
		// would pass for the result.
		if err := ctx.Err(); err != nil {
			return Report{}, err
		}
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
func compareOne(ctx context.Context, source, target *pgdb.Side, s, t pgdb.SideTable,
	key []string, explicitKey bool, buckets int, maxRows int64, warn func(string, ...any)) Table {
	res := Table{Schema: s.Schema, Name: s.Name}
	if !slices.Equal(s.Columns, t.Columns) {
		res.Status = SchemaDiffers
		res.Reason = fmt.Sprintf("columns differ: source (%s), target (%s)",
			strings.Join(s.Columns, ", "), strings.Join(t.Columns, ", "))
		return res
	}
	key = resolveKey(s, t, key, explicitKey, warn)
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
	res.bucketRows = make(map[int]int64, len(differing))
	for _, list := range [][]tablediff.Bucket{srcBuckets, tgtBuckets} {
		for _, b := range list {
			if _, ok := slices.BinarySearch(differing, b.Bucket); ok {
				res.bucketRows[b.Bucket] = max(res.bucketRows[b.Bucket], b.Count)
			}
		}
	}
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

// resolveKey returns the row key of a table: the explicit key, or else the
// source primary key (the whole row when there is none).  Both sides must use
// the same key, or the key hashes do not match.
func resolveKey(s, t pgdb.SideTable, key []string, explicit bool, warn func(string, ...any)) []string {
	if explicit {
		return key
	}
	key = s.PrimaryKey
	if key == nil {
		key = []string{}
	}
	if !slices.Equal(s.PrimaryKey, t.PrimaryKey) {
		warn("%s.%s: primary keys differ (source %v, target %v); using the source key",
			s.Schema, s.Name, s.PrimaryKey, t.PrimaryKey)
	}
	return key
}

// ErrTableNotFound is returned by DiffTable and Recheck when neither side
// has the table in the scope.
var ErrTableNotFound = errors.New("table not found in the compare scope on either side")

// TableOptions configures DiffTable and Recheck.
type TableOptions struct {
	// Scope limits the tables that can be named.
	Scope baseline.Scope
	// Key is the row key when ExplicitKey is set (empty: the whole row);
	// otherwise the source primary key is used, as in Run.
	Key         []string
	ExplicitKey bool
	// Buckets and MaxRows are as in Options (DiffTable only).
	Buckets int
	MaxRows int64
}

// lookup finds a table on both sides.  A table on one side only is reported
// through status; ErrTableNotFound when it is on neither.
func lookup(ctx context.Context, source, target *pgdb.Side, scope baseline.Scope,
	schema, name string) (s, t pgdb.SideTable, status string, err error) {
	s, sok, err := source.Table(ctx, scope, schema, name)
	if err != nil {
		return s, t, "", fmt.Errorf("source: %w", err)
	}
	t, tok, err := target.Table(ctx, scope, schema, name)
	if err != nil {
		return s, t, "", fmt.Errorf("target: %w", err)
	}
	switch {
	case !sok && !tok:
		return s, t, "", fmt.Errorf("%s.%s: %w", schema, name, ErrTableNotFound)
	case !tok:
		return s, t, OnlyInSource, nil
	case !sok:
		return s, t, OnlyInTarget, nil
	}
	return s, t, "", nil
}

// DiffTable compares one table, named exactly, like Run compares each table.
// The warnings are those Run would report for it.
func DiffTable(ctx context.Context, source, target *pgdb.Side, schema, name string,
	opts TableOptions) (Table, []string, error) {
	s, t, status, err := lookup(ctx, source, target, opts.Scope, schema, name)
	if err != nil {
		return Table{}, nil, err
	}
	if status != "" {
		return Table{Schema: schema, Name: name, Status: status}, nil, nil
	}
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	res := compareOne(ctx, source, target, s, t, opts.Key, opts.ExplicitKey, opts.Buckets, opts.MaxRows, warn)
	if err := ctx.Err(); err != nil {
		return Table{}, nil, err
	}
	return res, warnings, nil
}

// Recheck kinds, besides the tablediff kinds of a row that still differs.
const (
	RecheckEqual  = "equal"  // the key is on both sides with equal rows
	RecheckAbsent = "absent" // the key is on neither side
)

// RecheckRow is the current state of one key hash.  A key that is not unique
// can have several rows.
type RecheckRow struct {
	Kind    string `json:"kind"`
	KeyHash string `json:"key_hash"`
	Key     string `json:"key,omitempty"`
	// Checksums of a row that still differs; empty for the side without it.
	SourceChecksum string `json:"source_checksum,omitempty"`
	TargetChecksum string `json:"target_checksum,omitempty"`
}

// recheckBuckets is the bucket count Recheck reads rows with.  Any count
// selects the same rows by key hash; the largest one fetches the fewest
// rows besides the wanted ones.
const recheckBuckets = tablediff.MaxBuckets

// Recheck compares the rows of the given key hashes again, in the snapshots
// of source and target, for example to tell a row that was in flight during a
// diff from one that really differs.  The result holds one row per key hash
// that is equal or absent now, and one per differing row otherwise, in the
// order of keyHashes.
func Recheck(ctx context.Context, source, target *pgdb.Side, schema, name string,
	opts TableOptions, keyHashes []string) ([]RecheckRow, []string, error) {
	s, t, status, err := lookup(ctx, source, target, opts.Scope, schema, name)
	if err != nil {
		return nil, nil, err
	}
	if status != "" {
		return nil, nil, fmt.Errorf("%s.%s: %s", schema, name, status)
	}
	if !slices.Equal(s.Columns, t.Columns) {
		return nil, nil, fmt.Errorf("%s.%s: columns differ: source (%s), target (%s)", schema, name,
			strings.Join(s.Columns, ", "), strings.Join(t.Columns, ", "))
	}
	var warnings []string
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }
	key := resolveKey(s, t, opts.Key, opts.ExplicitKey, warn)

	wanted := make(map[string]bool, len(keyHashes))
	var buckets []int
	seenBucket := map[int]bool{}
	for _, h := range keyHashes {
		h = strings.ToLower(h)
		b, err := tablediff.BucketOf(h, recheckBuckets)
		if err != nil {
			return nil, nil, err
		}
		wanted[h] = true
		if !seenBucket[b] {
			seenBucket[b] = true
			buckets = append(buckets, b)
		}
	}
	if len(buckets) == 0 {
		return nil, warnings, nil
	}

	var srcRows, tgtRows []tablediff.Row
	if err := source.Guard(ctx, func() (err error) {
		srcRows, err = source.Rows(ctx, s.OID, recheckBuckets, buckets, key)
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("source: %w", err)
	}
	if err := target.Guard(ctx, func() (err error) {
		tgtRows, err = target.Rows(ctx, t.OID, recheckBuckets, buckets, key)
		return err
	}); err != nil {
		return nil, nil, fmt.Errorf("target: %w", err)
	}
	keep := func(r tablediff.Row) bool { return !wanted[r.KeyHash] }
	srcRows = slices.DeleteFunc(srcRows, keep)
	tgtRows = slices.DeleteFunc(tgtRows, keep)

	present := map[string]string{} // key hash -> key text
	for _, r := range append(slices.Clone(srcRows), tgtRows...) {
		present[r.KeyHash] = r.Key
	}
	diffs := map[string][]tablediff.RowDiff{}
	for _, d := range tablediff.CompareRows(srcRows, tgtRows) {
		diffs[d.KeyHash] = append(diffs[d.KeyHash], d)
	}

	var out []RecheckRow
	done := map[string]bool{}
	for _, h := range keyHashes {
		h = strings.ToLower(h)
		if done[h] {
			continue
		}
		done[h] = true
		if ds := diffs[h]; len(ds) > 0 {
			for _, d := range ds {
				out = append(out, RecheckRow{Kind: d.Kind, KeyHash: h, Key: d.Key,
					SourceChecksum: d.SourceChecksum, TargetChecksum: d.TargetChecksum})
			}
			continue
		}
		if k, ok := present[h]; ok {
			out = append(out, RecheckRow{Kind: RecheckEqual, KeyHash: h, Key: k})
		} else {
			out = append(out, RecheckRow{Kind: RecheckAbsent, KeyHash: h})
		}
	}
	return out, warnings, nil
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
		s.ResolvedRows += t.ResolvedRows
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
