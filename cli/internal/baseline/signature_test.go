package baseline

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var testKey = []byte("0123456789abcdef")

func signedFile(t *testing.T) (path, text string) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "b.json")
	b := New("test", KindLogical, "2.1.0", 160009, "app", NewScope(), []Object{{
		Kind: ObjectTable, Schema: "public", Name: "a<b>", Status: StatusOK, Checksum: "42",
		Stats: &TableStats{Relfilenode: 9007199254740993, Inserted: 5},
	}})
	if err := SaveSigned(path, b, io.Discard, testKey); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return path, string(data)
}

func loadText(t *testing.T, text string, key []byte) (*Baseline, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "b.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadSigned(path, key)
}

func TestSignedRoundTrip(t *testing.T) {
	path, text := signedFile(t)
	b, err := LoadSigned(path, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if b.Signature == "" || b.Objects[0].Stats.Relfilenode != 9007199254740993 {
		t.Fatalf("loaded %+v", b)
	}
	if _, err := Load(path); err != nil {
		t.Fatalf("without a key: %v", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(text)); err != nil {
		t.Fatal(err)
	}
	if _, err := loadText(t, compact.String(), testKey); err != nil {
		t.Fatalf("reformatted: %v", err)
	}
	// Saving without a key must not keep a signature that is no longer valid.
	if err := Save(path, b, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSigned(path, testKey); !errors.Is(err, ErrNotSigned) {
		t.Fatalf("unsigned: %v", err)
	}
}

func TestSignatureRejectsChanges(t *testing.T) {
	path, text := signedFile(t)
	if _, err := LoadSigned(path, []byte("another key 0123")); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("another key: %v", err)
	}
	for name, change := range map[string][2]string{
		"checksum":      {`"checksum": "42"`, `"checksum": "43"`},
		"stats":         {`"inserted": 5`, `"inserted": 6`},
		"large integer": {"9007199254740993", "9007199254740992"},
		"scope":         {`"exclude_tables": []`, `"exclude_tables": ["public.a"]`},
		"unknown field": {`"kind": "logical"`, `"kind": "logical", "x": 1`},
		"field case":    {`"kind": "logical"`, `"kind": "logical", "Objects": []`},
	} {
		changed := strings.Replace(text, change[0], change[1], 1)
		if changed == text {
			t.Fatalf("%s: nothing replaced", name)
		}
		if _, err := loadText(t, changed, testKey); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// With a key given twice, what is checked must be what is used.
func TestSignatureRepeatedKey(t *testing.T) {
	_, text := signedFile(t)
	text = strings.Replace(text, "{", `{"objects": [{"reason": "x", "schema_hash": "y"}],`, 1)
	b, err := loadText(t, text, testKey)
	if err != nil {
		t.Fatal(err)
	}
	if b.Objects[0].Reason != "" || b.Objects[0].SchemaHash != "" {
		t.Fatalf("unsigned values were used: %+v", b.Objects[0])
	}
}
