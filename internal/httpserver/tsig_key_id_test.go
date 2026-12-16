package httpserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/tsigkey"
)

func TestFakePowerDNSDecodesKeyIDsLikePowerDNS(t *testing.T) {
	t.Parallel()
	fake := newFakePowerDNS(t, nil)
	fake.addKey("my_key", "hmac-sha256", "bXkta2V5")
	for _, tt := range []struct {
		id     string
		status int
	}{
		{"my=5Fkey.", http.StatusOK}, {"MY=5FKEY.", http.StatusOK}, {"my_key.", http.StatusOK}, {"my_key", http.StatusOK},
		{"my=5fkey.", http.StatusBadRequest}, {"my=5", http.StatusBadRequest}, {"my=ZZkey.", http.StatusBadRequest},
	} {
		response, err := http.Get(fake.server.URL + "/api/v1/servers/localhost/tsigkeys/" + tt.id)
		if err != nil {
			t.Fatalf("GET %s: %v", tt.id, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != tt.status {
			t.Errorf("GET %s = %d, want %d", tt.id, response.StatusCode, tt.status)
		}
	}
}

// A key name with an underscore has a PowerDNS ID that differs from the name:
// my_key is listed as my=5Fkey. while TSIG-ALLOW-AXFR stores my_key.
func TestTSIGUnderscoreKeyAddressedByListedID(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addZone("a.example.", "other")

	created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", `{"name":"my_key","description":"Underscore"}`), http.StatusCreated)
	if created.Id != "my=5Fkey." || created.Name != "my_key" {
		t.Fatalf("created = %+v, want id my=5Fkey.", created)
	}
	intents, _, _ := h.store.snapshot()
	if len(intents) != 1 || intents[0].TargetID != "primary:my_key." {
		t.Errorf("create intents = %+v, want target primary:my_key.", intents)
	}
	if row, ok := h.store.row("my_key."); !ok || row.Name != "my_key" || row.Description != "Underscore" {
		t.Errorf("description row = %+v, %t", row, ok)
	}
	if _, ok := h.store.row("my=5fkey."); ok {
		t.Error("description stored under the escaped ID")
	}
	id := created.Id

	listed := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys", ""), http.StatusOK)
	if len(listed.Items) != 1 || listed.Items[0].Id != id || listed.Items[0].Status != "described" {
		t.Errorf("listed = %+v", listed.Items)
	}
	// The web console percent-encodes the ID; the CLI may lowercase its hex.
	for _, path := range []string{"/tsig-keys/" + id, "/tsig-keys/my%3D5Fkey.", "/tsig-keys/my=5fkey."} {
		item := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodGet, path, ""), http.StatusOK)
		if item.Id != id || item.Status != "described" {
			t.Errorf("GET %s = %+v", path, item)
		}
	}

	described := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodPut, "/tsig-keys/"+id+"/description", `{"description":"Renamed"}`), http.StatusOK)
	if described.Id != id || described.Status != "described" {
		t.Errorf("described = %+v", described)
	}
	if row, _ := h.store.row("my_key."); row.Description != "Renamed" {
		t.Errorf("row after describe = %+v", row)
	}

	secret := decodeTSIGResponse[api.TSIGKeySecret](t, h.do(http.MethodPost, "/tsig-keys/"+id+"/reveal", ""), http.StatusOK)
	if secret.Id != id || secret.Secret == "" || secret.Secret != h.pdns.secretOf("my_key") {
		t.Errorf("revealed = %+v", secret)
	}
	if !slices.Contains(h.pdns.seen(), "GET /tsigkeys/my=5Fkey.") {
		t.Errorf("reveal did not request the uppercase-escaped ID: %v", h.pdns.seen())
	}

	attached := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/"+id, ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"other", "my_key"}) {
		t.Errorf("metadata after attach = %v", got)
	}
	if len(attached.Items) != 2 || attached.Items[1].Status != "resolved" || nullableValue[api.NullableString](t, attached.Items[1].KeyId) != id {
		t.Errorf("attach list = %+v", attached.Items)
	}
	writes := len(h.pdns.writes())
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/"+id, ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"other", "my_key"}) || len(h.pdns.writes()) != writes {
		t.Errorf("repeated attach wrote: metadata %v, writes %v", got, h.pdns.writes())
	}

	transfer := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if len(transfer.Items) != 2 || transfer.Items[0].Status != "unresolved" || transfer.Items[1].Status != "resolved" ||
		nullableValue[api.NullableString](t, transfer.Items[1].KeyId) != id || nullableValue[api.NullableString](t, transfer.Items[1].Description) != "Renamed" {
		t.Errorf("transfer keys = %+v", transfer.Items)
	}

	usage := decodeTSIGResponse[api.TSIGKeyUsage](t, h.do(http.MethodGet, "/tsig-keys/"+id+"/usage", ""), http.StatusOK)
	if usage.Id != id || usage.Name != "my_key" || len(usage.Zones) != 1 || usage.Zones[0].Id != "a.example." {
		t.Errorf("usage = %+v", usage)
	}
	refusal := decodeTSIGResponse[api.TSIGKeyInUse](t, h.do(http.MethodDelete, "/tsig-keys/"+id, ""), http.StatusConflict)
	if len(refusal.Zones) != 1 || refusal.Zones[0].Id != "a.example." || !h.pdns.hasKey("my_key") {
		t.Errorf("refusal = %+v, key present %t", refusal, h.pdns.hasKey("my_key"))
	}

	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/"+id, ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"other"}) {
		t.Errorf("metadata after detach = %v", got)
	}

	if response := h.do(http.MethodDelete, "/tsig-keys/"+id, ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete = %d; body=%s", response.Code, response.Body.String())
	}
	if h.pdns.hasKey("my_key") {
		t.Error("key survived deletion")
	}
	if _, ok := h.store.row("my_key."); ok {
		t.Error("description survived deletion")
	}
	if !slices.Contains(h.pdns.writes(), "DELETE /tsigkeys/my=5Fkey.") {
		t.Errorf("writes = %v", h.pdns.writes())
	}
	intents, _, _ = h.store.snapshot()
	if last := intents[len(intents)-1]; last.Action != "dans.tsig_key.delete" || last.TargetID != "primary:my_key." {
		t.Errorf("delete intent = %+v", last)
	}
}

