package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/VictorNagibator/pg_integrity_checksums/cli/internal/baseline"
)

func writeFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSigningKeySources(t *testing.T) {
	flagFile := writeFile(t, "flag", "key-from-the-flag\r\n")
	profileFile := writeFile(t, "profile", "key-from-the-profile\n")

	check := func(want, file string, given bool, profile string) {
		t.Helper()
		key, err := signingKey(file, given, profile)
		if err != nil || string(key) != want {
			t.Fatalf("got %q, %v; want %q", key, err, want)
		}
	}
	if key, err := signingKey("", false, ""); key != nil || err != nil {
		t.Fatalf("no key: %q, %v", key, err)
	}
	check("key-from-the-profile", "", false, profileFile)
	t.Setenv(keyEnv, "key-from-the-environment")
	check("key-from-the-environment", "", false, profileFile)
	check("key-from-the-flag", flagFile, true, profileFile)

	for _, bad := range []string{"", "short"} {
		t.Setenv(keyEnv, bad)
		if _, err := signingKey("", false, profileFile); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if _, err := signingKey("", true, ""); err == nil {
		t.Error("an empty --key-file was accepted")
	}
	if _, err := signingKey(flagFile+".missing", true, ""); err == nil {
		t.Error("a missing key file was accepted")
	}
}

func TestSignedBaselineCommands(t *testing.T) {
	const key = "0123456789abcdef"
	keyFile := writeFile(t, "key", key)
	otherKey := writeFile(t, "other", "fedcba9876543210")
	dir := t.TempDir()
	signed, plain := filepath.Join(dir, "signed.json"), filepath.Join(dir, "plain.json")
	b := baseline.New("test", baseline.KindLogical, "2.1.0", 160009, "app", baseline.NewScope(), nil)
	if err := baseline.Save(plain, b, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := baseline.SaveSigned(signed, b, io.Discard, []byte(key)); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		args           string
		code           int
		stdout, stderr string
	}{
		{"show --key-file " + keyFile + " " + signed, 0, "signature: valid", ""},
		{"show " + signed, 0, "signature: not checked", "is not checked"},
		{"show --key-file=" + otherKey + " " + signed, 3, "", "does not match"},
		{"show --key-file " + keyFile + " " + plain, 3, "", "not signed"},
		{"diff --key-file " + keyFile + " " + signed + " " + signed, 0, "", ""},
		{"diff --key-file " + keyFile + " " + signed + " " + plain, 3, "", "not signed"},
		{"verify --key-file " + keyFile + " --db host=/nonexistent --baseline " + plain, 3, "", "not signed"},
		{"update --yes --key-file " + keyFile + " --db host=/nonexistent --baseline " + plain, 3, "", "not signed"},
		{"update --yes --db host=/nonexistent --baseline " + signed, 2, "", "update needs its key"},
	} {
		code, out, errOut := runCLI(strings.Fields(test.args)...)
		if code != test.code || !strings.Contains(out, test.stdout) || !strings.Contains(errOut, test.stderr) {
			t.Errorf("%s: code=%d\n%s%s", test.args, code, out, errOut)
		}
	}
}
