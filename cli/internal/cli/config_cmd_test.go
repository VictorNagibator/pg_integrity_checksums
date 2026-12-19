package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestInitCreatesConfig verifies the generated profile, overwrite protection and baseline directory.
func TestInitCreatesConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", ".pgics.yaml")
	code, out, errOut := runCLI("init",
		"--output", path,
		"--profile", "prod",
		"--dsn", "postgresql://user:pass@localhost/app",
		"--baseline", "baselines/prod.json",
		"--schema", "public",
		"--schema", "app",
	)
	if code != 0 {
		t.Fatalf("init: code=%d out=%q err=%q", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{"default: prod", "dsn: postgresql://user:pass@localhost/app", "baseline: baselines/prod.json", "- public", "- app", "fail_on: any"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %q", want, text)
		}
	}

	if code, _, errOut := runCLI("init", "--output", path); code != 2 {
		t.Fatalf("overwrite without force: code=%d err=%q", code, errOut)
	}
	if code, _, errOut := runCLI("init", "--output", path, "--force", "--quiet"); code != 0 {
		t.Fatalf("force init: code=%d err=%q", code, errOut)
	}
	if info, err := os.Stat(filepath.Join(dir, "nested", "baselines")); err != nil || !info.IsDir() {
		t.Fatalf("baseline directory: %v %v", info, err)
	}
}

// TestInitStdout allows init to be used as a pipe-friendly config generator.
func TestInitStdout(t *testing.T) {
	code, out, errOut := runCLI("init", "--output", "-", "--profile", "demo", "--dsn", "env:DATABASE_URL", "--schema", "public")
	if code != 0 || !strings.Contains(out, "default: demo") || !strings.Contains(out, "dsn: env:DATABASE_URL") {
		t.Fatalf("init stdout: code=%d out=%q err=%q", code, out, errOut)
	}
}

// TestConfigValidateAndShow checks runtime validation and password masking.
func TestConfigValidateAndShow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pgics.yaml")
	text := `default: prod
profiles:
  prod:
    dsn: postgresql://user:secret@localhost/app
    baseline: baselines/prod.json
    output: baselines/prod.json
    schema: [public]
    fail_on: changed
    format: json
    workers: 2
    timeout: 5s
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI("config", "validate", "--config", path)
	if code != 0 || !strings.Contains(out, "config OK") {
		t.Fatalf("validate: code=%d out=%q err=%q", code, out, errOut)
	}

	code, out, errOut = runCLI("config", "show", "--config", path)
	if code != 0 {
		t.Fatalf("show: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"profile: prod", "workers: 2", "fail_on: changed", "***"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show missing %q: %q", want, out)
		}
	}
	if strings.Contains(out, "secret") {
		t.Fatalf("show leaked DSN password: %q", out)
	}
}

// TestConfigValidateRejectsBadValues covers missing env DSNs and unreadable configs.
func TestConfigValidateRejectsBadValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pgics.yaml")
	text := `default: prod
profiles:
  prod:
    dsn: env:PGICS_MISSING_DSN
    timeout: nope
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_MISSING_DSN", "")
	code, _, errOut := runCLI("config", "validate", "--config", path)
	if code != 2 || !strings.Contains(errOut, "environment variable") {
		t.Fatalf("bad config: code=%d err=%q", code, errOut)
	}

	if code, _, _ := runCLI("config", "validate", "--config", filepath.Join(dir, "missing.yaml")); code != 2 {
		t.Fatalf("missing config: code=%d", code)
	}
}

