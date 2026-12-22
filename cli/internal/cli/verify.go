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

// runVerify recomputes the baseline scope in the current database, compares it
// with the stored objects and maps the chosen --fail-on policy to an exit code.
func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("verify", stderr)
	dsn := fs.String("db", "", "connection string")
	dsnAlias := fs.String("dsn", "", "connection string (alias for --db)")
	configPath := fs.String("config", "", "config file (default: .pgics.yaml)")
	profileName := fs.String("profile", "", "config profile")
	connectTimeout := fs.Duration("connect-timeout", 0, "connect timeout")
	applicationName := fs.String("application-name", "", "application_name for pg_stat_activity")
	baselinePath := fs.String("baseline", "", "baseline file")
	formatValue := fs.String("format", "text", "text, json or junit")
	outputPath := fs.String("output", "-", "report file, or - for stdout")
	metricsPath := fs.String("metrics-file", "", "write the result as Prometheus metrics to this .prom file (node_exporter textfile collector)")
	failOnValue := fs.String("fail-on", "any", "changed, schema-changed, new, missing, any or none")
	showOK := fs.Bool("show-ok", false, "include unchanged objects")
	allowVersion := fs.Bool("allow-version-mismatch", false, "allow a different PostgreSQL major")
	changedSince := fs.Bool("changed-since", false, "reuse unchanged objects from the baseline (logical only; heuristic)")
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
	if !set["fail-on"] && profile.FailOn != "" {
		*failOnValue = profile.FailOn
	}
	*showOK = boolValue(set, "show-ok", *showOK, profile.ShowOK)
	*changedSince = boolValue(set, "changed-since", *changedSince, profile.ChangedSince)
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
	failOn, err := parseFailOn(*failOnValue)
	if err != nil {
		return commandError(stderr, err)
	}
	if *workers < 0 || *timeout < 0 || *connectTimeout < 0 {
		return commandError(stderr, errors.New("--workers, --timeout and --connect-timeout must be >= 0"))
	}

	key, err := signingKey(*keyFile, set["key-file"], profilePath(base, profile.KeyFile))
	if err != nil {
		return commandError(stderr, err)
	}
	if sameFilePath(*outputPath, *baselinePath) {
		return commandError(stderr, errors.New("--output must not overwrite the baseline file"))
	}
	metrics, err := newMetricsFile(*metricsPath, "verify", *baselinePath, *outputPath)
	if err != nil {
		return commandError(stderr, err)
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
	if *changedSince && oldB.Kind != baseline.KindLogical {
		return commandError(stderr, errors.New("--changed-since is supported only for logical baselines"))
	}
	prior := make(map[string]baseline.Object, len(oldB.Objects))
	for _, o := range oldB.Objects {
		prior[o.Key()] = o
	}

	db, err := pgdb.OpenWithOptions(ctx, *dsn, pgdb.ConnectOptions{
		Timeout:         *connectTimeout,
		ApplicationName: *applicationName,
	})
	if err != nil {
		return commandError(stderr, err)
	}
	defer db.Close()
	if *changedSince && !*quiet {
		fmt.Fprintln(stderr, "warning: --changed-since uses table statistics as a heuristic; use a full verify when exactness is required")
	}

	reused := 0
	curB, err := pgdb.Snapshot(ctx, db, pgdb.Options{
		ToolVersion: Version,
		Kind:        oldB.Kind,
		Hash:        oldB.Hash,
		Scope:       oldB.Scope,
		// Objects that are gone are reported as missing, but an empty
		// baseline has nothing to miss.
		RequireMatch: len(oldB.Objects) == 0,
		Workers:      *workers,
		Timeout:      *timeout,
		ChangedOnly:  *changedSince,
		Prior:        prior,
		Reused:       &reused,
		Progress:     progress(*quiet, stderr),
		Warning: func(msg string) {
			fmt.Fprintln(stderr, "warning: "+msg)
		},
		Precheck: func(header *baseline.Baseline) error {
			return checkCompatibility(oldB, header, *allowVersion)
		},
	})
	if err != nil {
		return snapshotError(stderr, err)
	}
	if *changedSince && !*quiet {
		fmt.Fprintf(stderr, "changed-since: reused %d objects, checksummed %d\n", reused, len(curB.Objects)-reused)
	}
	if oldB.ExtensionVersion != curB.ExtensionVersion {
		fmt.Fprintf(stderr, "warning: baseline extension %s, current extension %s\n",
			oldB.ExtensionVersion, curB.ExtensionVersion)
	}
	if oldB.Database != curB.Database {
		fmt.Fprintf(stderr, "warning: baseline database %q, current database %q\n",
			oldB.Database, curB.Database)
	}

	changes, summary, comparable := baseline.DiffBaselines(oldB, curB)
	if !comparable {
		warnSchemaHashVersion(stderr, "pg_integrity_checksums update --yes")
	}
	warnUncomparedDefinitions(stderr, oldB, curB)
	if format == "json" {
		if err := writeVerifyJSON(out, oldB, changes, summary, *showOK); err != nil {
			return commandError(stderr, err)
		}
	} else if format == "junit" {
		if err := writeVerifyJUnit(out, oldB, changes, summary, *showOK); err != nil {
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

	failed := baseline.FailOn(summary, failOn)
	if err := metrics.verify(*profileName, *baselinePath, curB, summary, failed); err != nil {
		return commandError(stderr, err)
	}
	if failed {
		return 1
	}
	return 0
}
