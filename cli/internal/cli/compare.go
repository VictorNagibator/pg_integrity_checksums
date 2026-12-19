package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// keyMap implements flag.Value for --key schema.table=col1,col2.
type keyMap map[string][]string

func (k keyMap) String() string { return "" }

func (k keyMap) Set(value string) error {
	table, cols, ok := strings.Cut(value, "=")
	table = strings.TrimSpace(table)
	if !ok || table == "" || !strings.Contains(table, ".") {
		return fmt.Errorf("want schema.table=col1,col2 (an empty column list selects the whole row), got %q", value)
	}
	list := []string{}
	for _, c := range strings.Split(cols, ",") {
		if c = strings.TrimSpace(c); c != "" {
			list = append(list, c)
		}
	}
	k[table] = list
	return nil
}

// runCompare compares the tables of two live databases row by row through
// the extension's bucket and row checksum functions, without moving the
// table data to the client.
func runCompare(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("compare", stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pg_integrity_checksums compare [--profile NAME | --source DSN --target DSN] [options]")
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile (source, target, scope, workers, timeouts)")
	sourceDSN := fs.String("source", "", "connection string of the source database")
	targetDSN := fs.String("target", "", "connection string of the target database")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "", "application_name for pg_stat_activity")
	var schemas, excludeSchemas, tables, excludeTables stringList
	fs.Var(&schemas, "schema", "include schema (repeatable or comma-separated; globs allowed)")
	fs.Var(&excludeSchemas, "exclude-schema", "exclude schema (repeatable; globs allowed)")
	fs.Var(&tables, "table", "include schema.table (repeatable; globs allowed)")
	fs.Var(&excludeTables, "exclude-table", "exclude schema.table (repeatable; globs allowed)")
	includeSystem := fs.Bool("include-system", false, "include system schemas")
	keys := keyMap{}
	fs.Var(keys, "key", "row key of a table: schema.table=col1,col2 (repeatable; default: primary key, else the whole row)")
	buckets := fs.Int("buckets", 0, "buckets per table (0: about 64 rows per bucket)")
	maxRows := fs.Int64("max-rows", 10000, "list rows only when the differing buckets of a table hold at most this many rows (0: buckets only)")
	workers := fs.Int("workers", 0, "pg_integrity_checksums.workers on both servers")
	timeout := fs.Duration("timeout", 0, "statement timeout")
	formatValue := fs.String("format", "text", "text or json")
	outputPath := fs.String("output", "-", "report file, or - for stdout")
	showOK := fs.Bool("show-ok", false, "include equal tables in the text report")
	noFail := fs.Bool("no-fail", false, "exit 0 even when the databases differ")
	quiet := fs.Bool("quiet", false, "suppress progress")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}

	profile, _, err := loadProfile(*configPath, *profileName)
	if err != nil {
		return commandError(stderr, err)
	}
	set := flagSet(fs)
	if !set["source"] {
		*sourceDSN = profile.ResolveSource()
	}
	if !set["target"] {
		*targetDSN = profile.ResolveTarget()
	}
	if !set["schema"] {
		schemas = append(schemas, profile.Schemas...)
	}
	if !set["exclude-schema"] {
		excludeSchemas = append(excludeSchemas, profile.ExcludeSchemas...)
	}
	if !set["table"] {
		tables = append(tables, profile.Tables...)
	}
	if !set["exclude-table"] {
		excludeTables = append(excludeTables, profile.ExcludeTables...)
	}
	*includeSystem = boolValue(set, "include-system", *includeSystem, profile.IncludeSystem)
	*workers = intValue(set, "workers", *workers, profile.Workers)
	*showOK = boolValue(set, "show-ok", *showOK, profile.ShowOK)
	// A profile is shared with verify, whose formats include junit: only a
	// format compare knows is taken from it.
	if !set["format"] && (profile.Format == "text" || profile.Format == "json") {
		*formatValue = profile.Format
	}
	if !set["timeout"] && profile.Timeout != "" {
		if *timeout, err = profileDuration(profile.Timeout); err != nil {
			return commandError(stderr, err)
		}
	}
	if !set["connect-timeout"] && profile.ConnectTimeout != "" {
		if *connectTimeout, err = profileDuration(profile.ConnectTimeout); err != nil {
			return commandError(stderr, err)
		}
	}
	if !set["application-name"] && profile.ApplicationName != "" {
		*applicationName = profile.ApplicationName
	}

	if *sourceDSN == "" || *targetDSN == "" {
		return commandError(stderr, errors.New("source and target are required (--source and --target, or source and target in the profile)"))
	}
	if *formatValue != "text" && *formatValue != "json" {
		return commandError(stderr, fmt.Errorf("invalid --format %q (want text or json)", *formatValue))
	}
	if *buckets < 0 || *buckets > tablediff.MaxBuckets {
		return commandError(stderr, fmt.Errorf("--buckets must be between 0 and %d", tablediff.MaxBuckets))
	}
	if *maxRows < 0 || *workers < 0 || *timeout < 0 || *connectTimeout < 0 {
		return commandError(stderr, errors.New("--max-rows, --workers, --timeout and --connect-timeout must be >= 0"))
	}

	scope := baseline.Scope{
		Schemas:        schemas,
		ExcludeSchemas: excludeSchemas,
		Tables:         tables,
		ExcludeTables:  excludeTables,
		IncludeSystem:  *includeSystem,
	}
	// Opened first, so that a bad path fails before a long comparison.
	out, closeOutput, err := outputWriter(stdout, *outputPath)
	if err != nil {
		return commandError(stderr, err)
	}
	defer closeOutput()

	connect := pgdb.ConnectOptions{Timeout: *connectTimeout, ApplicationName: *applicationName}
	sideOpts := pgdb.SideOptions{Workers: *workers, Timeout: *timeout}

	sourceDB, err := pgdb.OpenWithOptions(ctx, *sourceDSN, connect)
	if err != nil {
		return commandError(stderr, fmt.Errorf("source: %w", err))
	}
	defer sourceDB.Close()
	targetDB, err := pgdb.OpenWithOptions(ctx, *targetDSN, connect)
	if err != nil {
		return commandError(stderr, fmt.Errorf("target: %w", err))
	}
	defer targetDB.Close()

	source, err := pgdb.OpenSide(ctx, sourceDB, sideOpts)
	if err != nil {
		return commandError(stderr, fmt.Errorf("source: %w", err))
	}
	defer source.Close()
	target, err := pgdb.OpenSide(ctx, targetDB, sideOpts)
	if err != nil {
		return commandError(stderr, fmt.Errorf("target: %w", err))
	}
	defer target.Close()

	cmpOpts := compare.Options{
		Scope:   scope,
		Keys:    keys,
		Buckets: *buckets,
		MaxRows: *maxRows,
	}
	if !*quiet {
		cmpOpts.Progress = func(schema, name string) {
			fmt.Fprintf(stderr, "comparing %s.%s\n", schema, name)
		}
		cmpOpts.Warn = func(message string) {
			fmt.Fprintf(stderr, "warning: %s\n", message)
		}
	}
	report, err := compare.Run(ctx, source, target, cmpOpts)
	var unknownKey *compare.UnknownKeyTableError
	if errors.As(err, &unknownKey) {
		return commandError(stderr, fmt.Errorf("--key: table %s is not in the source scope", unknownKey.Table))
	}
	if err != nil {
		return commandError(stderr, err)
	}

	if report.Summary.Tables == 0 && len(schemas)+len(tables) > 0 {
		return commandError(stderr, errors.New("no table of either database matches the scope"))
	}
	if *formatValue == "json" {
		if err := encodeJSON(out, report); err != nil {
			return commandError(stderr, err)
		}
	} else {
		if err := writeText(out, func(w io.Writer) { writeCompareText(w, report, *showOK) }); err != nil {
			return commandError(stderr, err)
		}
	}
	if !*noFail && report.Summary.HasDifferences() {
		return 1
	}
	return 0
}

