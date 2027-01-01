package axfr

import (
	"slices"
	"testing"
)

func TestNormalize(t *testing.T) {
	for _, auto := range []bool{false, true} {
		values := []string{"192.0.2.10/32", "192.0.2.10", "192.0.2.0/24", "2001:0db8::1/128", "2001:db8::1", "2001:db8::/48"}
		got, err := Normalize(values, auto)
		want := []string{"192.0.2.0/24", "192.0.2.10", "2001:db8::/48", "2001:db8::1"}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("Normalize = %v, %v", got, err)
		}
	}
	if got, err := Normalize(nil, true); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("AUTO-NS alone = %v, %v", got, err)
	}
	if _, err := Normalize(nil, false); err == nil {
		t.Fatal("accepted empty group")
	}
	for _, bad := range []string{"", "example.org", AutoNS, "192.0.2.1:53", "[::1]:53", "fe80::1%en0", "192.0.2.1/24", "2001:db8::1/64", "192.0.2.1/33", "::/129"} {
		if got, err := Normalize([]string{"192.0.2.10", bad}, true); err == nil || got != nil {
			t.Errorf("accepted %q: %v", bad, got)
		}
	}
}
