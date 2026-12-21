package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

// keyEnv holds the signing key itself, for CI secrets.
const keyEnv = "PGICS_BASELINE_KEY"

const keyFileUsage = "file with the key that signs the baseline (or " + keyEnv + ")"

// signingKey returns the key from --key-file, PGICS_BASELINE_KEY or the
// profile's key_file, in that order, or nil when none is set. A key that is set
// but unusable is an error: a CI secret that is missing expands to an empty
// variable, and must not turn the check off.
func signingKey(keyFile string, flagGiven bool, profileKeyFile string) ([]byte, error) {
	source := "--key-file"
	var key []byte
	if value, ok := os.LookupEnv(keyEnv); ok && !flagGiven {
		source = keyEnv
		key = []byte(value)
	} else {
		if !flagGiven {
			source = "key_file"
			keyFile = profileKeyFile
			if keyFile == "" {
				return nil, nil
			}
		}
		if keyFile == "" {
			return nil, errors.New("--key-file is empty")
		}
		data, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, fmt.Errorf("read signing key: %w", err)
		}
		key = data
	}
	key = bytes.TrimRight(key, "\r\n")
	if len(key) < baseline.MinKeyLength {
		return nil, fmt.Errorf("the signing key in %s is shorter than %d bytes", source, baseline.MinKeyLength)
	}
	return key, nil
}

// loadBaseline loads a baseline and warns about a signature nobody checks.
func loadBaseline(path string, key []byte, stderr io.Writer) (*baseline.Baseline, error) {
	b, err := baseline.LoadSigned(path, key)
	if err == nil && key == nil && b.Signature != "" {
		fmt.Fprintf(stderr, "warning: %s is signed, but no key is set, so the signature is not checked\n", path)
	}
	return b, err
}
