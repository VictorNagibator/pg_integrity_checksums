package baseline

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// MinKeyLength is the shortest accepted signing key, in bytes.
const MinKeyLength = 16

const (
	signaturePrefix = "hmac-sha256:"
	// signatureContext keeps a signature from being valid for anything else
	// that is signed with the same key.
	signatureContext = "pg_integrity_checksums.baseline-signature/v1\n"
)

var (
	// ErrNotSigned means a key was given for a baseline without a signature.
	ErrNotSigned = errors.New("the baseline is not signed, and a signing key is set")
	// ErrBadSignature means the baseline changed or was signed with another key.
	ErrBadSignature = errors.New("the signature does not match: the baseline was changed, or signed with another key")
)

// The signature covers every field of the document, known to this version or
// not: the JSON object without "signature", with sorted keys and no
// whitespace. So it survives reformatting, and a baseline of another CLI
// version verifies although its fields differ.

func (b *Baseline) sign(key []byte) error {
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	canonical, _, err := canonicalDocument(data)
	if err != nil {
		return err
	}
	b.Signature = signaturePrefix + hex.EncodeToString(documentMAC(canonical, key))
	return nil
}

// checkSignature returns the document as it was signed. The caller must parse
// that and not data: of a repeated key, the two could take different values.
func checkSignature(data, key []byte) ([]byte, error) {
	canonical, signature, err := canonicalDocument(data)
	if err != nil {
		return nil, fmt.Errorf("parse baseline: %w", err)
	}
	if signature == "" {
		return nil, ErrNotSigned
	}
	want := signaturePrefix + hex.EncodeToString(documentMAC(canonical, key))
	if !hmac.Equal([]byte(signature), []byte(want)) {
		return nil, ErrBadSignature
	}
	return withSignature(canonical, signature)
}

func canonicalDocument(data []byte) (canonical []byte, signature string, err error) {
	doc, err := decodeDocument(data)
	if err != nil {
		return nil, "", err
	}
	if value, ok := doc["signature"]; ok {
		if signature, ok = value.(string); !ok {
			return nil, "", errors.New("signature is not a string")
		}
		delete(doc, "signature")
	}
	canonical, err = json.Marshal(doc)
	return canonical, signature, err
}

func withSignature(canonical []byte, signature string) ([]byte, error) {
	doc, err := decodeDocument(canonical)
	if err != nil {
		return nil, err
	}
	doc["signature"] = signature
	return json.Marshal(doc)
}

func decodeDocument(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	// float64 would round large integers, such as an OID or a counter.
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, errors.New("not a JSON object")
	}
	return doc, nil
}

func documentMAC(canonical, key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(signatureContext))
	mac.Write(canonical)
	return mac.Sum(nil)
}
