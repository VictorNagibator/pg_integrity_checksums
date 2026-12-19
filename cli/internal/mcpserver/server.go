// Package mcpserver is the MCP server of the mcp command: it lets an AI
// agent compare the tables of two configured databases and find the rows
// that differ, through the same code as the compare command.
//
// The agent never sees connection strings: the databases are fixed when the
// server starts, and every tool only reads, in read-only transactions.
package mcpserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/compare"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/tablediff"
)

// Config is fixed when the server starts.
type Config struct {
	SourceDSN string
	TargetDSN string
	Connect   pgdb.ConnectOptions
	// Side sets the workers and statement timeout of each transaction.
	Side pgdb.SideOptions
	// Scope limits the tables the tools can see.
	Scope baseline.Scope
	// ShowKeys lists schema.table patterns whose key values the tools may
	// return.  Keys can hold personal data (a table without a primary key
	// is keyed by the whole row), so they are left out for other tables.
	ShowKeys []string
	// MaxRows is the most rows diff_table reads from the differing buckets
	// of a table; above it only the bucket counts are returned.
	MaxRows int64
	// Version is the CLI version reported to the client.
	Version string
}

// Limits of tool arguments and results.
const (
	DefaultMaxRows      = 100000
	defaultTableLimit   = 100
	maxTableLimit       = 10000
	defaultRowLimit     = 50
	maxRowLimit         = 1000
	maxRecheckKeyHashes = 1000
)

const instructions = `Compares the tables of two PostgreSQL databases, "source" and "target", configured when this server was started (for example a primary and its logical replica, or a database and its restored dump), with the logical checksums of the pg_integrity_checksums extension.  Table data does not leave the servers; only checksums, counts and, for some tables, key values are returned.

Workflow: call check_prerequisites first; when target is a logical replica, call wait_for_catchup after writes to source have stopped.  Then call compare_tables for an overview; for each table with status "different", call diff_table to list the missing (source only), extra (target only) and changed rows; then call recheck_rows with their key_hash values to drop rows that were only in flight.  Each call reads each database in a new snapshot, and the two snapshots are taken independently, so on databases being written to (or a replica that is behind) recently changed rows show up as differences until recheck_rows confirms them.  compare_sequences compares sequences, which table checksums do not cover.

Statuses: equal, different, only_in_source, only_in_target, schema_differs (columns differ; rows are not compared), error (reason says why, for example a missing privilege or row-level security).  Key values are returned only for the tables the server was configured to show them for (keys_shown); otherwise use key_hash.`

// Server holds the connections of the two databases.
type Server struct {
	cfg Config
	// call serializes tool calls: each database has a single connection,
	// and two calls that each held one side while waiting for the other
	// would deadlock.
	call   sync.Mutex
	source *sql.DB
	target *sql.DB
}

// New returns the MCP server with its tools.
func New(cfg Config) (*mcp.Server, *Server) {
	if cfg.MaxRows <= 0 {
		cfg.MaxRows = DefaultMaxRows
	}
	s := &Server{cfg: cfg}
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "pg_integrity_checksums",
		Title:   "PostgreSQL data comparison (pg_integrity_checksums)",
		Version: cfg.Version,
	}, &mcp.ServerOptions{Instructions: instructions})

	readOnly := func(title string) *mcp.ToolAnnotations {
		closed := false
		return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed}
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "compare_tables",
		Description: "Compare every table of the configured scope (or the tables matching `tables`) between source and target by logical checksums, and report the status of each table, its row counts and how many key buckets differ.  Rows are not listed; use diff_table for a table with status \"different\".",
		Annotations: readOnly("Compare tables"),
	}, s.compareTables)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "diff_table",
		Description: "List the rows of one table that differ between source and target: missing (only in source), extra (only in target) and changed (same key, different row), by key.  Pages through the rows with limit and cursor.",
		Annotations: readOnly("Find differing rows"),
	}, s.diffTable)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "recheck_rows",
		Description: "Compare the rows of the given key hashes (from diff_table) again, in new snapshots.  A row that is now equal or absent on both sides was in flight; one that still differs is a real difference.",
		Annotations: readOnly("Recheck rows"),
	}, s.recheckRows)
	s.addReplicaTools(srv, readOnly)
	return srv, s
}

// Close closes the connections.
func (s *Server) Close() error {
	s.call.Lock()
	defer s.call.Unlock()
	var errs []error
	for _, db := range []*sql.DB{s.source, s.target} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	s.source, s.target = nil, nil
	return errors.Join(errs...)
}

// session is one tool call: a read-only snapshot on each side.
type session struct {
	source, target *pgdb.Side
	warnings       []string
}

func (ss *session) close() {
	ss.source.Close()
	ss.target.Close()
}

