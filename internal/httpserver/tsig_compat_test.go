package httpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/contract"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

func TestPowerDNSTSIGAndMetadataRoutesKeepClassificationAndValidation(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	const base = "/api/v1/servers/localhost"
	tests := []struct {
		method, path, body, operation string
	}{
		{http.MethodGet, base + "/tsigkeys", "", "listTSIGKeys"},
		{http.MethodPost, base + "/tsigkeys", `{"name":"legacy","algorithm":"hmac-md5","key":"bGVnYWN5"}`, "createTSIGKey"},
		{http.MethodGet, base + "/tsigkeys/legacy.", "", "getTSIGKey"},
		{http.MethodPut, base + "/tsigkeys/legacy.", `{"algorithm":"hmac-sha1"}`, "putTSIGKey"},
		{http.MethodDelete, base + "/tsigkeys/legacy.", "", "deleteTSIGKey"},
		{http.MethodGet, base + "/zones/a.example./metadata", "", "listMetadata"},
		{http.MethodPost, base + "/zones/a.example./metadata", `{"kind":"TSIG-ALLOW-AXFR","metadata":["legacy"]}`, "createMetadata"},
		{http.MethodGet, base + "/zones/a.example./metadata/TSIG-ALLOW-AXFR", "", "getMetadata"},
		{http.MethodPut, base + "/zones/a.example./metadata/TSIG-ALLOW-AXFR", `{"metadata":["legacy","Unknown-Value"]}`, "modifyMetadata"},
		{http.MethodDelete, base + "/zones/a.example./metadata/TSIG-ALLOW-AXFR", "", "deleteMetadata"},
	}
	for _, tt := range tests {
		t.Run(tt.operation, func(t *testing.T) {
			t.Parallel()
			var forwarded string
			handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				information, _ := RouteInfoFromContext(request.Context())
				if information.OperationID != tt.operation || information.AccessClass != contract.AccessOperatorOnly {
					t.Errorf("route = %+v, want %s operator-only", information, tt.operation)
				}
				body, _ := io.ReadAll(request.Body)
				forwarded = string(body)
				w.WriteHeader(http.StatusNoContent)
			}))
			var body io.Reader
			if tt.body != "" {
				body = strings.NewReader(tt.body)
			}
			request := httptest.NewRequest(tt.method, tt.path, body)
			if tt.body != "" {
				request.Header.Set("Content-Type", "application/json")
			}
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			// The DANS algorithm allowlist and key-name rules do not apply here.
			if recorder.Code != http.StatusNoContent || forwarded != tt.body {
				t.Fatalf("status = %d body=%q forwarded=%q, want the unchanged request routed", recorder.Code, recorder.Body.String(), forwarded)
			}
		})
	}
}

func TestPowerDNSTSIGRoutesForwardWhileManagedModeIsOff(t *testing.T) {
	t.Parallel()

	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
	h.pdns.addZone("a.example.")
	client, err := upstream.New(upstream.TransportConfig{URL: h.pdns.server.URL, Timeout: time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatalf("construct upstream client: %v", err)
	}
	mutations := &recordingMutationStore{}
	proxy := &PowerDNSProxy{Upstream: client, Mutations: mutations, UpstreamID: "primary", MutationTimeout: time.Second}

	const createBody = `{"name":"legacy","algorithm":"hmac-md5","key":"bGVnYWN5"}`
	created := httptest.NewRecorder()
	proxy.CreateTSIGKey(created, operatorRequest(http.MethodPost, "/api/v1/servers/localhost/tsigkeys", []byte(createBody)), api.ServerId("localhost"))
	wantCreated := fakeJSONBody(t, map[string]string{"id": "legacy.", "name": "legacy", "algorithm": "hmac-md5", "key": "bGVnYWN5", "type": "TSIGKey"})
	if created.Code != http.StatusCreated || created.Body.String() != wantCreated {
		t.Fatalf("create = %d %q, want the raw upstream response %q", created.Code, created.Body.String(), wantCreated)
	}

	const metadataBody = `{"metadata":["LEGACY","Ghost."]}`
	modified := httptest.NewRecorder()
	proxy.ModifyMetadata(modified, operatorRequest(http.MethodPut, "/api/v1/servers/localhost/zones/a.example./metadata/TSIG-ALLOW-AXFR", []byte(metadataBody)),
		api.ServerId("localhost"), api.ZoneId("a.example."), transferKeyMetadataKind)
	wantModified := fakeJSONBody(t, map[string]any{"kind": transferKeyMetadataKind, "metadata": []string{"LEGACY", "Ghost."}, "type": "Metadata"})
	if modified.Code != http.StatusOK || modified.Body.String() != wantModified {
		t.Fatalf("modify metadata = %d %q, want %q", modified.Code, modified.Body.String(), wantModified)
	}
	if bodies := h.pdns.sentBodies(); len(bodies) != 2 || bodies[0] != createBody || bodies[1] != metadataBody {
		t.Errorf("forwarded bodies = %q, want the exact request bodies", bodies)
	}

	deleted := httptest.NewRecorder()
	proxy.DeleteTSIGKey(deleted, operatorRequest(http.MethodDelete, "/api/v1/servers/localhost/tsigkeys/legacy.", nil), api.ServerId("localhost"), "legacy.")
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("compatibility delete = %d %q", deleted.Code, deleted.Body.String())
	}

	intents, outcomes := mutations.snapshot()
	if len(intents) != 3 || len(outcomes) != 3 {
		t.Fatalf("audit writes = %d intents, %d outcomes", len(intents), len(outcomes))
	}
	if intents[0].Action != "powerdns.tsig_key.create" || intents[0].TargetKind != "powerdns_resource" ||
		intents[1].Action != "powerdns.metadata.update" || intents[1].TargetKind != "powerdns_zone" || intents[1].TargetID != "primary:a.example." ||
		intents[2].Action != "powerdns.tsig_key.delete" {
		t.Errorf("intent classification = %+v", intents)
	}
	for _, outcome := range outcomes {
		if outcome.Result != "succeeded" {
			t.Errorf("outcome = %+v", outcome)
		}
	}

	// The DANS TSIG routes stay unavailable while the mode is off.
	for _, path := range []string{"/tsig-keys", "/zones/a.example./transfer-keys"} {
		response := h.do(http.MethodGet, path, "")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "managed TSIG mode is disabled") {
			t.Errorf("GET %s = %d %s, want 409 mode disabled", path, response.Code, response.Body.String())
		}
	}
}
func fakeJSONBody(t *testing.T, value any) string {
	t.Helper()
	var buffer bytes.Buffer
	if err := json.NewEncoder(&buffer).Encode(value); err != nil {
		t.Fatal(err)
	}
	return buffer.String()
}
