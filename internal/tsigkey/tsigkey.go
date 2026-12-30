// Package tsigkey converts between the key IDs PowerDNS uses in its TSIG key
// routes and the canonical key names DANS uses as key identity.
//
// PowerDNS derives a key ID from the key name's presentation form by
// replacing every byte other than an ASCII letter, digit, '.', or '-' with
// =XX in uppercase hex, so the key my_key has the ID my=5Fkey. TSIG-ALLOW-AXFR
// values hold key names, never IDs.
package tsigkey

import (
	"encoding/base64"
	"errors"
	"strings"
)

// ErrInvalid reports a key name or ID that does not denote a key.
var ErrInvalid = errors.New("tsig key: invalid key name or ID")

// An escaped ID is at most three bytes per name byte; anything longer cannot
// fit the 255-octet name limit.
const maxInputBytes = 3 * 4 * 255

// Canonical returns the canonical form of a key name in DNS presentation
// format: ASCII letters lowercased, dot-terminated, with every byte outside
// printable ASCII and every literal '.' or '\' inside a label written as \DDD.
// A missing trailing dot is implied. '=' has no special meaning here.
func Canonical(name string) (string, error) {
	labels, err := parse(name)
	if err != nil {
		return "", err
	}
	return format(labels), nil
}

// Wire returns the DNS wire form of a key name, length-prefixed labels and a
// final zero octet, with ASCII letters lowercased. It is at most 255 octets.
func Wire(name string) ([]byte, error) {
	labels, err := parse(name)
	if err != nil {
		return nil, err
	}
	wire := make([]byte, 0, maxWireOctets)
	for _, label := range labels {
		wire = append(wire, byte(len(label)))
		for _, c := range label {
			wire = append(wire, lower(c))
		}
	}
	return append(wire, 0), nil
}

// FromWire returns the canonical name of a DNS wire-form name. It accepts
// only a complete name of at least one label with nothing after the root.
func FromWire(wire []byte) (string, error) {
	if len(wire) > maxWireOctets {
		return "", ErrInvalid
	}
	var labels [][]byte
	for i := 0; i < len(wire); {
		length := int(wire[i])
		if length == 0 {
			if i != len(wire)-1 || len(labels) == 0 {
				return "", ErrInvalid
			}
			return format(labels), nil
		}
		if length > 63 || i+1+length > len(wire) {
			return "", ErrInvalid
		}
		labels = append(labels, wire[i+1:i+1+length])
		i += 1 + length
	}
	return "", ErrInvalid
}

const maxWireOctets = 255

// parse splits a presentation-format name into its raw label octets and
// checks the DNS label and name length limits.
func parse(name string) ([][]byte, error) {
	if name == "" || len(name) > maxInputBytes || strings.ContainsAny(name, "\x00\r\n") {
		return nil, ErrInvalid
	}
	var labels [][]byte
	label := make([]byte, 0, 63)
	wire := 1
	flush := func() error {
		if len(label) == 0 || len(label) > 63 {
			return ErrInvalid
		}
		if wire += 1 + len(label); wire > maxWireOctets {
			return ErrInvalid
		}
		labels = append(labels, label)
		label = make([]byte, 0, 63)
		return nil
	}
	for i := 0; i < len(name); i++ {
		switch c := name[i]; c {
		case '\\':
			if i+3 < len(name) && isDigit(name[i+1]) && isDigit(name[i+2]) && isDigit(name[i+3]) {
				value := int(name[i+1]-'0')*100 + int(name[i+2]-'0')*10 + int(name[i+3]-'0')
				if value > 255 {
					return nil, ErrInvalid
				}
				label = append(label, byte(value))
				i += 3
				continue
			}
			if i+1 == len(name) {
				return nil, ErrInvalid
			}
			i++
			label = append(label, name[i])
		case '.':
			if err := flush(); err != nil {
				return nil, err
			}
		default:
			label = append(label, c)
		}
	}
	if len(label) != 0 {
		if err := flush(); err != nil {
			return nil, err
		}
	}
	if len(labels) == 0 {
		return nil, ErrInvalid
	}
	return labels, nil
}

