package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPArguments(t *testing.T) {
	t.Setenv("PGICS_CONFIG", "")
	t.Setenv("PGICS_PROFILE", "")
	t.Chdir(t.TempDir()) // no .pgics.yaml
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"mcp"}, "source and target are required"},
		{[]string{"mcp", "--source", "host=/tmp"}, "source and target are required"},
		{[]string{"mcp", "--source", "host=/tmp", "--target", "host=/tmp", "--max-rows", "0"}, "--max-rows must be >= 1"},
		{[]string{"mcp", "--source", "host=/tmp", "--target", "host=/tmp", "--workers", "-1"}, "--workers"},
		{[]string{"mcp", "extra"}, "unexpected argument"},
		{[]string{"mcp", "--profile", "x"}, `profile "x" requested but no config file was found`},
	} {
		code, out, errOut := runCLI(tc.args...)
		if code != 2 || out != "" || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: code=%d out=%q err=%q, want %q", tc.args, code, out, errOut, tc.want)
		}
	}

	// A profile without target, and one whose target names an unset variable.
	cfg := filepath.Join(t.TempDir(), "pgics.yaml")
	if err := os.WriteFile(cfg, []byte("profiles:\n  a:\n    source: host=/tmp\n  b:\n    source: host=/tmp\n    target: env:PGICS_TEST_UNSET_TARGET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_TEST_UNSET_TARGET", "")
	for _, profile := range []string{"a", "b"} {
		code, _, errOut := runCLI("mcp", "--config", cfg, "--profile", profile)
		if code != 2 || !strings.Contains(errOut, "source and target are required") {
			t.Errorf("profile %s: code=%d err=%q", profile, code, errOut)
		}
	}

	if code, out, _ := runCLI("help"); code != 0 || !strings.Contains(out, "pg_integrity_checksums mcp ") {
		t.Errorf("help does not list mcp: %s", out)
	}
	if code, out, _ := runCLI("completion", "bash"); code != 0 || !strings.Contains(out, " mcp ") || !strings.Contains(out, "--show-keys") {
		t.Errorf("bash completion does not know mcp: %s", out)
	}
}

func TestCompareProfileArguments(t *testing.T) {
	t.Setenv("PGICS_CONFIG", "")
	t.Setenv("PGICS_PROFILE", "")
	t.Chdir(t.TempDir())
	cfg := filepath.Join(t.TempDir(), "pgics.yaml")
	if err := os.WriteFile(cfg, []byte("profiles:\n  a:\n    source: host=/tmp\n  bad:\n    source: host=/tmp\n    target: host=/tmp\n    timeout: soon\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"compare"}, "source and target are required"},
		{[]string{"compare", "--config", cfg, "--profile", "a"}, "source and target are required"},
		{[]string{"compare", "--config", cfg, "--profile", "bad"}, "invalid profile duration"},
		{[]string{"compare", "--profile", "x"}, `profile "x" requested but no config file was found`},
	} {
		if code, _, errOut := runCLI(tc.args...); code != 2 || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: code=%d err=%q, want %q", tc.args, code, errOut, tc.want)
		}
	}
}
