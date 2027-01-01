package axfr

import (
	"errors"
	"net/netip"
	"slices"
)

const AutoNS = "AUTO-NS"

func Canonical(value string) (string, bool) {
	if a, err := netip.ParseAddr(value); err == nil && a.Zone() == "" {
		return a.String(), true
	}
	p, err := netip.ParsePrefix(value)
	if err != nil || p != p.Masked() {
		return "", false
	}
	if p.IsSingleIP() {
		return p.Addr().String(), true
	}
	return p.String(), true
}

func Normalize(values []string, autoNS bool) ([]string, error) {
	if len(values) == 0 && !autoNS {
		return nil, errors.New("provide at least one address, network or AUTO-NS")
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		source, ok := Canonical(value)
		if !ok {
			return nil, errors.New("expected an IP address or CIDR network without host bits")
		}
		out = append(out, source)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