// format writes labels in canonical presentation form.
func format(labels [][]byte) string {
	var out strings.Builder
	for _, label := range labels {
		for _, c := range label {
			switch {
			case c >= 'A' && c <= 'Z':
				out.WriteByte(lower(c))
			case c >= 0x21 && c <= 0x7e && c != '.' && c != '\\':
				out.WriteByte(c)
			default:
				out.WriteByte('\\')
				out.WriteByte('0' + c/100)
				out.WriteByte('0' + c/10%10)
				out.WriteByte('0' + c%10)
			}
		}
		out.WriteByte('.')
	}
	return out.String()
}

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// DecodeID returns the canonical key name for a PowerDNS key ID, a DANS route
// ID, or a plain key name. =XX decodes to the byte XX with hex digits of
// either case, which PowerDNS itself accepts only in uppercase; every other
// byte passes through, so my_key, my_key., my=5Fkey., and my=5fkey. all
// decode to my_key.
func DecodeID(id string) (string, error) {
	if len(id) > maxInputBytes {
		return "", ErrInvalid
	}
	if !strings.Contains(id, "=") {
		return Canonical(id)
	}
	decoded := make([]byte, 0, len(id))
	for i := 0; i < len(id); i++ {
		if id[i] != '=' {
			decoded = append(decoded, id[i])
			continue
		}
		if i+2 >= len(id) {
			return "", ErrInvalid
		}
		high, highOK := hexValue(id[i+1])
		low, lowOK := hexValue(id[i+2])
		if !highOK || !lowOK {
			return "", ErrInvalid
		}
		decoded = append(decoded, high<<4|low)
		i += 2
	}
	return Canonical(string(decoded))
}

// CanonicalZone is Canonical for zone names, which include the root zone,
// written as a single dot. '=' is literal, as in key names.
func CanonicalZone(name string) (string, error) {
	if name == "." {
		return ".", nil
	}
	return Canonical(name)
}

// DecodeZoneID is DecodeID for PowerDNS zone IDs, which PowerDNS escapes as it
// escapes key IDs and which include the root zone's ID =2E.
func DecodeZoneID(id string) (string, error) {
	if id == "." || strings.EqualFold(id, "=2E") {
		return ".", nil
	}
	return DecodeID(id)
}

// EncodeID returns the PowerDNS key ID of a canonical key name, escaped as
// PowerDNS escapes it, with uppercase hex.
func EncodeID(name string) string {
	const hex = "0123456789ABCDEF"
	if name == "." {
		return "=2E"
	}
	var id strings.Builder
	id.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isDigit(c) || c == '.' || c == '-' {
			id.WriteByte(c)
			continue
		}
		id.WriteByte('=')
		id.WriteByte(hex[c>>4])
		id.WriteByte(hex[c&0x0f])
	}
	if !strings.HasSuffix(name, ".") {
		id.WriteByte('.')
	}
	return id.String()
}

// ValidName reports whether a name may be used for a new key: dot-separated
// labels of ASCII letters, digits, hyphens, and underscores that fit the DNS
// name limits. PowerDNS escapes the underscore in the key ID (my_key has the
// ID my=5Fkey.), so the ID is never assumed to equal the name.
func ValidName(value string) bool {
	trimmed := strings.TrimSuffix(value, ".")
	if trimmed == "" || len(trimmed) > 253 {
		return false
	}
	for _, label := range strings.Split(trimmed, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, c := range []byte(label) {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || isDigit(c) || c == '-' || c == '_') {
				return false
			}
		}
	}
	_, err := Canonical(value)
	return err == nil
}

// ValidSecret reports whether a supplied secret is strict standard Base64 of
// a non-empty value.
func ValidSecret(value string) bool {
	// The decoder skips CR and LF, which would otherwise reach PowerDNS verbatim.
	if strings.ContainsAny(value, "\r\n") {
		return false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	return err == nil && len(decoded) > 0
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func hexValue(c byte) (byte, bool) {
	switch {
	case isDigit(c):
		return c - '0', true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}
