package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// Version is overridden at release time with -ldflags -X. The default is
// used by local builds and tests.
var Version = "0.9.0-dev"

// Run dispatches one CLI invocation and returns the process exit code.
// stdout is reserved for data (JSON, diffs, reports); progress and errors go to
// stderr so shell pipelines stay clean.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	case "version", "--version":
		fmt.Fprintf(stdout, "pg_integrity_checksums %s\n", Version)
		return 0
	case "init":
		return runInit(args[1:], stdout, stderr)
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "capture":
		return runCapture(ctx, args[1:], stdout, stderr)
	case "verify":
		return runVerify(ctx, args[1:], stdout, stderr)
	case "diff":
		return runDiff(ctx, args[1:], stdout, stderr)
	case "compare":
		return runCompare(ctx, args[1:], stdout, stderr)
	case "mcp":
		return runMCP(ctx, args[1:], stderr)
	case "show":
		return runShow(ctx, args[1:], stdout, stderr)
	case "update":
		return runUpdate(ctx, args[1:], stdout, stderr)
	case "doctor":
		return runDoctor(ctx, args[1:], stdout, stderr)
	case "completion":
		return runCompletion(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

// newFlagSet creates a flag set that reports errors to stderr instead of
// exiting, because Run must return an exit code to main.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "usage: pg_integrity_checksums %s [options]\n", name)
		fs.PrintDefaults()
	}
	return fs
}

// parseFlags parses a command's flags and rejects positional arguments.
// It returns -1 when parsing succeeded; any other value is the final exit code
// (0 for --help, 2 for a usage error).
func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer) int {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "error: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		fs.Usage()
		return 2
	}
	return -1
}

// progress returns nil in quiet mode; Snapshot checks for nil before calling
// it, so the rest of the code does not need quiet-mode branches.
func progress(quiet bool, stderr io.Writer) func(string) {
	if quiet {
		return nil
	}
	return func(s string) {
		fmt.Fprintf(stderr, "checking %s\n", s)
	}
}

// warnSchemaHashVersion explains why schema changes were not compared:
// schema_hash values computed by different CLI versions cannot be matched.
func warnSchemaHashVersion(stderr io.Writer, remedy string) {
	fmt.Fprintf(stderr, "warning: the baselines use different schema_hash versions; "+
		"schema changes are not reported (data checksums are still compared). "+
		"Refresh with %s.\n", remedy)
}

// warnUncomparedDefinitions says that a changed expression is not reported
// between PostgreSQL major versions.
func warnUncomparedDefinitions(stderr io.Writer, oldB, newB *baseline.Baseline) {
	if n := baseline.UncomparedDefinitions(oldB, newB); n > 0 {
		fmt.Fprintf(stderr, "warning: the expressions of %d object(s) (defaults, CHECK constraints, index expressions, view queries) are not compared: "+
			"PostgreSQL %d and %d can print them differently (data, columns and other constraints are compared)\n",
			n, oldB.PostgresVersion/10000, newB.PostgresVersion/10000)
	}
}

// snapshotError reports a failed snapshot.  A baseline that does not match
// the server (see checkCompatibility) exits with 3, like an invalid baseline;
// other errors exit with the usual command error code.
func snapshotError(stderr io.Writer, err error) int {
	var incompatible *pgdb.IncompatibleError
	if errors.As(err, &incompatible) {
		fmt.Fprintf(stderr, "error: incompatible baseline: %v\n", incompatible.Err)
		return 3
	}
	return commandError(stderr, err)
}

// checkCompatibility refuses comparisons that cannot be meaningful:
// different checksum kinds, a different PostgreSQL major by default, and a
// physical baseline from another cluster or database.  It runs as the
// snapshot's Precheck, before any relation is checksummed, so curB carries
// only the identity fields.
func checkCompatibility(oldB, curB *baseline.Baseline, allowVersion bool) error {
	if oldB.Kind != curB.Kind {
		return fmt.Errorf("baseline kind %q, current kind %q", oldB.Kind, curB.Kind)
	}
	if oldB.Hash != curB.Hash {
		return fmt.Errorf("baseline hash %q, current hash %q", oldB.Hash, curB.Hash)
	}
	if !allowVersion && !baseline.SameMajor(oldB, curB) {
		return fmt.Errorf("baseline PostgreSQL %d, current PostgreSQL %d",
			oldB.PostgresVersion, curB.PostgresVersion)
	}
	if oldB.Kind == baseline.KindPhysical {
		if oldB.SystemIdentifier != curB.SystemIdentifier {
			return errors.New("physical baseline belongs to another PostgreSQL cluster")
		}
		if oldB.DatabaseOID != curB.DatabaseOID {
			return errors.New("physical baseline belongs to another database")
		}
	}
	return nil
}
