package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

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
	sequences := fs.Bool("sequences", false, "compare sequences too (extension 2.9.0 or later)")
	preflight := fs.Bool("preflight", false, "first check what makes equal data differ: versions, encodings, replication state")
	waitCatchup := fs.Duration("wait-catchup", 0, "wait up to this long for the logical replica target to confirm source's WAL position (0: do not wait)")
	var slots stringList
	fs.Var(&slots, "slot", "replication slot on source that --wait-catchup waits for (repeatable; default: the slots of target's subscriptions)")
	recheck := fs.Duration("recheck", 0, "after this delay compare the differing rows again and drop those that were in flight (0: do not)")
	workers := fs.Int("workers", 0, "pg_integrity_checksums.workers on both servers")
	timeout := fs.Duration("timeout", 0, "statement timeout")
	formatValue := fs.String("format", "text", "text, json or junit")
	outputPath := fs.String("output", "-", "report file, or - for stdout")
	metricsPath := fs.String("metrics-file", "", "write the result as Prometheus metrics to this .prom file (node_exporter textfile collector)")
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
	if !set["format"] && profile.Format != "" {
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
	if *formatValue != "text" && *formatValue != "json" && *formatValue != "junit" {
		return commandError(stderr, fmt.Errorf("invalid --format %q (want text, json or junit)", *formatValue))
	}
	if *buckets < 0 || *buckets > tablediff.MaxBuckets {
		return commandError(stderr, fmt.Errorf("--buckets must be between 0 and %d", tablediff.MaxBuckets))
	}
	if *maxRows < 0 || *workers < 0 || *timeout < 0 || *connectTimeout < 0 || *waitCatchup < 0 || *recheck < 0 {
		return commandError(stderr, errors.New("--max-rows, --workers, --timeout, --connect-timeout, --wait-catchup and --recheck must be >= 0"))
	}

	if len(slots) > 0 && *waitCatchup == 0 {
		return commandError(stderr, errors.New("--slot needs --wait-catchup"))
	}

	scope := baseline.Scope{
		Schemas:        schemas,
		ExcludeSchemas: excludeSchemas,
		Tables:         tables,
		ExcludeTables:  excludeTables,
		IncludeSystem:  *includeSystem,
	}
	metrics, err := newMetricsFile(*metricsPath, "compare", *outputPath)
	if err != nil {
		return commandError(stderr, err)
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

	run := compareRun{sourceDB: sourceDB, targetDB: targetDB, sideOpts: sideOpts, wait: *waitCatchup, slots: slots}
	defer run.close()
	if !*quiet {
		run.info = func(format string, args ...any) { fmt.Fprintf(stderr, format+"\n", args...) }
	}
	if err := run.prepare(ctx, *preflight, scope); err != nil {
		return commandError(stderr, err)
	}
	if err := run.open(ctx); err != nil {
		return commandError(stderr, err)
	}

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
	report, err := compare.Run(ctx, run.source, run.target, cmpOpts)
	var unknownKey *compare.UnknownKeyTableError
	if errors.As(err, &unknownKey) {
		return commandError(stderr, fmt.Errorf("--key: table %s is not in the source scope", unknownKey.Table))
	}
	if err != nil {
		return commandError(stderr, err)
	}

	report.Warnings = append(run.warnings, report.Warnings...)

	if *sequences {
		list, summary, err := compare.Sequences(ctx, run.source, run.target, scope)
		if err != nil {
			return commandError(stderr, fmt.Errorf("--sequences: %w", err))
		}
		report.Sequences, report.SequenceSummary = list, &summary
	}
	if report.Summary.Tables+len(report.Sequences) == 0 && len(schemas)+len(tables) > 0 {
		return commandError(stderr, errors.New("no table of either database matches the scope"))
	}
	// When the recheck cannot run, the first comparison is still reported.
	var recheckErr error
	if *recheck > 0 {
		recheckErr = run.recheck(ctx, *recheck, scope, &report)
	}
	switch *formatValue {
	case "json":
		err = encodeJSON(out, report)
	case "junit":
		err = writeCompareJUnit(out, report)
	default:
		err = writeText(out, func(w io.Writer) { writeCompareText(w, report, *showOK) })
	}
	if err != nil {
		return commandError(stderr, err)
	}
	if recheckErr != nil {
		return commandError(stderr, fmt.Errorf("--recheck: %w; the report is that of the first comparison", recheckErr))
	}
	if err := metrics.compare(*profileName, report, report.HasDifferences()); err != nil {
		return commandError(stderr, err)
	}
	if !*noFail && report.HasDifferences() {
		return 1
	}
	return 0
}

// compareRun holds the databases of a compare and their current snapshots.
// Each database has a single connection, so the snapshots must be closed
// before anything is read outside them.
type compareRun struct {
	sourceDB, targetDB *sql.DB
	sideOpts           pgdb.SideOptions
	source, target     *pgdb.Side
	info               func(format string, args ...any) // nil with --quiet
	wait               time.Duration                    // --wait-catchup
	slots              []string                         // what to wait for
	warnings           []string                         // of --preflight, for the report
}

func (c *compareRun) printf(format string, args ...any) {
	if c.info != nil {
		c.info(format, args...)
	}
}

// open takes a new snapshot of each side.
func (c *compareRun) open(ctx context.Context) (err error) {
	c.close()
	if c.source, err = pgdb.OpenSide(ctx, c.sourceDB, c.sideOpts); err != nil {
		return fmt.Errorf("source: %w", err)
	}
	if c.target, err = pgdb.OpenSide(ctx, c.targetDB, c.sideOpts); err != nil {
		return fmt.Errorf("target: %w", err)
	}
	return nil
}

func (c *compareRun) close() {
	if c.source != nil {
		c.source.Close()
	}
	if c.target != nil {
		c.target.Close()
	}
	c.source, c.target = nil, nil
}

// prepare does what --preflight and --wait-catchup ask for before the
// comparison.
func (c *compareRun) prepare(ctx context.Context, preflight bool, scope baseline.Scope) error {
	if !preflight && c.wait == 0 {
		return nil
	}
	if err := c.open(ctx); err != nil {
		return err
	}
	if preflight {
		p, err := compare.CheckPrerequisites(ctx, c.source, c.target, scope)
		if err != nil {
			return fmt.Errorf("--preflight: %w", err)
		}
		var failed []string
		for _, f := range p.Findings {
			if f.Severity == compare.SeverityError {
				failed = append(failed, f.Message)
			} else {
				c.printf("%s: %s", f.Severity, f.Message)
				if reportedByPreflightOnly(f) {
					c.warnings = append(c.warnings, f.Message)
				}
			}
		}
		if len(failed) > 0 {
			return fmt.Errorf("--preflight: %s", strings.Join(failed, "; "))
		}
	}
	if c.wait == 0 {
		return nil
	}
	if len(c.slots) == 0 {
		var err error
		if c.slots, err = compare.SubscriptionSlots(ctx, c.target); err != nil {
			return fmt.Errorf("--wait-catchup: %w", err)
		}
	}
	return c.waitForCatchup(ctx)
}

// reportedByPreflightOnly reports whether f is a warning that compare.Run does
// not give itself: it warns about the extension versions too.
func reportedByPreflightOnly(f compare.Finding) bool {
	return f.Severity == compare.SeverityWarning && f.Check != "extension_version"
}

// waitForCatchup closes the snapshots and waits for the replica.
func (c *compareRun) waitForCatchup(ctx context.Context) error {
	c.close()
	c.printf("waiting for the replica to catch up")
	res, err := compare.WaitForCatchup(ctx, c.sourceDB, c.slots, c.wait, nil)
	if err != nil {
		return fmt.Errorf("--wait-catchup: %w", err)
	}
	if !res.CaughtUp {
		return fmt.Errorf("--wait-catchup: the replica did not confirm %s within %s "+
			"(an apply error or a disabled subscription stops it; see --preflight and its server log)", res.TargetLSN, c.wait)
	}
	return nil
}

// recheck compares the differing rows again in new snapshots, after delay
// and, with --wait-catchup, once the replica has caught up again.
func (c *compareRun) recheck(ctx context.Context, delay time.Duration, scope baseline.Scope, report *compare.Report) error {
	c.close()
	if report.Summary.Different > 0 {
		c.printf("rechecking the differing rows in %s", delay)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		if c.wait > 0 {
			if err := c.waitForCatchup(ctx); err != nil {
				return err
			}
		}
		if err := c.open(ctx); err != nil {
			return err
		}
	}
	compare.RecheckReport(ctx, c.source, c.target, scope, report)
	return nil
}

func writeCompareText(w io.Writer, r compare.Report, showOK bool) {
	printed := false
	for _, t := range r.Tables {
		if t.Status == compare.Equal && t.ResolvedRows == 0 && !showOK {
			continue
		}
		printed = true
		status := strings.ToUpper(t.Status)
		name := t.Schema + "." + t.Name
		resolved := ""
		if t.ResolvedRows > 0 {
			resolved = fmt.Sprintf(" resolved_rows=%d", t.ResolvedRows)
		}
		switch t.Status {
		case compare.Equal:
			fmt.Fprintf(w, "%-14s %s rows=%d%s\n", status, name, t.SourceRows, resolved)
		case compare.Different:
			fmt.Fprintf(w, "%-14s %s source_rows=%d target_rows=%d differing_buckets=%d/%d%s\n",
				status, name, t.SourceRows, t.TargetRows, len(t.DifferingBuckets), t.Buckets, resolved)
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
	for _, q := range r.Sequences {
		if q.Status == compare.Equal && !showOK {
			continue
		}
		printed = true
		line := fmt.Sprintf("%-14s sequence %s.%s source_last_value=%s target_last_value=%s", strings.ToUpper(q.Status),
			q.Schema, q.Name, lastValue(q.SourceLastValue), lastValue(q.TargetLastValue))
		if q.Reason != "" {
			line += fmt.Sprintf(" reason=%q", q.Reason)
		}
		fmt.Fprintln(w, line)
	}
	if !printed {
		fmt.Fprintln(w, "no differences")
	}
	s := r.Summary
	fmt.Fprintf(w, "tables=%d equal=%d different=%d only_in_source=%d only_in_target=%d schema_differs=%d errors=%d missing_rows=%d extra_rows=%d changed_rows=%d",
		s.Tables, s.Equal, s.Different, s.OnlyInSource, s.OnlyInTarget, s.SchemaDiffers, s.Errors,
		s.MissingRows, s.ExtraRows, s.ChangedRows)
	if r.Rechecked {
		fmt.Fprintf(w, " resolved_rows=%d", s.ResolvedRows)
	}
	fmt.Fprintln(w)
	if q := r.SequenceSummary; q != nil {
		fmt.Fprintf(w, "sequences=%d equal=%d different=%d only_in_source=%d only_in_target=%d errors=%d\n",
			q.Sequences, q.Equal, q.Different, q.OnlyInSource, q.OnlyInTarget, q.Errors)
	}
}

// lastValue formats the last value of a sequence, a dash when it is unknown
// (never used, not readable, or the side has no such sequence).
func lastValue(v *int64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatInt(*v, 10)
}
