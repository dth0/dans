package httpserver

import (
	"bytes"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/tsigkey"
)

func TestTSIGAlgorithmAllowlist(t *testing.T) {
	t.Parallel()

	if got, err := tsigAlgorithm(nil); err != nil || got != "hmac-sha256" {
		t.Errorf("default algorithm = %q, %v", got, err)
	}
	for _, tt := range []struct {
		value string
		ok    bool
	}{
		{"hmac-sha256", true}, {"hmac-sha384", true}, {"hmac-sha512", true},
		{"hmac-md5", false}, {"hmac-sha1", false}, {"hmac-sha224", false}, {"gss-tsig", false}, {"HMAC-SHA256", false}, {"", false},
	} {
		value := api.TSIGKeyAlgorithm(tt.value)
		got, err := tsigAlgorithm(&value)
		if tt.ok && (err != nil || got != tt.value) {
			t.Errorf("tsigAlgorithm(%q) = %q, %v", tt.value, got, err)
		}
		if !tt.ok && !errors.Is(err, database.ErrInvalid) {
			t.Errorf("tsigAlgorithm(%q) error = %v, want ErrInvalid", tt.value, err)
		}
	}
}

func TestTSIGKeyNameAcceptsEveryRouteForm(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ input, want string }{
		{"xfr-key", "xfr-key."},
		{"MIXED.CASE.", "mixed.case."},
		{"my_key", "my_key."},
		{"my_key.", "my_key."},
		{"my=5Fkey.", "my_key."},
		{"my=5fkey.", "my_key."},
		{"", ""}, {".", ""}, {"a..b", ""}, {"line\nbreak", ""}, {"my=5", ""}, {"my=ZZkey.", ""},
	} {
		got, err := tsigKeyName(tt.input)
		if tt.want == "" {
			if !errors.Is(err, database.ErrInvalid) {
				t.Errorf("tsigKeyName(%q) = %q, %v; want ErrInvalid", tt.input, got, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("tsigKeyName(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
		}
		if id := tsigKeyID(got); id != strings.ReplaceAll(got, "_", "=5F") {
			t.Errorf("tsigKeyID(%q) = %q", got, id)
		}
	}
}
func TestValidTSIGKeyName(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		ok   bool
	}{
		{"xfr-key", true}, {"xfr_key.example", true}, {"my_key", true}, {"Mixed.Case.", true},
		{"", false}, {".", false}, {"bad key", false}, {"bücher", false}, {`a\.b`, false}, {"a..b", false}, {"a/b", false}, {"my=5Fkey", false},
		{string(bytes.Repeat([]byte("a"), 64)), false},
	} {
		if got := tsigkey.ValidName(tt.name); got != tt.ok {
			t.Errorf("tsigkey.ValidName(%q) = %t, want %t", tt.name, got, tt.ok)
		}
	}
}

func TestValidTSIGSecret(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		secret string
		ok     bool
	}{
		{"c2VjcmV0LXZhbHVl", true}, {"YQ==", true},
		{"", false}, {"not base64!", false}, {"YQ", false}, {"YQ=\n=", false},
	} {
		if got := tsigkey.ValidSecret(tt.secret); got != tt.ok {
			t.Errorf("tsigkey.ValidSecret(%q) = %t, want %t", tt.secret, got, tt.ok)
		}
	}
}

func TestTransferValuesCompareAsKeyNames(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		value, name string
		want        bool
	}{
		{"xfr-key", "xfr-key.", true},
		{"Xfr-Key.", "xfr-key.", true},
		{"Ghost Key", `ghost\032key.`, true},
		{"my_key", "my_key.", true},
		{"MY_KEY.", "my_key.", true},
		// Values hold names; an escaped ID in a value names another key.
		{"my=5Fkey.", "my_key.", false},
		{"xfr-key", "xfr-key2.", false},
		{"a.example", "example.", false},
		{"a..b", "a..b.", false},
	} {
		if got := transferValueIs(tt.value, tt.name); got != tt.want {
			t.Errorf("transferValueIs(%q, %q) = %t, want %t", tt.value, tt.name, got, tt.want)
		}
	}
}
func TestTSIGKeyTargetNamesUpstreamAndKey(t *testing.T) {
	t.Parallel()

	if got := database.TSIGKeyTarget("primary", "xfr-key."); got != "primary:xfr-key." {
		t.Errorf("target = %q", got)
	}
}