func writeCompareText(w io.Writer, r compare.Report, showOK bool) {
	printed := false
	for _, t := range r.Tables {
		if t.Status == compare.Equal && !showOK {
			continue
		}
		printed = true
		status := strings.ToUpper(t.Status)
		name := t.Schema + "." + t.Name
		switch t.Status {
		case compare.Equal:
			fmt.Fprintf(w, "%-14s %s rows=%d\n", status, name, t.SourceRows)
		case compare.Different:
			fmt.Fprintf(w, "%-14s %s source_rows=%d target_rows=%d differing_buckets=%d/%d\n",
				status, name, t.SourceRows, t.TargetRows, len(t.DifferingBuckets), t.Buckets)
			if !t.RowsListed {
				fmt.Fprintf(w, "  %d rows in the differing buckets; raise --max-rows to list them\n",
					t.RowsInBuckets)
				continue
			}
			for _, d := range t.Rows {
				fmt.Fprintf(w, "  %-8s %s\n", strings.ToUpper(d.Kind), d.Key)
			}
		case compare.SchemaDiffers, compare.Error:
			fmt.Fprintf(w, "%-14s %s reason=%q\n", status, name, t.Reason)
		default:
			fmt.Fprintf(w, "%-14s %s\n", status, name)
		}
	}
	if !printed {
		fmt.Fprintln(w, "no differences")
	}
	s := r.Summary
	fmt.Fprintf(w, "tables=%d equal=%d different=%d only_in_source=%d only_in_target=%d schema_differs=%d errors=%d missing_rows=%d extra_rows=%d changed_rows=%d\n",
		s.Tables, s.Equal, s.Different, s.OnlyInSource, s.OnlyInTarget, s.SchemaDiffers, s.Errors,
		s.MissingRows, s.ExtraRows, s.ChangedRows)
}
