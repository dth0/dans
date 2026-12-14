package tsigkey

import (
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

func TestCanonicalTreatsEqualsSignLiterally(t *testing.T) {
	t.Parallel()

	if got, err := Canonical("my=5Fkey"); err != nil || got != "my=5fkey." {
		t.Errorf("Canonical(my=5Fkey) = %q, %v; want the literal name", got, err)
	}
}
