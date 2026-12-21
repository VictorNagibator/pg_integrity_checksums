package cli

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/config"
	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/pgdb"
)

// runConfig dispatches the config subcommands.
func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: pg_integrity_checksums config validate|show [options]")
		return 2
	}
	switch args[0] {
	case "validate":
		return runConfigValidate(args[1:], stdout, stderr)
	case "show":
		return runConfigShow(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, "usage: pg_integrity_checksums config validate|show [options]")
		return 0
	default:
		return commandError(stderr, fmt.Errorf("unknown config command %q", args[0]))
	}
}

// runConfigValidate checks one profile or every profile in the file. It does
// not connect to PostgreSQL; DSN environment references are checked only for
// presence.
func runConfigValidate(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config validate", stderr)
	configPath := fs.String("config", "", "config file")
	profileName := fs.String("profile", "", "profile name")
	quiet := fs.Bool("quiet", false, "suppress success output")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}
	f, path, err := config.Load(*configPath)
	if err != nil {
		return commandError(stderr, err)
	}
	if f == nil {
		return commandError(stderr, errors.New("no config file found"))
	}
	if *profileName != "" {
		p, err := f.Select(*profileName)
		if err != nil {
			return commandError(stderr, err)
		}
		if err := validateProfileRuntime(*profileName, p); err != nil {
			return commandError(stderr, err)
		}
	} else {
		for name, p := range f.Profiles {
			if err := validateProfileRuntime(name, p); err != nil {
				return commandError(stderr, err)
			}
		}
	}
	if !*quiet {
		if *profileName != "" {
			fmt.Fprintf(stdout, "config OK: %s (profile %s)\n", path, *profileName)
		} else {
			label := "profiles"
			if len(f.Profiles) == 1 {
				label = "profile"
			}
			fmt.Fprintf(stdout, "config OK: %s (%d %s)\n", path, len(f.Profiles), label)
		}
	}
	return 0
}

// runConfigShow prints the effective profile without revealing passwords.
func runConfigShow(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config show", stderr)
	configPath := fs.String("config", "", "config file")
	profileName := fs.String("profile", "", "profile name")
	if code := parseFlags(fs, args, stderr); code >= 0 {
		return code
	}
	f, path, err := config.Load(*configPath)
	if err != nil {
		return commandError(stderr, err)
	}
	if f == nil {
		return commandError(stderr, errors.New("no config file found"))
	}
	name := *profileName
	if name == "" {
		name = strings.TrimSpace(os.Getenv("PGICS_PROFILE"))
	}
	if name == "" {
		name = f.Default
	}
	if name == "" && len(f.Profiles) == 1 {
		for only := range f.Profiles {
			name = only
		}
	}
	if name == "" {
		return commandError(stderr, errors.New("no profile selected; use --profile"))
	}
	p, err := f.Select(name)
	if err != nil {
		return commandError(stderr, err)
	}
	fmt.Fprintf(stdout, "config: %s\n", path)
	fmt.Fprintf(stdout, "profile: %s\n", name)
	fmt.Fprintf(stdout, "dsn: %s\n", maskDSN(p.ResolveDSN()))
	if p.DSN != "" && strings.HasPrefix(p.DSN, "env:") {
		fmt.Fprintf(stdout, "dsn_source: %s\n", p.DSN)
	}
	// The mcp command's databases, only when the profile sets them.
	for _, side := range []struct{ name, value, resolved string }{
		{"source", p.Source, p.ResolveSource()},
		{"target", p.Target, p.ResolveTarget()},
	} {
		if side.value == "" {
			continue
		}
		fmt.Fprintf(stdout, "%s: %s\n", side.name, maskDSN(side.resolved))
		if strings.HasPrefix(side.value, "env:") {
			fmt.Fprintf(stdout, "%s_source: %s\n", side.name, side.value)
		}
	}
	if len(p.ShowKeys) > 0 {
		fmt.Fprintf(stdout, "show_keys: %s\n", strings.Join(p.ShowKeys, ", "))
	}
	fmt.Fprintf(stdout, "baseline: %s\n", valueOrDash(p.Baseline))
	fmt.Fprintf(stdout, "output: %s\n", valueOrDash(p.Output))
	fmt.Fprintf(stdout, "key_file: %s\n", valueOrDash(p.KeyFile))
	fmt.Fprintf(stdout, "schema: %s\n", joinOrDash(p.Schemas))
	fmt.Fprintf(stdout, "exclude_schema: %s\n", joinOrDash(p.ExcludeSchemas))
	fmt.Fprintf(stdout, "table: %s\n", joinOrDash(p.Tables))
	fmt.Fprintf(stdout, "exclude_table: %s\n", joinOrDash(p.ExcludeTables))
	fmt.Fprintf(stdout, "fail_on: %s\n", valueOrDash(p.FailOn))
	if p.Timeout != "" {
		fmt.Fprintf(stdout, "timeout: %s\n", p.Timeout)
	}
	if p.ConnectTimeout != "" {
		fmt.Fprintf(stdout, "connect_timeout: %s\n", p.ConnectTimeout)
	}
	if p.Workers != nil {
		fmt.Fprintf(stdout, "workers: %d\n", *p.Workers)
	}
	return 0
}

