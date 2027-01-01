package httpserver

import (
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ncode/dans/internal/database"
)

func TestAXFRContributions(t *testing.T) {
	a := database.AXFRSourceGroup{ID: testIdentityID, Name: "a", AutoNS: true, Sources: []string{"192.0.2.10"}}
	b := database.AXFRSourceGroup{ID: otherIdentityID, Name: "b", AutoNS: true, Sources: []string{"2001:db8::/48"}}
	existing := []string{"192.0.2.10/32", "opaque", "opaque"}
	state := axfrState{Zone: "test.", Live: existing, Groups: []database.AXFRSourceGroup{a, b}}
	p := state.plan()
	if !slices.Equal(p.values, []string{"192.0.2.10/32", "opaque", "opaque", "2001:db8::/48", "AUTO-NS"}) || len(p.owned) != 2 || !p.view.Sources[0].Unmanaged || !slices.Equal(p.view.Sources[4].Groups, []string{"a", "b"}) {
		t.Fatalf("contributions: %+v", p)
	}
	state.Live = p.values
	for key, v := range p.owned {
		state.Owned = append(state.Owned, database.AXFROwnedSource{Source: key, RawValue: v})
	}
	state.Groups = []database.AXFRSourceGroup{b}
	if diff := state.plan(); !slices.Equal(diff.values, p.values) || len(diff.delta.Add)+len(diff.delta.Remove) != 0 {
		t.Fatalf("shared contribution: %+v", diff)
	}
	state.Groups = nil
	if diff := state.plan(); !slices.Equal(diff.values, existing) || len(diff.delta.Remove) != 2 {
		t.Fatalf("last detach: %+v", diff)
	}
	state.Live = []string{"AUTO-NS", "AUTO-NS", "192.0.2.10"}
	if diff := state.plan(); !slices.Equal(diff.values, []string{"AUTO-NS", "192.0.2.10"}) || !diff.view.Sources[1].Unmanaged {
		t.Fatalf("duplicate ownership: %+v", diff)
	}
	state.Groups = []database.AXFRSourceGroup{a}
	state.Owned = nil
	if diff := state.plan(); len(diff.owned) != 0 || len(diff.delta.Add) != 0 {
		t.Fatalf("unmanaged overlap: %+v", diff)
	}
}

func TestAXFRMalformedMetadata(t *testing.T) {
	f := newFakePowerDNS(t, nil)
	f.addZone("test.")
	client, err := upstream.New(upstream.TransportConfig{URL: f.server.URL, Timeout: time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{}`, `{"kind":"ALLOW-AXFR-FROM","metadata":null}`, `{"kind":"ALLOW-AXFR-FROM","metadata":[null]}`, `{"kind":"TSIG-ALLOW-AXFR","metadata":[]}`} {
		f.set(func(f *fakePowerDNS) { f.rawMetadata["test."] = raw })
		if _, err := readTransferMetadata(t.Context(), client, "test.", axfrMetadataKind); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

func TestAXFRCommitUncertain(t *testing.T) {
	body, status := axfrError(database.ErrCommitUncertain)
	if status != 504 || !strings.Contains(body.Error, "unknown") {
		t.Fatalf("commit uncertainty: %v %v", status, body)
	}
}