// connect opens the connections on first use, and again after a failed
// attempt.  The caller holds s.call.
func (s *Server) connect(ctx context.Context) error {
	open := func(db **sql.DB, dsn, side string) error {
		if *db != nil {
			return nil
		}
		conn, err := pgdb.OpenWithOptions(ctx, dsn, s.cfg.Connect)
		if err != nil {
			return fmt.Errorf("%s: %w", side, err)
		}
		*db = conn
		return nil
	}
	if err := open(&s.source, s.cfg.SourceDSN, "source"); err != nil {
		return err
	}
	return open(&s.target, s.cfg.TargetDSN, "target")
}

// begin connects and starts the snapshot transaction of each side.  The
// caller holds s.call.
func (s *Server) begin(ctx context.Context) (*session, error) {
	if err := s.connect(ctx); err != nil {
		return nil, err
	}
	source, err := pgdb.OpenSide(ctx, s.source, s.cfg.Side)
	if err != nil {
		return nil, fmt.Errorf("source: %w", err)
	}
	target, err := pgdb.OpenSide(ctx, s.target, s.cfg.Side)
	if err != nil {
		source.Close()
		return nil, fmt.Errorf("target: %w", err)
	}
	ss := &session{source: source, target: target}
	if source.ExtensionVersion != target.ExtensionVersion {
		ss.warnings = append(ss.warnings, fmt.Sprintf(
			"source extension %s, target extension %s; a release that changed checksum values makes equal rows differ",
			source.ExtensionVersion, target.ExtensionVersion))
	}
	return ss, nil
}

func (s *Server) keysShown(schema, name string) bool {
	return pgdb.MatchesTable(s.cfg.ShowKeys, schema, name)
}

// withKey returns key when keys of the table may be shown.
func withKey(shown bool, key string) *string {
	if !shown {
		return nil
	}
	return &key
}

// tableKey converts the optional key argument of a tool.
func tableKey(key *[]string) ([]string, bool) {
	if key == nil {
		return nil, false
	}
	return *key, true
}

// ---- compare_tables

type compareTablesIn struct {
	Tables       []string `json:"tables,omitempty" jsonschema:"schema.table patterns (shell globs; a pattern without a dot matches the table name in every schema) that narrow the configured scope; every table of the scope when empty"`
	IncludeEqual bool     `json:"include_equal,omitempty" jsonschema:"also list the equal tables; by default they are only counted in the summary"`
	Limit        int      `json:"limit,omitempty" jsonschema:"most tables to list (default 100, at most 10000)"`
}

type tableSummary struct {
	Tables        int `json:"tables"`
	Equal         int `json:"equal"`
	Different     int `json:"different"`
	OnlyInSource  int `json:"only_in_source"`
	OnlyInTarget  int `json:"only_in_target"`
	SchemaDiffers int `json:"schema_differs"`
	Errors        int `json:"errors"`
}

type tableOut struct {
	Schema                 string   `json:"schema"`
	Name                   string   `json:"name"`
	Status                 string   `json:"status"`
	Reason                 string   `json:"reason,omitempty"`
	Key                    []string `json:"key" jsonschema:"key columns; an empty list means the whole row is the key, null that the table was not compared row by row"`
	Buckets                int      `json:"buckets,omitempty"`
	SourceRows             int64    `json:"source_rows"`
	TargetRows             int64    `json:"target_rows"`
	DifferingBuckets       int      `json:"differing_buckets,omitempty"`
	RowsInDifferingBuckets int64    `json:"rows_in_differing_buckets,omitempty"`
}

type compareTablesOut struct {
	Source    compare.SideInfo `json:"source"`
	Target    compare.SideInfo `json:"target"`
	Summary   tableSummary     `json:"summary"`
	Tables    []tableOut       `json:"tables"`
	Truncated bool             `json:"truncated,omitempty" jsonschema:"more tables match than limit allows"`
	Warnings  []string         `json:"warnings,omitempty"`
}

