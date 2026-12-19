package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/mcpserver"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// mcpTransport is the transport of the mcp command; tests replace it.
var mcpTransport = func() mcp.Transport { return &mcp.StdioTransport{} }

// runMCP serves the MCP tools of package mcpserver on stdin and stdout until
// the client closes the connection.  stdout carries the protocol only.
func runMCP(ctx context.Context, args []string, stderr io.Writer) int {
	fs := newFlagSet("mcp", stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pg_integrity_checksums mcp [--profile NAME] [--source DSN --target DSN] [options]")
		fmt.Fprintln(stderr, "Serves MCP tools that compare two databases on stdin/stdout.")
		fs.PrintDefaults()
	}
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile")
	sourceDSN := fs.String("source", "", "connection string of the source database")
	targetDSN := fs.String("target", "", "connection string of the target database")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "pg_integrity_checksums mcp", "application_name for pg_stat_activity")
	var schemas, excludeSchemas, tables, excludeTables, showKeys stringList
	fs.Var(&schemas, "schema", "include schema (repeatable or comma-separated; globs allowed)")
	fs.Var(&excludeSchemas, "exclude-schema", "exclude schema (repeatable; globs allowed)")
	fs.Var(&tables, "table", "include schema.table (repeatable; globs allowed)")
	fs.Var(&excludeTables, "exclude-table", "exclude schema.table (repeatable; globs allowed)")
	fs.Var(&showKeys, "show-keys", "schema.table whose key values the tools may return (repeatable; globs allowed; default: none)")
	includeSystem := fs.Bool("include-system", false, "include system schemas")
	maxRows := fs.Int64("max-rows", mcpserver.DefaultMaxRows, "most rows diff_table reads from the differing buckets of a table")
	workers := fs.Int("workers", 0, "pg_integrity_checksums.workers on both servers")
	timeout := fs.Duration("timeout", 0, "statement timeout")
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
	if !set["show-keys"] {
		showKeys = append(showKeys, profile.ShowKeys...)
	}
	*includeSystem = boolValue(set, "include-system", *includeSystem, profile.IncludeSystem)
	*workers = intValue(set, "workers", *workers, profile.Workers)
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

	// An empty connection string would fall back to DATABASE_URL for both
	// sides, comparing a database with itself.
	if *sourceDSN == "" || *targetDSN == "" {
		return commandError(stderr, errors.New("source and target are required (--source and --target, or source and target in the profile)"))
	}
	if *maxRows < 1 || *workers < 0 || *timeout < 0 || *connectTimeout < 0 {
		return commandError(stderr, errors.New("--max-rows must be >= 1; --workers, --timeout and --connect-timeout must be >= 0"))
	}

	scope := baseline.Scope{
		Schemas:        schemas,
		ExcludeSchemas: excludeSchemas,
		Tables:         tables,
		ExcludeTables:  excludeTables,
		IncludeSystem:  *includeSystem,
	}
	if err := pgdb.ValidateScope(scope); err != nil {
		return commandError(stderr, err)
	}
	if err := pgdb.ValidatePatterns("show-keys", showKeys); err != nil {
		return commandError(stderr, err)
	}

	srv, state := mcpserver.New(mcpserver.Config{
		SourceDSN: *sourceDSN,
		TargetDSN: *targetDSN,
		Connect:   pgdb.ConnectOptions{Timeout: *connectTimeout, ApplicationName: *applicationName},
		Side:      pgdb.SideOptions{Workers: *workers, Timeout: *timeout},
		Scope:     scope,
		ShowKeys:  showKeys,
		MaxRows:   *maxRows,
		Version:   Version,
	})
	defer state.Close()
	fmt.Fprintln(stderr, "pg_integrity_checksums mcp: serving MCP on stdin/stdout")
	if err := srv.Run(ctx, mcpTransport()); err != nil && !errors.Is(err, context.Canceled) {
		return commandError(stderr, err)
	}
	return 0
}