// TestConfigSourceTarget covers the mcp profile keys in config show and
// validate: passwords masked, empty environment variables rejected.
func TestConfigSourceTarget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pgics.yaml")
	text := `profiles:
  replica:
    source: env:PGICS_TEST_CFG_SOURCE
    target: host=replica password=hunter2 dbname=app
    show_keys: [public.orders, audit.*]
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_TEST_CFG_SOURCE", "postgresql://u:topsecret@primary/app")
	code, out, errOut := runCLI("config", "show", "--config", path)
	if code != 0 {
		t.Fatalf("show: code=%d err=%q", code, errOut)
	}
	for _, want := range []string{"source: postgresql://u:***@primary/app\n", "source_source: env:PGICS_TEST_CFG_SOURCE\n",
		"target: ", "show_keys: public.orders, audit.*\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("show missing %q: %q", want, out)
		}
	}
	if strings.Contains(out, "topsecret") || strings.Contains(out, "hunter2") || strings.Contains(out, "target_source") {
		t.Fatalf("show: %q", out)
	}
	if code, out, errOut := runCLI("config", "validate", "--config", path); code != 0 {
		t.Fatalf("validate: code=%d out=%q err=%q", code, out, errOut)
	}
	t.Setenv("PGICS_TEST_CFG_SOURCE", "")
	if code, _, errOut := runCLI("config", "validate", "--config", path); code != 2 || !strings.Contains(errOut, "PGICS_TEST_CFG_SOURCE is empty") {
		t.Fatalf("empty source: code=%d err=%q", code, errOut)
	}
}

func TestConfigRejectsUnknownKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	for _, body := range []string{
		"profiles:\n  a:\n    no_such_key: [app.secret]\n",
		"no_such_default: a\nprofiles:\n  a: {}\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, errOut := runCLI("config", "validate", "--config", path); code != 2 || !strings.Contains(errOut, "not found in type") {
			t.Errorf("%q: code=%d err=%s", body, code, errOut)
		}
	}
}

func TestConfigShowUsesProfileEnvironment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.yaml")
	body := "default: a\nprofiles:\n  a: {baseline: a.json}\n  b: {baseline: b.json}\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGICS_PROFILE", "b")
	if code, out, errOut := runCLI("config", "show", "--config", path); code != 0 || !strings.Contains(out, "profile: b\n") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errOut)
	}
	if _, out, _ := runCLI("config", "show", "--config", path, "--profile", "a"); !strings.Contains(out, "profile: a\n") {
		t.Fatalf("--profile does not override PGICS_PROFILE: %s", out)
	}
}

func TestMaskDSN(t *testing.T) {
	for in, want := range map[string]string{
		"":                                      "-",
		"env:DB":                                "env:DB",
		"host=h password=s3cret user=u":         "host=h password=*** user=u",
		"host=h password='my s3cret' user=u":    "host=h password=*** user=u",
		`host=h password='a\' s3cret' user=u`:   "host=h password=*** user=u",
		`host=h password=a\ s3cret user=u`:      "host=h password=*** user=u",
		"host=h sslpassword = s3cret":           "host=h sslpassword = ***",
		"postgresql://u:s3cret@h/db?x=1":        "postgresql://u:***@h/db?x=1",
		"postgresql://u@h/db?password=s3cret":   "postgresql://u@h/db?password=***",
		"postgresql://h/db?a=1&sslpassword=s3c": "postgresql://h/db?a=1&sslpassword=***",
		"postgresql://h/db?pass%77ord=s3cret":   "postgresql://h/db?pass%77ord=***",
		"postgresql://u@h/db":                   "postgresql://u@h/db",
		"postgresql://u:s3cret%zz@h/db":         "*** (not a valid URL)",
	} {
		if got := maskDSN(in); got != want {
			t.Errorf("maskDSN(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestInitProtectsPassword(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no file modes on Windows")
	}
	path := filepath.Join(t.TempDir(), "c.yaml")
	mode := func() os.FileMode {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if code, _, errOut := runCLI("init", "--output", path, "--quiet"); code != 0 {
		t.Fatal(errOut)
	}
	if mode()&0o400 == 0 {
		t.Fatalf("mode %o", mode())
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI("init", "--output", path, "--quiet", "--force", "--dsn", "postgresql://u:pw@h/db"); code != 0 {
		t.Fatal(errOut)
	}
	if mode() != 0o600 {
		t.Fatalf("a config with a password has mode %o", mode())
	}
}