func TestTSIGUnderscoreKeyAddressedByPlainName(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("my_key", "hmac-sha256", "bXkta2V5")
	h.store.seed("my_key.", "my_key", "Seeded", testIdentityID)
	h.pdns.addZone("a.example.", "MY_KEY")

	for _, name := range []string{"my_key", "my_key.", "MY_KEY"} {
		item := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodGet, "/tsig-keys/"+name, ""), http.StatusOK)
		if item.Id != "my=5Fkey." || item.Status != "described" {
			t.Errorf("GET %s = %+v", name, item)
		}
	}
	usage := decodeTSIGResponse[api.TSIGKeyUsage](t, h.do(http.MethodGet, "/tsig-keys/my_key/usage", ""), http.StatusOK)
	if usage.Id != "my=5Fkey." || len(usage.Zones) != 1 || usage.Zones[0].Id != "a.example." {
		t.Errorf("usage = %+v", usage)
	}
	refusal := decodeTSIGResponse[api.TSIGKeyInUse](t, h.do(http.MethodDelete, "/tsig-keys/my_key", ""), http.StatusConflict)
	if len(refusal.Zones) != 1 || refusal.Zones[0].Id != "a.example." {
		t.Errorf("refusal = %+v", refusal)
	}
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/my_key", ""), http.StatusOK)
	if response := h.do(http.MethodDelete, "/tsig-keys/my_key", ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete = %d; body=%s", response.Code, response.Body.String())
	}
	if _, ok := h.store.row("my_key."); ok || h.pdns.hasKey("my_key") {
		t.Errorf("deleted key remains: row %t, upstream %t", ok, h.pdns.hasKey("my_key"))
	}
}

func TestTSIGReferenceScanFailsClosedOnUndecodableKeyID(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	// Created through the PowerDNS-compatible route; its listed ID has a
	// malformed escape that DANS cannot map to a key name.
	h.pdns.addKeyListedAs("odd", "odd=G1.", "hmac-sha256", "b2Rk")
	h.pdns.addZone("a.example.", "other")

	if response := h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("usage = %d, want 503; body=%s", response.Code, response.Body.String())
	}
	if response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("delete = %d, want 503; body=%s", response.Code, response.Body.String())
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || !h.pdns.hasKey("xfr-key") {
		t.Errorf("delete proceeded after an undecodable key: writes %v intents %v", writes, intents)
	}
	if response := h.do(http.MethodGet, "/tsig-keys", ""); response.Code < 500 {
		t.Errorf("list = %d, want an upstream error", response.Code)
	}
}

func TestContractAcceptsLongestEscapedTSIGKeyID(t *testing.T) {
	t.Parallel()
	label := func(n int) string { return strings.Repeat("_", n) }
	name := label(63) + "." + label(63) + "." + label(63) + "." + label(61) + "."
	if _, err := tsigkey.Canonical(name); err != nil {
		t.Fatalf("Canonical(%q): %v", name, err)
	}
	id := tsigkey.EncodeID(name)
	middleware := newTestContract(t)
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	const base = "/api/v1/dans/servers/localhost"
	for _, tt := range []struct{ client, segment string }{
		{"CLI", url.PathEscape(id)},
		{"web", strings.ReplaceAll(id, "=", "%3D")},
	} {
		for _, path := range []string{
			base + "/tsig-keys/" + tt.segment,
			base + "/tsig-keys/" + tt.segment + "/usage",
			base + "/zones/example.com./transfer-keys/" + tt.segment,
		} {
			method := http.MethodGet
			if strings.Contains(path, "/transfer-keys/") {
				method = http.MethodDelete
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
			if recorder.Code != http.StatusNoContent {
				t.Errorf("%s %s %s (%d bytes) = %d %s, want routed", tt.client, method, path[len(base):len(base)+20], len(tt.segment), recorder.Code, recorder.Body.String())
			}
		}
	}
}
