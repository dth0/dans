package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/dnsname"
	"github.com/ncode/dans/internal/tsigkey"
)

// tsigAlgorithm applies the default and rejects algorithms outside the
// allowlist, including PowerDNS-supported legacy ones.
func tsigAlgorithm(value *api.TSIGKeyAlgorithm) (string, error) {
	if value == nil {
		return string(api.HmacSha256), nil
	}
	if !value.Valid() {
		return "", database.ErrInvalid
	}
	return string(*value), nil
}

// tsigKeyName resolves a route key ID, a PowerDNS key ID, or a plain key name
// to the canonical key name that identifies the key inside DANS: description
// rows, audit targets, key lookups, and TSIG-ALLOW-AXFR comparisons use it.
func tsigKeyName(value string) (string, error) {
	name, err := tsigkey.DecodeID(value)
	if err != nil {
		return "", database.ErrInvalid
	}
	return name, nil
}

// tsigKeyID is the PowerDNS-escaped ID of a canonical key name. DANS reports
// it as the key's id and uses only this form in upstream request paths.
func tsigKeyID(name string) string { return tsigkey.EncodeID(name) }

// transferValueKey returns the canonical key name a TSIG-ALLOW-AXFR value
// refers to. Values hold key names, so '=' in a value is literal. A value that
// does not parse refers to no key and is reported as unresolved.
func transferValueKey(value string) (string, bool) {
	name, err := tsigkey.Canonical(value)
	return name, err == nil
}

func transferValueIs(value, name string) bool {
	got, ok := transferValueKey(value)
	return ok && got == name
}

func zoneSortKey(name string) string {
	if parsed, err := dnsname.Parse(name); err == nil {
		return parsed.String()
	}
	return strings.ToLower(name)
}

// tsigCreateDigest covers the creation request without the secret, so the
// audit ledger cannot confirm a guessed secret.
func tsigCreateDigest(name, algorithm, description string, secretSupplied bool) []byte {
	encoded, _ := json.Marshal(struct {
		Name           string `json:"name"`
		Algorithm      string `json:"algorithm"`
		Description    string `json:"description"`
		SecretSupplied bool   `json:"secret_supplied"`
	}{name, algorithm, description, secretSupplied})
	digest := sha256.Sum256(encoded)
	return digest[:]
}

type tsigCursor struct {
	Version int    `json:"v"`
	Filter  string `json:"f"`
	After   string `json:"a"`
}

func tsigFilterDigest(prefix string) string {
	digest := sha256.Sum256([]byte("tsig-keys\x00" + strings.ToLower(prefix)))
	return base64.RawURLEncoding.EncodeToString(digest[:12])
}

func encodeTSIGCursor(prefix, after string) (string, error) {
	raw, err := json.Marshal(tsigCursor{Version: 1, Filter: tsigFilterDigest(prefix), After: after})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// decodeTSIGCursor returns the last key ID of the previous page, in the
// escaped form the list reports; the cursor is bound to the name prefix it
// was issued for.
func decodeTSIGCursor(value *api.Cursor, prefix string) (string, error) {
	if value == nil {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(*value)
	if err != nil {
		return "", database.ErrInvalid
	}
	var cursor tsigCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return "", database.ErrInvalid
	}
	canonical, err := json.Marshal(cursor)
	if err != nil || !bytes.Equal(raw, canonical) || cursor.Version != 1 || cursor.Filter != tsigFilterDigest(prefix) {
		return "", database.ErrInvalid
	}
	if name, err := tsigkey.DecodeID(cursor.After); err != nil || tsigKeyID(name) != cursor.After {
		return "", database.ErrInvalid
	}
	return cursor.After, nil
}
