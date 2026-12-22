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

// runUpdate replaces a baseline after showing the diff. --yes is mandatory
// unless --dry-run is used: a corrupted database must never silently overwrite
// a known-good baseline.
func runUpdate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("update", stderr)
	dsn := fs.String("db", "", "connection string")
	dsnAlias := fs.String("dsn", "", "connection string (alias for --db)")
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "", "application_name for pg_stat_activity")
	baselinePath := fs.String("baseline", "", "baseline file")
	allowVersion := fs.Bool("allow-version-mismatch", false, "allow a different PostgreSQL major")
	yes := fs.Bool("yes", false, "confirm replacing the baseline")
	dryRun := fs.Bool("dry-run", false, "print the diff without writing")
	formatValue := fs.String("format", "text", "text, json or junit")
	outputPath := fs.String("output", "-", "diff report file, or - for stdout")
	showOK := fs.Bool("show-ok", false, "include unchanged objects")
	keyFile := fs.String("key-file", "", keyFileUsage)
	workers := fs.Int("workers", 0, "pg_integrity_checksums.workers")
	timeout := fs.Duration("timeout", 0, "statement timeout")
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
	if !set["baseline"] && profile.Baseline != "" {
		*baselinePath = profilePath(base, profile.Baseline)
	}
	if !set["format"] && profile.Format != "" {
		*formatValue = profile.Format
	}
	*showOK = boolValue(set, "show-ok", *showOK, profile.ShowOK)
	*workers = intValue(set, "workers", *workers, profile.Workers)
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
	if *baselinePath == "" {
		return commandError(stderr, errors.New("--baseline is required (or set baseline in the config profile)"))
	}
	format, err := parseFormat(*formatValue)
	if err != nil {
		return commandError(stderr, err)
	}
	if *workers < 0 || *timeout < 0 || *connectTimeout < 0 {
		return commandError(stderr, errors.New("--workers, --timeout and --connect-timeout must be >= 0"))
	}
	if !*yes && !*dryRun {
		fmt.Fprintln(stderr, "error: refusing to replace baseline without --yes (use --dry-run to preview)")
		return 4
	}
	key, err := signingKey(*keyFile, set["key-file"], profilePath(base, profile.KeyFile))
	if err != nil {
		return commandError(stderr, err)
	}
	if sameFilePath(*outputPath, *baselinePath) {
		return commandError(stderr, errors.New("--output must not overwrite the baseline file"))
	}
	out, closeOutput, err := outputWriter(stdout, *outputPath)
	if err != nil {
		return commandError(stderr, err)
	}
	defer closeOutput()

	oldB, err := loadBaseline(*baselinePath, key, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: invalid baseline: %v\n", err)
		return 3
	}
	if oldB.Signature != "" && key == nil && !*dryRun {
		return commandError(stderr, errors.New("the baseline is signed; update needs its key (--key-file or "+keyEnv+")"))
	}
	db, err := pgdb.OpenWithOptions(ctx, *dsn, pgdb.ConnectOptions{
		Timeout:         *connectTimeout,
		ApplicationName: *applicationName,
	})
	if err != nil {
		return commandError(stderr, err)
	}
	defer db.Close()

	newB, err := pgdb.Snapshot(ctx, db, pgdb.Options{
		ToolVersion: Version,
		Kind:        oldB.Kind,
		Hash:        oldB.Hash,
		Scope:       oldB.Scope,
		// Objects that are gone are reported as missing, but an empty
		// baseline has nothing to miss.
		RequireMatch: len(oldB.Objects) == 0,
		Workers:      *workers,
		Timeout:      *timeout,
		Progress:     progress(*quiet, stderr),
		Precheck: func(header *baseline.Baseline) error {
			return checkCompatibility(oldB, header, *allowVersion)
		},
	})
	if err != nil {
		return snapshotError(stderr, err)
	}
	// The baseline is about to be replaced by one with current schema
	// hashes, so a version difference needs no warning here.
	changes, summary, _ := baseline.DiffBaselines(oldB, newB)
	warnUncomparedDefinitions(stderr, oldB, newB)
	if format == "json" {
		if err := writeDiffJSON(out, oldB, newB, changes, summary, *showOK); err != nil {
			return commandError(stderr, err)
		}
	} else if format == "junit" {
		if err := writeDiffJUnit(out, oldB, newB, changes, summary, *showOK); err != nil {
			return commandError(stderr, err)
		}
	} else {
		if err := writeText(out, func(w io.Writer) {
			writeChangesText(w, changes, *showOK)
			writeSummary(w, summary)
		}); err != nil {
			return commandError(stderr, err)
		}
	}
	if *dryRun {
		if !*quiet {
			fmt.Fprintln(stderr, "dry run: baseline not written")
		}
		return 0
	}
	if err := baseline.SaveSigned(*baselinePath, newB, stdout, key); err != nil {
		return commandError(stderr, err)
	}
	if !*quiet {
		fmt.Fprintf(stderr, "updated %s with %d objects\n", *baselinePath, len(newB.Objects))
	}
	return 0
}