func (s *Server) compareTables(ctx context.Context, req *mcp.CallToolRequest, in compareTablesIn) (*mcp.CallToolResult, compareTablesOut, error) {
	limit, err := clampLimit(in.Limit, defaultTableLimit, maxTableLimit)
	if err != nil {
		return nil, compareTablesOut{}, err
	}
	if err := pgdb.ValidatePatterns("tables", in.Tables); err != nil {
		return nil, compareTablesOut{}, err
	}
	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, compareTablesOut{}, err
	}
	defer ss.close()

	// Rows are never listed here: a positive count of rows in the
	// differing buckets always exceeds a MaxRows of 0.
	opts := compare.Options{Scope: s.cfg.Scope, MaxRows: 0}
	if len(in.Tables) > 0 {
		patterns := in.Tables
		opts.Match = func(schema, name string) bool { return pgdb.MatchesTable(patterns, schema, name) }
	}
	if token := req.Params.GetProgressToken(); token != nil {
		n := 0
		opts.Progress = func(schema, name string) {
			n++
			req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token,
				Progress:      float64(n),
				Message:       "comparing " + schema + "." + name,
			})
		}
	}
	report, err := compare.Run(ctx, ss.source, ss.target, opts)
	if err != nil {
		return nil, compareTablesOut{}, err
	}

	out := compareTablesOut{
		Source: report.Source,
		Target: report.Target,
		Tables: []tableOut{},
		// Run reports a version mismatch itself, so ss.warnings is not added.
		Warnings: report.Warnings,
	}
	sum := report.Summary
	out.Summary = tableSummary{sum.Tables, sum.Equal, sum.Different, sum.OnlyInSource, sum.OnlyInTarget, sum.SchemaDiffers, sum.Errors}
	for _, t := range report.Tables {
		if t.Status == compare.Equal && !in.IncludeEqual {
			continue
		}
		if len(out.Tables) == limit {
			out.Truncated = true
			break
		}
		out.Tables = append(out.Tables, tableOut{
			Schema: t.Schema, Name: t.Name, Status: t.Status, Reason: t.Reason,
			Key: t.Key, Buckets: t.Buckets, SourceRows: t.SourceRows, TargetRows: t.TargetRows,
			DifferingBuckets: len(t.DifferingBuckets), RowsInDifferingBuckets: t.RowsInBuckets,
		})
	}
	return nil, out, nil
}

// ---- diff_table

type diffTableIn struct {
	Schema  string    `json:"schema" jsonschema:"schema of the table, as compare_tables reports it"`
	Name    string    `json:"name" jsonschema:"name of the table, as compare_tables reports it"`
	Key     *[]string `json:"key,omitempty" jsonschema:"row key columns; by default the source primary key, or the whole row when there is none; an empty list selects the whole row"`
	Buckets int       `json:"buckets,omitempty" jsonschema:"number of key buckets (default: about 64 rows per bucket)"`
	Limit   int       `json:"limit,omitempty" jsonschema:"most rows to return (default 50, at most 1000)"`
	Cursor  string    `json:"cursor,omitempty" jsonschema:"next_cursor of the previous call with the same arguments, for the next page"`
}

type rowOut struct {
	Kind    string  `json:"kind" jsonschema:"missing (only in source), extra (only in target) or changed"`
	Key     *string `json:"key,omitempty" jsonschema:"the key as record text, when keys_shown"`
	KeyHash string  `json:"key_hash" jsonschema:"portable hash of the key, for recheck_rows"`
	Bucket  int     `json:"bucket"`
}

