package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

// runDiff compares two saved baselines without a database connection.
// Flags are parsed manually so they may appear before or after the file names
// (the standard flag package stops at the first positional argument).
func runDiff(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("diff", stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pg_integrity_checksums diff [--format text|json|junit] [--output FILE] [--key-file FILE] [--show-ok] [--no-fail] OLD NEW")
	}
	formatValue := "text"
	outputPath := "-"
	keyFile := ""
	keyFileGiven := false
	showOK := false
	noFail := false
	files := make([]string, 0, 2)

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			fs.Usage()
			return 0
		case a == "--format":
			i++
			if i >= len(args) {
				return commandError(stderr, errors.New("--format requires a value"))
			}
			formatValue = args[i]
		case strings.HasPrefix(a, "--format="):
			formatValue = strings.TrimPrefix(a, "--format=")
		case a == "--output":
			i++
			if i >= len(args) {
				return commandError(stderr, errors.New("--output requires a value"))
			}
			outputPath = args[i]
		case strings.HasPrefix(a, "--output="):
			outputPath = strings.TrimPrefix(a, "--output=")
		case a == "--key-file":
			i++
			if i >= len(args) {
				return commandError(stderr, errors.New("--key-file requires a value"))
			}
			keyFile, keyFileGiven = args[i], true
		case strings.HasPrefix(a, "--key-file="):
			keyFile, keyFileGiven = strings.TrimPrefix(a, "--key-file="), true
		case a == "--show-ok":
			showOK = true
		case a == "--no-fail":
			noFail = true
		case a == "--":
			files = append(files, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
			return commandError(stderr, fmt.Errorf("unknown diff flag %q", a))
		default:
			files = append(files, a)
		}
	}
	if len(files) != 2 {
		fmt.Fprintln(stderr, "error: diff requires OLD and NEW baseline files")
		fs.Usage()
		return 2
	}
	format, err := parseFormat(formatValue)
	if err != nil {
		return commandError(stderr, err)
	}
	key, err := signingKey(keyFile, keyFileGiven, "")
	if err != nil {
		return commandError(stderr, err)
	}
	if sameFilePath(outputPath, files[0]) || sameFilePath(outputPath, files[1]) {
		return commandError(stderr, errors.New("--output must not overwrite a baseline input"))
	}
	out, closeOutput, err := outputWriter(stdout, outputPath)
	if err != nil {
		return commandError(stderr, err)
	}
	defer closeOutput()
	oldB, err := loadBaseline(files[0], key, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: invalid old baseline: %v\n", err)
		return 3
	}
	newB, err := loadBaseline(files[1], key, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: invalid new baseline: %v\n", err)
		return 3
	}
	if oldB.Kind != newB.Kind {
		fmt.Fprintf(stderr, "error: baseline kinds differ: %s and %s\n", oldB.Kind, newB.Kind)
		return 3
	}
	if oldB.Hash != newB.Hash {
		fmt.Fprintf(stderr, "error: baseline hashes differ: %q and %q\n", oldB.Hash, newB.Hash)
		return 3
	}
	changes, summary, comparable := baseline.DiffBaselines(oldB, newB)
	if !comparable {
		warnSchemaHashVersion(stderr, "re-capturing the older baseline")
	}
	warnUncomparedDefinitions(stderr, oldB, newB)
	if format == "json" {
		if err := writeDiffJSON(out, oldB, newB, changes, summary, showOK); err != nil {
			return commandError(stderr, err)
		}
	} else if format == "junit" {
		if err := writeDiffJUnit(out, oldB, newB, changes, summary, showOK); err != nil {
			return commandError(stderr, err)
		}
	} else {
		if err := writeText(out, func(w io.Writer) {
			writeChangesText(w, changes, showOK)
			writeSummary(w, summary)
		}); err != nil {
			return commandError(stderr, err)
		}
	}
	if !noFail && summary.HasChanges() {
		return 1
	}
	return 0
}
