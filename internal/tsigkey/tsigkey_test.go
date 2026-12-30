package tsigkey

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestDecodeID(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ input, want string }{
		{"xfr-key", "xfr-key."},
		{"xfr-key.", "xfr-key."},
		{"Mixed.Case", "mixed.case."},
		{"MIXED.CASE.", "mixed.case."},
		{"my_key", "my_key."},
		{"my_key.", "my_key."},
		{"MY_KEY", "my_key."},
		{"my=5Fkey.", "my_key."},
		{"my=5fkey.", "my_key."},
		{"MY=5FKEY", "my_key."},
		{"ghost=5C032key.", `ghost\032key.`},
		{`Ghost\032Key`, `ghost\032key.`},
		{"Ghost Key", `ghost\032key.`},
		{"a=2Eb.", "a.b."},
		{`a\.b.`, `a\046b.`},
		{"=2A.example.", "*.example."},
		{"", ""}, {".", ""}, {"=2E", ""}, {"a..b", ""}, {".a", ""}, {"line\nbreak", ""}, {"nul=00byte", ""},
		{"nul=5C000byte", "nul\\000byte."},
		{"my=5", ""}, {"my=", ""}, {"my=ZZkey.", ""}, {"my=G1.", ""}, {`dangling\`, ""}, {`big\256`, ""},
		{"=0A", ""},
		{strings.Repeat("a", 64), ""},
		{strings.Repeat("=61", 63), strings.Repeat("a", 63) + "."},
		{strings.Repeat(strings.Repeat("a", 63)+".", 4), ""},
	} {
		got, err := DecodeID(tt.input)
		if tt.want == "" {
			if !errors.Is(err, ErrInvalid) {
				t.Errorf("DecodeID(%q) = %q, %v; want ErrInvalid", tt.input, got, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("DecodeID(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
		}
	}
}

func TestEncodeID(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, want string }{
		{"xfr-key.", "xfr-key."},
		{"my_key.", "my=5Fkey."},
		{"my_key", "my=5Fkey."},
		{"mixed.case.", "mixed.case."},
		{`ghost\032key.`, "ghost=5C032key."},
		{"*.example.", "=2A.example."},
		{"a=b.", "a=3Db."},
		{"a+b/c.", "a=2Bb=2Fc."},
		{".", "=2E"},
	} {
		if got := EncodeID(tt.name); got != tt.want {
			t.Errorf("EncodeID(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestEncodedIDsDecodeToTheirName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"xfr-key.", "my_key.", "a.b_c.", `ghost\032key.`, `a\046b.`, "a=b.", "*.example.", "x~y!z."} {
		canonical, err := Canonical(name)
		if err != nil {
			t.Fatalf("Canonical(%q): %v", name, err)
		}
		id := EncodeID(canonical)
		if strings.ContainsFunc(id, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '=')
		}) {
			t.Errorf("EncodeID(%q) = %q is not URL-safe", canonical, id)
		}
		if decoded, err := DecodeID(id); err != nil || decoded != canonical {
			t.Errorf("DecodeID(EncodeID(%q)) = %q, %v", canonical, decoded, err)
		}
	}
}

func TestWireForm(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		wire []byte
	}{
		{"xfr-key", []byte("\x07xfr-key\x00")},
		{"My_Key.Example.", []byte("\x06my_key\x07example\x00")},
		{`a\046b`, []byte("\x03a.b\x00")},
		{`ghost\032key`, []byte("\x09ghost key\x00")},
	} {
		wire, err := Wire(tt.name)
		if err != nil || !bytes.Equal(wire, tt.wire) {
			t.Errorf("Wire(%q) = %q, %v; want %q", tt.name, wire, err, tt.wire)
		}
		canonical, _ := Canonical(tt.name)
		if got, err := FromWire(tt.wire); err != nil || got != canonical {
			t.Errorf("FromWire(%q) = %q, %v; want %q", tt.wire, got, err, canonical)
		}
	}
	longest := strings.Repeat(strings.Repeat("\xff", 63)+".", 3) + strings.Repeat("\xff", 61)
	if wire, err := Wire(longest); err != nil || len(wire) != 255 {
		t.Errorf("Wire(longest) = %d octets, %v; want 255", len(wire), err)
	}
	for _, wire := range [][]byte{
		nil, {0}, []byte("\x01a"), []byte("\x01a\x00\x00"), []byte("\x02a\x00"),
		append([]byte{64}, append(bytes.Repeat([]byte("a"), 64), 0)...),
		append(bytes.Repeat(append([]byte{63}, bytes.Repeat([]byte("a"), 63)...), 4), 0),
	} {
		if got, err := FromWire(wire); !errors.Is(err, ErrInvalid) {
			t.Errorf("FromWire(%q) = %q, %v; want ErrInvalid", wire, got, err)
		}
	}
}

func FuzzWireRoundTrip(f *testing.F) {
	for _, seed := range []string{"xfr-key", "My_Key.", `a\046b`, `x\255y`, "a=b", strings.Repeat("_", 63) + "." + strings.Repeat("_", 61)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		canonical, err := Canonical(name)
		if err != nil {
			if _, wireErr := Wire(name); wireErr == nil {
				t.Fatalf("Wire accepted %q, which Canonical rejects", name)
			}
			return
		}
		wire, err := Wire(name)
		if err != nil || len(wire) > 255 {
			t.Fatalf("Wire(%q) = %d octets, %v", name, len(wire), err)
		}
		decoded, err := FromWire(wire)
		if err != nil || decoded != canonical {
			t.Fatalf("FromWire(Wire(%q)) = %q, %v; want %q", name, decoded, err, canonical)
		}
		if again, err := Wire(decoded); err != nil || !bytes.Equal(again, wire) {
			t.Fatalf("Wire(%q) = %q, %v; want %q", decoded, again, err, wire)
		}
		if fromID, err := DecodeID(EncodeID(canonical)); err != nil || fromID != canonical {
			t.Fatalf("DecodeID(EncodeID(%q)) = %q, %v", canonical, fromID, err)
		}
	})
}

func TestCanonicalTreatsEqualsSignLiterally(t *testing.T) {
	t.Parallel()

	if got, err := Canonical("my=5Fkey"); err != nil || got != "my=5fkey." {
		t.Errorf("Canonical(my=5Fkey) = %q, %v; want the literal name", got, err)
	}
}

func TestZoneNamesAndIDsIncludeTheRootZone(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct{ name, want string }{
		{".", "."}, {"Example.Org", "example.org."}, {"my=5Fzone.example.", "my=5fzone.example."},
	} {
		if got, err := CanonicalZone(tt.name); err != nil || got != tt.want {
			t.Errorf("CanonicalZone(%q) = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
	for _, tt := range []struct{ id, want string }{
		{"=2E", "."}, {"=2e", "."}, {".", "."}, {"my=5Fzone.example.", "my_zone.example."}, {"my=3D5fzone.example.", "my=5fzone.example."},
	} {
		if got, err := DecodeZoneID(tt.id); err != nil || got != tt.want {
			t.Errorf("DecodeZoneID(%q) = %q, %v; want %q", tt.id, got, err, tt.want)
		}
	}
	for _, invalid := range []string{"", ".."} {
		if got, err := CanonicalZone(invalid); err == nil {
			t.Errorf("CanonicalZone(%q) = %q, want an error", invalid, got)
		}
	}
	if got, err := CanonicalZone("=2E."); err != nil || got != "=2e." {
		t.Errorf("CanonicalZone(=2E.) = %q, %v; want the literal name", got, err)
	}
	for _, invalid := range []string{"", "..", "=2E."} {
		if got, err := DecodeZoneID(invalid); err == nil {
			t.Errorf("DecodeZoneID(%q) = %q, want an error", invalid, got)
		}
	}
	if fromID, err := DecodeZoneID(EncodeID(".")); err != nil || fromID != "." {
		t.Errorf("DecodeZoneID(EncodeID(.)) = %q, %v", fromID, err)
	}
}
