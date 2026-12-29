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
	capture := func(name string, code int, body []byte, status int) {
		t.Helper()
		if code != status {
			t.Fatalf("%s: status %d want %d body %s", name, code, status, body)
		}
		var compact bytes.Buffer
		if len(body) != 0 {
			if err := json.Compact(&compact, body); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		value := compact.String()
		if name == "create" {
			value = strings.Replace(value, h.pdns.secretOf("xfr-key"), "BASE64_SECRET", 1)
		}
		examples[name] = value
	}
	do := func(name, method, path, body string, status int) {
		t.Helper()
		response := h.do(method, path, body)
		capture(name, response.Code, response.Body.Bytes(), status)
	}
	do("create", http.MethodPost, "/tsig-keys", `{"name":"xfr-key","description":"Secondary transfers"}`, http.StatusCreated)
	h.store.set(func(store *tsigStoreStub) {
		fixed := tsigTime(time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC))
		for name, row := range store.keys {
			row.CreatedAt, row.UpdatedAt = fixed, fixed
			store.keys[name] = row
		}
	})
	do("attach", http.MethodPut, "/zones/a.example./transfer-keys/XFR-KEY", "", http.StatusOK)
	do("attach-unmanaged", http.MethodPut, "/zones/a.example./transfer-keys/legacy-key", "", http.StatusConflict)
	do("list", http.MethodGet, "/tsig-keys?limit=2", "", http.StatusOK)
	h.pdns.removeKey("xfr-key")
	do("drift", http.MethodGet, "/tsig-keys/drift", "", http.StatusOK)
	do("resync", http.MethodPost, "/tsig-keys/resync", "", http.StatusOK)
	do("delete", http.MethodDelete, "/tsig-keys/xfr-key.", "", http.StatusOK)
	response := h.switchMode("/disable")
	capture("disable", response.Code, nil, http.StatusOK)
	delete(examples, "disable")
	do("mode-off", http.MethodGet, "/tsig-keys", "", http.StatusConflict)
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