// validateProfileRuntime covers values that config.Load cannot validate
// without the CLI parsers, such as durations and report formats.
func validateProfileRuntime(name string, p config.Profile) error {
	for _, dsn := range []struct{ value, resolved string }{
		{p.DSN, p.ResolveDSN()}, {p.Source, p.ResolveSource()}, {p.Target, p.ResolveTarget()},
	} {
		if strings.HasPrefix(dsn.value, "env:") && dsn.resolved == "" {
			return fmt.Errorf("profile %q: environment variable %s is empty", name, strings.TrimPrefix(dsn.value, "env:"))
		}
	}
	if err := pgdb.ValidateScope(baseline.Scope{
		Schemas: p.Schemas, ExcludeSchemas: p.ExcludeSchemas,
		Tables: p.Tables, ExcludeTables: p.ExcludeTables,
	}); err != nil {
		return fmt.Errorf("profile %q: %w", name, err)
	}
	if err := pgdb.ValidatePatterns("show_keys", p.ShowKeys); err != nil {
		return fmt.Errorf("profile %q: %w", name, err)
	}
	if p.Timeout != "" {
		if _, err := profileDuration(p.Timeout); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	if p.ConnectTimeout != "" {
		if _, err := profileDuration(p.ConnectTimeout); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	if p.Format != "" {
		if _, err := parseFormat(p.Format); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	if p.FailOn != "" {
		if _, err := parseFailOn(p.FailOn); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	if p.Kind != "" {
		if _, err := parseKind(p.Kind); err != nil {
			return fmt.Errorf("profile %q: %w", name, err)
		}
	}
	return nil
}

// secretParam matches the connection parameters that hold a secret
// (password, sslpassword).
var secretParam = regexp.MustCompile(`(?i)^(ssl)?password$`)

// secretKeyword matches such a parameter of a key/value connection string, with
// its value: quoted, with backslash escapes, or up to the next space.
var secretKeyword = regexp.MustCompile(`(?i)(password\s*=\s*)('(?:[^'\\]|\\.)*'?|(?:\\.|[^\s\\])+)`)

// maskDSN removes passwords from URL and key/value DSNs before printing a
// profile. env:NAME references are returned as-is and never resolved.
func maskDSN(value string) string {
	if value == "" {
		return "-"
	}
	if strings.HasPrefix(value, "env:") {
		return value
	}
	if !strings.Contains(value, "://") {
		return secretKeyword.ReplaceAllString(value, "${1}***")
	}
	u, err := url.Parse(value)
	if err != nil {
		// The password cannot be told apart from the rest, so show nothing.
		return "*** (not a valid URL)"
	}
	if _, hasPassword := u.User.Password(); hasPassword {
		u.User = url.UserPassword(u.User.Username(), "***")
	}
	// Split by hand: url.ParseQuery drops malformed pairs and reorders keys.
	params := strings.Split(u.RawQuery, "&")
	for i, param := range params {
		key, _, _ := strings.Cut(param, "=")
		if name, err := url.QueryUnescape(key); err != nil || secretParam.MatchString(name) {
			params[i] = key + "=***"
		}
	}
	u.RawQuery = strings.Join(params, "&")
	return strings.ReplaceAll(u.String(), "%2A%2A%2A", "***")
}

// valueOrDash renders empty profile fields compactly in config show.
func valueOrDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

// joinOrDash renders lists compactly in config show.
func joinOrDash(values []string) string {
	if len(values) == 0 {
		return "-"
	}
	return strings.Join(values, ",")
}
