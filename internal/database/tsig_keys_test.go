package database

import (
	"strings"
	"testing"
)

func TestValidTSIGKeyDescription(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		value string
		want  bool
	}{
		{"plain", "site A secondary", true},
		{"control and line breaks", "line one\r\nline\ttwo\x01", true},
		{"multibyte at limit", strings.Repeat("é", 1024), true},
		{"empty", "", false},
		{"over limit", strings.Repeat("a", 1025), false},
		{"invalid UTF-8", "a\xffb", false},
		{"NUL inside", "a\x00b", false},
		{"only NUL", "\x00", false},
	} {
		if got := ValidTSIGKeyDescription(tt.value); got != tt.want {
			t.Errorf("%s: ValidTSIGKeyDescription(%q) = %t, want %t", tt.name, tt.value, got, tt.want)
		}
	}
}
