package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// runDoctor performs a cheap environment check: extension version, server,
// current user and the number of relations that the default scope discovers.
// It deliberately does not compute checksums.
func runDoctor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("doctor", stderr)
	dsn := fs.String("db", "", "connection string")
	dsnAlias := fs.String("dsn", "", "connection string (alias for --db)")
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "", "application_name for pg_stat_activity")
	timeout := fs.Duration("timeout", 0, "statement timeout")
	verbose := fs.Bool("verbose", false, "list every discovered object")
	strict := fs.Bool("strict", false, "exit 1 when a preflight problem is found")
	formatValue := fs.String("format", "text", "text or json")
	outputPath := fs.String("output", "-", "report file, or - for stdout")
	quiet := fs.Bool("quiet", false, "suppress progress")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}

	profile, _, err := loadProfile(*configPath, *profileName)
	if err != nil {
		return commandError(stderr, err)
	}
	set := flagSet(fs)
	if !set["db"] && !set["dsn"] {
		if value := profile.ResolveDSN(); value != "" {
			*dsn = value
		}
	}
	if effective, err := resolveDSN(*dsn, *dsnAlias); err != nil {
		return commandError(stderr, err)
	} else {
		*dsn = effective
	}
	if !set["timeout"] && profile.Timeout != "" {
		parsed, err := profileDuration(profile.Timeout)
		if err != nil {
			return commandError(stderr, err)
		}
		*timeout = parsed
	}
	if !set["connect-timeout"] && profile.ConnectTimeout != "" {
		parsed, err := profileDuration(profile.ConnectTimeout)
		if err != nil {
			return commandError(stderr, err)
		}
		*connectTimeout = parsed
	}
	if !set["application-name"] && profile.ApplicationName != "" {
		*applicationName = profile.ApplicationName
	}
	*verbose = boolValue(set, "verbose", *verbose, profile.Verbose)
	if !set["format"] && profile.Format != "" {
		*formatValue = profile.Format
	}
	format, err := parseFormat(*formatValue)
	if err != nil {
		return commandError(stderr, err)
	}
	if format == "junit" {
		return commandError(stderr, errors.New("doctor does not support --format junit"))
	}
	if *timeout < 0 || *connectTimeout < 0 {
		return commandError(stderr, errors.New("--timeout and --connect-timeout must be >= 0"))
	}

	out, closeOutput, err := outputWriter(stdout, *outputPath)
	if err != nil {
		return commandError(stderr, err)
	}
	defer closeOutput()
	stdout = out

	db, err := pgdb.OpenWithOptions(ctx, *dsn, pgdb.ConnectOptions{
		Timeout:         *connectTimeout,
		ApplicationName: *applicationName,
	})
	if err != nil {
		return commandError(stderr, err)
	}
	defer db.Close()
	if *timeout > 0 {
		ms := timeout.Milliseconds()
		if ms < 1 {
			ms = 1
		}
		if _, err := db.ExecContext(ctx,
			"SELECT set_config('statement_timeout', $1, false)",
			fmt.Sprintf("%dms", ms)); err != nil {
			return commandError(stderr, err)
		}
	}
	info, err := pgdb.ReadInfo(ctx, db)
	if err != nil {
		return commandError(stderr, err)
	}
	scope := baseline.NewScope()
	scope.Schemas = append(scope.Schemas, profile.Schemas...)
	scope.ExcludeSchemas = append(scope.ExcludeSchemas, profile.ExcludeSchemas...)
	scope.Tables = append(scope.Tables, profile.Tables...)
	scope.ExcludeTables = append(scope.ExcludeTables, profile.ExcludeTables...)
	if profile.IncludeSystem != nil {
		scope.IncludeSystem = *profile.IncludeSystem
	}
	if profile.IncludeIndexes != nil {
		scope.IncludeIndexes = *profile.IncludeIndexes
	}
	if profile.IncludeSequences != nil {
		scope.IncludeSequences = *profile.IncludeSequences
	}
	items, err := pgdb.Inspect(ctx, db, scope)
	if err != nil {
		return commandError(stderr, err)
	}
	problems := 0
	for _, item := range items {
		if item.Reason != "" {
			problems++
		}
	}
	if !*quiet {
		fmt.Fprintln(stderr, "checking extension and scope")
	}
	if format == "json" {
		objects := make([]map[string]any, 0, len(items))
		for _, item := range items {
			objects = append(objects, map[string]any{
				"kind": item.Kind, "schema": item.Schema, "name": item.Name,
				"table_schema": item.TableSchema, "table_name": item.TableName,
				"can_select": item.CanSelect, "rls": item.RLS, "reason": item.Reason,
			})
		}
		if err := encodeJSON(stdout, map[string]any{
			"extension": info.ExtensionVersion, "postgres": info.PostgresVersion,
			"database": info.Database, "current_user": info.CurrentUser,
			"objects": objects, "preflight_problems": problems,
		}); err != nil {
			return commandError(stderr, err)
		}
	} else {
		if err := writeText(stdout, func(w io.Writer) {
			fmt.Fprintf(w, "extension: %s\n", info.ExtensionVersion)
			fmt.Fprintf(w, "postgres: %d\n", info.PostgresVersion)
			fmt.Fprintf(w, "database: %s\n", info.Database)
			fmt.Fprintf(w, "current_user: %s\n", info.CurrentUser)
			fmt.Fprintf(w, "objects_in_default_scope: %d\n", len(items))
			fmt.Fprintf(w, "preflight_problems: %d\n", problems)
			if *verbose {
				for _, item := range items {
					line := fmt.Sprintf("%-5s %s.%s", item.Kind, item.Schema, item.Name)
					if item.Reason != "" {
						line += " WARN " + item.Reason
					} else {
						line += " OK"
					}
					fmt.Fprintln(w, line)
				}
			}
		}); err != nil {
			return commandError(stderr, err)
		}
	}
	if *strict && problems > 0 {
		return 1
	}
	return 0
}
