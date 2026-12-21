package cli

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/config"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// runCapture discovers objects, computes checksums in one snapshot and writes
// a baseline. The scope recorded here is what verify and update reuse later.
func runCapture(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("capture", stderr)
	dsn := fs.String("db", "", "connection string")
	dsnAlias := fs.String("dsn", "", "connection string (alias for --db)")
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "", "application_name for pg_stat_activity")
	output := fs.String("output", "baseline.json", "output file, or - for stdout")
	kindValue := fs.String("kind", baseline.KindLogical, "logical or physical")
	hashValue := fs.String("hash", baseline.HashFNV32, "fnv32 (v1 baseline), fnv64, crc32c or xxh3 (v2)")
	var schemas, excludeSchemas, tables, excludeTables stringList
	fs.Var(&schemas, "schema", "include schema (repeatable or comma-separated; globs allowed)")
	fs.Var(&excludeSchemas, "exclude-schema", "exclude schema (repeatable; globs allowed)")
	fs.Var(&tables, "table", "include schema.table (repeatable; globs allowed)")
	fs.Var(&excludeTables, "exclude-table", "exclude schema.table (repeatable; globs allowed)")
	includeSystem := fs.Bool("include-system", false, "include system schemas")
	noIndexes := fs.Bool("no-indexes", false, "do not capture indexes")
	noSequences := fs.Bool("no-sequences", false, "do not capture sequences")
	keyFile := fs.String("key-file", "", keyFileUsage)
	workers := fs.Int("workers", 0, "pg_integrity_checksums.workers")
	timeout := fs.Duration("timeout", 0, "statement timeout, e.g. 5m")
	strict := fs.Bool("strict", false, "fail when an object cannot be checksummed")
	quiet := fs.Bool("quiet", false, "suppress progress")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}

	profile, cfgPath, err := loadProfile(*configPath, *profileName)
	if err != nil {
		return commandError(stderr, err)
	}
	set := flagSet(fs)
	base := config.BaseDir(cfgPath)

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
	if !set["kind"] && profile.Kind != "" {
		*kindValue = profile.Kind
	}
	if !set["hash"] && profile.Hash != "" {
		*hashValue = profile.Hash
	}
	if !set["output"] && profile.Output != "" {
		*output = profilePath(base, profile.Output)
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
	if !set["no-indexes"] && profile.IncludeIndexes != nil {
		*noIndexes = !*profile.IncludeIndexes
	}
	if !set["no-sequences"] && profile.IncludeSequences != nil {
		*noSequences = !*profile.IncludeSequences
	}
	*workers = intValue(set, "workers", *workers, profile.Workers)
	if !set["timeout"] && profile.Timeout != "" {
		parsed, err := profileDuration(profile.Timeout)
		if err != nil {
			return commandError(stderr, err)
		}
		*timeout = parsed
	}
	*strict = boolValue(set, "strict", *strict, profile.Strict)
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
	if *connectTimeout < 0 {
		return commandError(stderr, errors.New("--connect-timeout must be >= 0"))
	}

	kind, err := parseKind(*kindValue)
	if err != nil {
		return commandError(stderr, err)
	}
	hash, err := parseHash(*hashValue)
	if err != nil {
		return commandError(stderr, err)
	}
	// fnv32 keeps writing v1 baselines; every other algorithm needs v2.
	baselineHash := ""
	if hash != baseline.HashFNV32 {
		baselineHash = hash
	}
	if *workers < 0 {
		return commandError(stderr, errors.New("--workers must be >= 0"))
	}
	if *timeout < 0 {
		return commandError(stderr, errors.New("--timeout must be >= 0"))
	}

	key, err := signingKey(*keyFile, set["key-file"], profilePath(base, profile.KeyFile))
	if err != nil {
		return commandError(stderr, err)
	}
	scope := baseline.NewScope()
	scope.Schemas = append(scope.Schemas, schemas...)
	scope.ExcludeSchemas = append(scope.ExcludeSchemas, excludeSchemas...)
	scope.Tables = append(scope.Tables, tables...)
	scope.ExcludeTables = append(scope.ExcludeTables, excludeTables...)
	scope.IncludeSystem = *includeSystem
	scope.IncludeIndexes = !*noIndexes
	scope.IncludeSequences = !*noSequences

	db, err := pgdb.OpenWithOptions(ctx, *dsn, pgdb.ConnectOptions{
		Timeout:         *connectTimeout,
		ApplicationName: *applicationName,
	})
	if err != nil {
		return commandError(stderr, err)
	}
	defer db.Close()

	b, err := pgdb.Snapshot(ctx, db, pgdb.Options{
		ToolVersion: Version,
		Kind:        kind,
		Hash:        baselineHash,
		Scope:       scope,
		Workers:     *workers,
		Timeout:     *timeout,
		Strict:      *strict,
		// An empty baseline of a misspelled scope would always verify clean.
		RequireMatch: true,
		Progress:     progress(*quiet, stderr),
		// Sequences are captured by default; only an explicit request
		// fails on an extension that cannot checksum them.
		SequencesOptional: !set["no-sequences"] && profile.IncludeSequences == nil,
		Warning: func(msg string) {
			fmt.Fprintln(stderr, "warning: "+msg)
		},
	})
	if err != nil {
		return commandError(stderr, err)
	}
	if err := baseline.SaveSigned(*output, b, stdout, key); err != nil {
		return commandError(stderr, err)
	}
	if !*quiet {
		skipped := 0
		for _, o := range b.Objects {
			if o.Status == baseline.StatusSkipped {
				skipped++
			}
		}
		where := *output
		if where == "-" {
			where = "stdout"
		}
		fmt.Fprintf(stderr, "captured %d objects (%d skipped) to %s\n", len(b.Objects), skipped, where)
	}
	return 0
}
