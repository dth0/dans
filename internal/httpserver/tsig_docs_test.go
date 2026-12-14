package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// tsigDocumentedExamples replays the docs/api.md TSIG examples against the
// handler fixtures and returns each response as compact JSON.
func tsigDocumentedExamples(t *testing.T) map[string]string {
	t.Helper()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy-key", "hmac-sha512", "bGVnYWN5")
	h.pdns.addZone("a.example.", "Ghost-Key.")
	h.pdns.addZone("b.example.")
	examples := map[string]string{}
	record := func(name, method, path, body string, status int) {
		t.Helper()
		response := h.do(method, path, body)
		if response.Code != status {
			t.Fatalf("%s: status %d want %d body %s", name, response.Code, status, response.Body.String())
		}
		var compact bytes.Buffer
		if response.Body.Len() != 0 {
			if err := json.Compact(&compact, response.Body.Bytes()); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		value := compact.String()
		if name == "create" {
			value = strings.Replace(value, h.pdns.secretOf("xfr-key"), "BASE64_SECRET", 1)
		}
		examples[name] = value
	}
	record("create", http.MethodPost, "/tsig-keys", `{"name":"xfr-key","description":"Secondary transfers"}`, http.StatusCreated)
	record("attach", http.MethodPut, "/zones/a.example./transfer-keys/XFR-KEY", "", http.StatusOK)
	record("attach-missing", http.MethodPut, "/zones/a.example./transfer-keys/missing", "", http.StatusConflict)
	record("usage", http.MethodGet, "/tsig-keys/xfr-key./usage", "", http.StatusOK)
	record("delete-refused", http.MethodDelete, "/tsig-keys/xfr-key.", "", http.StatusConflict)
	h.store.seed("gone-key.", "gone-key", "Removed through PowerDNS", testIdentityID)
	h.store.set(func(store *tsigStoreStub) {
		for id, row := range store.rows {
			row.CreatedAt, row.UpdatedAt = tsigTime(time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)), tsigTime(time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC))
			store.rows[id] = row
		}
	})
	record("list", http.MethodGet, "/tsig-keys?limit=2", "", http.StatusOK)
	h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["b.example."] = http.StatusInternalServerError })
	record("scan-incomplete", http.MethodGet, "/tsig-keys/xfr-key./usage", "", http.StatusServiceUnavailable)
	return examples
}

func TestTSIGAPIDocumentationExamplesMatchHandler(t *testing.T) {
	t.Parallel()
	document, err := os.ReadFile("../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range tsigDocumentedExamples(t) {
		if body != "" && !strings.Contains(string(document), body) {
			t.Errorf("docs/api.md lacks the %s response:\n%s", name, body)
		}
	}
}