func TestTSIGCreateDigestExcludesSecret(t *testing.T) {
	t.Parallel()

	supplied := tsigCreateDigest("xfr-key", "hmac-sha256", "Secondary transfers", true)
	if len(supplied) != 32 {
		t.Fatalf("digest length = %d", len(supplied))
	}
	if again := tsigCreateDigest("xfr-key", "hmac-sha256", "Secondary transfers", true); !bytes.Equal(supplied, again) {
		t.Error("digest is not deterministic")
	}
	for _, other := range [][]byte{
		tsigCreateDigest("xfr-key", "hmac-sha256", "Secondary transfers", false),
		tsigCreateDigest("xfr-key2", "hmac-sha256", "Secondary transfers", true),
		tsigCreateDigest("xfr-key", "hmac-sha512", "Secondary transfers", true),
		tsigCreateDigest("xfr-key", "hmac-sha256", "Other", true),
	} {
		if bytes.Equal(supplied, other) {
			t.Error("digest ignores a sanitized field")
		}
	}
}

func TestTSIGCursorIsBoundToPrefix(t *testing.T) {
	t.Parallel()

	cursor, err := encodeTSIGCursor("XFR", "xfr-b.")
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if after, err := decodeTSIGCursor(&cursor, "xfr"); err != nil || after != "xfr-b." {
		t.Errorf("decode same prefix (case-insensitive) = %q, %v", after, err)
	}
	if _, err := decodeTSIGCursor(&cursor, "other"); !errors.Is(err, database.ErrInvalid) {
		t.Errorf("decode other prefix error = %v", err)
	}
	escaped, err := encodeTSIGCursor("my", "my=5Fkey.")
	if err != nil {
		t.Fatalf("encode escaped: %v", err)
	}
	if after, err := decodeTSIGCursor(&escaped, "my"); err != nil || after != "my=5Fkey." {
		t.Errorf("decode escaped ID cursor = %q, %v", after, err)
	}
	for _, after := range []string{"my=5fkey.", "my_key.", "my=ZZ.", "MY=5Fkey."} {
		if _, err := encodeTSIGCursor("my", after); err == nil {
			t.Errorf("encode cursor after unreported ID %q succeeded", after)
		}
	}
	header := append([]byte{tsigCursorVersion}, tsigFilterDigest("XFR")...)
	crafted := func(parts ...[]byte) string {
		return base64.RawURLEncoding.EncodeToString(bytes.Join(append([][]byte{header}, parts...), nil))
	}
	oldVersion := base64.RawURLEncoding.EncodeToString(append(append([]byte{1}, tsigFilterDigest("XFR")...), []byte("\x05xfr-b\x00")...))
	for _, bad := range []string{
		"", "!!", "e30", cursor + "A", cursor + "=", oldVersion,
		crafted(), crafted([]byte("\x05XFR-B\x00")), crafted([]byte("\x05xfr-b")), crafted([]byte("\x05xfr-b\x00\x00")), crafted([]byte{0}),
	} {
		if _, err := decodeTSIGCursor(&bad, "XFR"); !errors.Is(err, database.ErrInvalid) {
			t.Errorf("decode %q error = %v", bad, err)
		}
	}
	if valid := crafted([]byte("\x05xfr-b\x00")); valid != cursor {
		t.Errorf("cursor = %q, want the documented layout %q", cursor, valid)
	}
	// The longest key ID escapes every octet; its cursor stays compact.
	longest := strings.Repeat(strings.Repeat("\\255", 63)+".", 3) + strings.Repeat("\\255", 61) + "."
	longestCursor, err := encodeTSIGCursor("", tsigKeyID(longest))
	if err != nil || len(longestCursor) > 358 {
		t.Errorf("longest cursor = %d characters, %v; want at most 358", len(longestCursor), err)
	}
	if after, err := decodeTSIGCursor(nil, "x"); err != nil || after != "" {
		t.Errorf("nil cursor = %q, %v", after, err)
	}
}

// A zone's lock is the same whether the zone is named or given by its
// PowerDNS ID; '=' is literal in a name and an escape in an ID.
func TestZoneLifetimeLocksTreatNamesLiterally(t *testing.T) {
	t.Parallel()
	literal := []database.TSIGLock{database.TSIGZoneLock("primary", "my=5fzone.example.")}
	root := []database.TSIGLock{database.TSIGZoneLock("primary", ".")}
	for _, tt := range []struct {
		name, zoneName, zoneID string
		want                   []database.TSIGLock
	}{
		{"name", "My=5Fzone.example.", "", literal},
		{"ID", "", "my=3D5Fzone.example.", literal},
		{"name and ID", "my=5fzone.example.", "my=3D5fzone.example.", literal},
		{"escaped ID", "", "my=5Fzone.example.", []database.TSIGLock{database.TSIGZoneLock("primary", "my_zone.example.")}},
		{"root zone", ".", "=2E", root},
	} {
		if got := zoneLifetimeLocks("primary", tt.zoneName, tt.zoneID); !slices.Equal(got, tt.want) {
			t.Errorf("%s: zoneLifetimeLocks(%q, %q) = %v, want %v", tt.name, tt.zoneName, tt.zoneID, got, tt.want)
		}
	}
	if name, ok := transferZoneName("=2E"); !ok || name != "." {
		t.Errorf("transferZoneName(=2E) = %q, %v; want the root zone", name, ok)
	}
}
