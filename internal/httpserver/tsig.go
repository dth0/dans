package httpserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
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

// tsigZoneLockName names a zone's transfer-key lock. PowerDNS decodes zone
// IDs as it decodes key IDs, so every spelling of a zone ID shares one name.
func tsigZoneLockName(zoneID string) string {
	if name, err := tsigkey.DecodeZoneID(zoneID); err == nil {
		return name
	}
	return zoneID
}

// tsigZoneNameLockName is tsigZoneLockName for a zone name, in which '=' is
// literal, so a zone shares one lock whether its name or its ID is given.
func tsigZoneNameLockName(zoneName string) string {
	if name, err := tsigkey.CanonicalZone(zoneName); err == nil {
		return name
	}
	return zoneName
}

// tsigDisplayName is the key or zone name DANS reports and pushes: the
// canonical name without its trailing dot.
func tsigDisplayName(canonical string) string { return strings.TrimSuffix(canonical, ".") }

// tsigZoneDisplayName is tsigDisplayName for zones, keeping the root zone's
// name, which is only the dot.
func tsigZoneDisplayName(canonical string) string {
	if canonical == "." {
		return canonical
	}
	return tsigDisplayName(canonical)
}

// transferZoneName returns the canonical name of a zone ID, under which its
// managed attachments are recorded, when the ID decodes to one.
func transferZoneName(zoneID string) (string, bool) {
	name, err := tsigkey.DecodeZoneID(zoneID)
	return name, err == nil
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

// A cursor is the raw URL-safe Base64 of a version octet, the filter digest,
// and the wire form of the last listed key name. Escaped key IDs can be six
// characters per name octet, so the wire form keeps every cursor within the
// API's 1,024-character limit: at most 1+12+255 octets, 358 characters.
const (
	tsigCursorVersion      = 2
	tsigCursorFilterOctets = 12
)

func tsigFilterDigest(prefix string) []byte {
	digest := sha256.Sum256([]byte("tsig-keys\x00" + strings.ToLower(prefix)))
	return digest[:tsigCursorFilterOctets]
}

// encodeTSIGCursor encodes the position after a key ID as the list reports it.
func encodeTSIGCursor(prefix, after string) (string, error) {
	name, err := tsigkey.DecodeID(after)
	if err != nil || tsigKeyID(name) != after {
		return "", fmt.Errorf("TSIG cursor: %q is not a reported key ID", after)
	}
	wire, err := tsigkey.Wire(name)
	if err != nil {
		return "", err
	}
	raw := append(append([]byte{tsigCursorVersion}, tsigFilterDigest(prefix)...), wire...)
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// decodeTSIGCursor returns the last key ID of the previous page, in the
// escaped form the list reports; the cursor is bound to the name prefix it
// was issued for and must be in the one form encodeTSIGCursor produces.
func decodeTSIGCursor(value *api.Cursor, prefix string) (string, error) {
	if value == nil {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(*value)
	header := 1 + tsigCursorFilterOctets
	if err != nil || len(raw) <= header || raw[0] != tsigCursorVersion || !bytes.Equal(raw[1:header], tsigFilterDigest(prefix)) {
		return "", database.ErrInvalid
	}
	name, err := tsigkey.FromWire(raw[header:])
	if err != nil {
		return "", database.ErrInvalid
	}
	if wire, err := tsigkey.Wire(name); err != nil || !bytes.Equal(wire, raw[header:]) {
		return "", database.ErrInvalid
	}
	return tsigKeyID(name), nil
}
