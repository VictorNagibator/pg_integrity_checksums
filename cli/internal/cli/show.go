package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

// runShow prints baseline metadata or the full stored document. Like diff,
// it accepts flags on either side of the filename.
func runShow(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	_ = ctx
	fs := newFlagSet("show", stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: pg_integrity_checksums show [--format text|json] [--objects] [--key-file FILE] FILE")
	}
	formatValue := "text"
	outputPath := "-"
	keyFile := ""
	keyFileGiven := false
	showObjects := false
	files := make([]string, 0, 1)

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
		case a == "--objects":
			showObjects = true
		case a == "--":
			files = append(files, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-") && a != "-":
			return commandError(stderr, fmt.Errorf("unknown show flag %q", a))
		default:
			files = append(files, a)
		}
	}
	if len(files) != 1 {
		fmt.Fprintln(stderr, "error: show requires one baseline file")
		fs.Usage()
		return 2
	}
	format, err := parseFormat(formatValue)
	if err != nil {
		return commandError(stderr, err)
	}
	if format == "junit" {
		return commandError(stderr, errors.New("show does not support --format junit"))
	}
	key, err := signingKey(keyFile, keyFileGiven, "")
	if err != nil {
		return commandError(stderr, err)
	}
	if sameFilePath(outputPath, files[0]) {
		return commandError(stderr, errors.New("--output must not overwrite the baseline input"))
	}
	out, closeOutput, err := outputWriter(stdout, outputPath)
	if err != nil {
		return commandError(stderr, err)
	}
	defer closeOutput()
	stdout = out
	b, err := loadBaseline(files[0], key, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: invalid baseline: %v\n", err)
		return 3
	}
	if format == "json" {
		if err := encodeJSON(stdout, b); err != nil {
			return commandError(stderr, err)
		}
		return 0
	}
	if err := writeText(stdout, func(w io.Writer) { writeShowText(w, b, showObjects, key != nil) }); err != nil {
		return commandError(stderr, err)
	}
	return 0
}

// writeShowText prints the metadata of a baseline and, optionally, its objects.
func writeShowText(w io.Writer, b *baseline.Baseline, showObjects, signatureChecked bool) {
	ok, skipped := 0, 0
	for _, o := range b.Objects {
		if o.Status == baseline.StatusOK {
			ok++
		} else {
			skipped++
		}
	}
	fmt.Fprintf(w, "format: %s\n", b.Format)
	if b.BaselineID != "" {
		fmt.Fprintf(w, "baseline_id: %s\n", b.BaselineID)
	}
	if signatureChecked {
		fmt.Fprintln(w, "signature: valid")
	} else if b.Signature != "" {
		fmt.Fprintln(w, "signature: not checked")
	}
	fmt.Fprintf(w, "created_at: %s\n", b.CreatedAt)
	fmt.Fprintf(w, "kind: %s\n", b.Kind)
	fmt.Fprintf(w, "extension: %s\n", b.ExtensionVersion)
	fmt.Fprintf(w, "postgres: %d\n", b.PostgresVersion)
	fmt.Fprintf(w, "database: %s\n", b.Database)
	if b.Kind == baseline.KindPhysical {
		fmt.Fprintf(w, "system_identifier: %s\n", b.SystemIdentifier)
		fmt.Fprintf(w, "database_oid: %d\n", b.DatabaseOID)
	}
	fmt.Fprintf(w, "objects: %d (ok=%d skipped=%d)\n", len(b.Objects), ok, skipped)
	if showObjects {
		for _, o := range b.Objects {
			line := fmt.Sprintf("%-5s %s.%s", o.Kind, o.Schema, o.Name)
			if o.Kind == baseline.ObjectIndex && o.TableName != "" {
				line += fmt.Sprintf(" on %s.%s", o.TableSchema, o.TableName)
			}
			line += fmt.Sprintf(" %s", o.Status)
			if o.Checksum != "" {
				line += " " + o.Checksum
			}
			if o.Reason != "" {
				line += " reason=" + o.Reason
			}
			fmt.Fprintln(w, line)
		}
	}
}