type diffTableOut struct {
	tableOut
	KeysShown  bool     `json:"keys_shown"`
	RowsListed bool     `json:"rows_listed"`
	TotalRows  int      `json:"total_rows" jsonschema:"number of differing rows when rows_listed"`
	Rows       []rowOut `json:"rows"`
	NextCursor string   `json:"next_cursor,omitempty"`
	Hint       string   `json:"hint,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
}

func (s *Server) diffTable(ctx context.Context, _ *mcp.CallToolRequest, in diffTableIn) (*mcp.CallToolResult, diffTableOut, error) {
	limit, err := clampLimit(in.Limit, defaultRowLimit, maxRowLimit)
	if err != nil {
		return nil, diffTableOut{}, err
	}
	if in.Buckets < 0 || in.Buckets > tablediff.MaxBuckets {
		return nil, diffTableOut{}, fmt.Errorf("buckets must be between 1 and %d", tablediff.MaxBuckets)
	}
	offset := 0
	if in.Cursor != "" {
		if offset, err = strconv.Atoi(in.Cursor); err != nil || offset < 0 {
			return nil, diffTableOut{}, fmt.Errorf("invalid cursor %q", in.Cursor)
		}
	}
	key, explicit := tableKey(in.Key)

	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, diffTableOut{}, err
	}
	defer ss.close()

	t, warnings, err := compare.DiffTable(ctx, ss.source, ss.target, in.Schema, in.Name, compare.TableOptions{
		Scope: s.cfg.Scope, Key: key, ExplicitKey: explicit, Buckets: in.Buckets, MaxRows: s.cfg.MaxRows,
	})
	if err != nil {
		return nil, diffTableOut{}, err
	}
	shown := s.keysShown(t.Schema, t.Name)
	out := diffTableOut{
		tableOut: tableOut{
			Schema: t.Schema, Name: t.Name, Status: t.Status, Reason: t.Reason,
			Key: t.Key, Buckets: t.Buckets, SourceRows: t.SourceRows, TargetRows: t.TargetRows,
			DifferingBuckets: len(t.DifferingBuckets), RowsInDifferingBuckets: t.RowsInBuckets,
		},
		KeysShown:  shown,
		RowsListed: t.RowsListed,
		TotalRows:  len(t.Rows),
		Rows:       []rowOut{},
		Warnings:   append(ss.warnings, warnings...),
	}
	if t.Status == compare.Different && !t.RowsListed {
		out.Hint = fmt.Sprintf("the %d differing buckets hold %d rows, more than this server reads (%d), so the rows are not listed.  "+
			"Call diff_table again with more buckets (now %d): smaller buckets hold fewer rows besides the differing ones.  "+
			"If most buckets differ, most rows do, and listing them needs a higher --max-rows of the mcp command",
			len(t.DifferingBuckets), t.RowsInBuckets, s.cfg.MaxRows, t.Buckets)
	}
	if offset > len(t.Rows) {
		offset = len(t.Rows)
	}
	end := min(offset+limit, len(t.Rows))
	for _, r := range t.Rows[offset:end] {
		out.Rows = append(out.Rows, rowOut{Kind: r.Kind, Key: withKey(shown, r.Key), KeyHash: r.KeyHash, Bucket: r.Bucket})
	}
	if end < len(t.Rows) {
		out.NextCursor = strconv.Itoa(end)
	}
	return nil, out, nil
}

// ---- recheck_rows

type recheckIn struct {
	Schema    string    `json:"schema" jsonschema:"schema of the table"`
	Name      string    `json:"name" jsonschema:"name of the table"`
	Key       *[]string `json:"key,omitempty" jsonschema:"the key passed to diff_table, if any"`
	KeyHashes []string  `json:"key_hashes" jsonschema:"key_hash values from diff_table (1 to 1000)"`
}

type recheckRowOut struct {
	Kind    string  `json:"kind" jsonschema:"missing, extra or changed when the row still differs; equal or absent when it no longer does"`
	KeyHash string  `json:"key_hash"`
	Key     *string `json:"key,omitempty" jsonschema:"the key as record text, when keys_shown"`
}

type recheckOut struct {
	Schema      string          `json:"schema"`
	Name        string          `json:"name"`
	KeysShown   bool            `json:"keys_shown"`
	StillDiffer int             `json:"still_differ" jsonschema:"rows that still differ"`
	Resolved    int             `json:"resolved" jsonschema:"key hashes that are equal or absent on both sides now"`
	Rows        []recheckRowOut `json:"rows"`
	Warnings    []string        `json:"warnings,omitempty"`
}

func (s *Server) recheckRows(ctx context.Context, _ *mcp.CallToolRequest, in recheckIn) (*mcp.CallToolResult, recheckOut, error) {
	if len(in.KeyHashes) == 0 || len(in.KeyHashes) > maxRecheckKeyHashes {
		return nil, recheckOut{}, fmt.Errorf("key_hashes must hold 1 to %d values", maxRecheckKeyHashes)
	}
	for _, h := range in.KeyHashes {
		if _, err := tablediff.BucketOf(h, 1); err != nil {
			return nil, recheckOut{}, err
		}
	}
	key, explicit := tableKey(in.Key)

	s.call.Lock()
	defer s.call.Unlock()
	ss, err := s.begin(ctx)
	if err != nil {
		return nil, recheckOut{}, err
	}
	defer ss.close()

	rows, warnings, err := compare.Recheck(ctx, ss.source, ss.target, in.Schema, in.Name, compare.TableOptions{
		Scope: s.cfg.Scope, Key: key, ExplicitKey: explicit,
	}, in.KeyHashes)
	if err != nil {
		return nil, recheckOut{}, err
	}
	shown := s.keysShown(in.Schema, in.Name)
	out := recheckOut{Schema: in.Schema, Name: in.Name, KeysShown: shown, Rows: []recheckRowOut{},
		Warnings: append(ss.warnings, warnings...)}
	for _, r := range rows {
		switch r.Kind {
		case compare.RecheckEqual, compare.RecheckAbsent:
			out.Resolved++
		default:
			out.StillDiffer++
		}
		var k *string
		if r.Kind != compare.RecheckAbsent {
			k = withKey(shown, r.Key)
		}
		out.Rows = append(out.Rows, recheckRowOut{Kind: r.Kind, KeyHash: r.KeyHash, Key: k})
	}
	return nil, out, nil
}

func clampLimit(limit, def, max int) (int, error) {
	switch {
	case limit == 0:
		return def, nil
	case limit < 0 || limit > max:
		return 0, fmt.Errorf("limit must be between 1 and %d", max)
	}
	return limit, nil
}
