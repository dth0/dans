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

func TestPowerDNSTSIGAndMetadataRoutesFeedDANSViews(t *testing.T) {
	t.Parallel()

	h := newTSIGHarness(t, time.Second)
	h.pdns.addZone("a.example.")
	client, err := upstream.New(upstream.TransportConfig{URL: h.pdns.server.URL, Timeout: time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatalf("construct upstream client: %v", err)
	}
	mutations := &recordingMutationStore{}
	proxy := &PowerDNSProxy{Upstream: client, Mutations: mutations, UpstreamID: "primary", MutationTimeout: time.Second}

	const createBody = `{"name":"legacy","algorithm":"hmac-md5","key":"bGVnYWN5LXNlY3JldA=="}`
	created := httptest.NewRecorder()
	proxy.CreateTSIGKey(created, operatorRequest(http.MethodPost, "/api/v1/servers/localhost/tsigkeys", []byte(createBody)), api.ServerId("localhost"))
	wantCreated := fakeJSONBody(t, map[string]string{"id": "legacy.", "name": "legacy", "algorithm": "hmac-md5", "key": "bGVnYWN5LXNlY3JldA==", "type": "TSIGKey"})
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

	intents, outcomes := mutations.snapshot()
	if len(intents) != 2 || len(outcomes) != 2 {
		t.Fatalf("audit writes = %d intents, %d outcomes", len(intents), len(outcomes))
	}
	if intents[0].Action != "powerdns.tsig_key.create" || intents[0].TargetKind != "powerdns_resource" ||
		intents[1].Action != "powerdns.metadata.update" || intents[1].TargetKind != "powerdns_zone" || intents[1].TargetID != "primary:a.example." {
		t.Errorf("intent classification = %+v", intents)
	}
	for _, outcome := range outcomes {
		if outcome.Result != "succeeded" {
			t.Errorf("outcome = %+v", outcome)
		}
	}

	page := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys", ""), http.StatusOK)
	if len(page.Items) != 1 || page.Items[0].Id != "legacy." || page.Items[0].Status != "undescribed" ||
		nullableValue[api.NullableString](t, page.Items[0].Algorithm) != "hmac-md5" {
		t.Fatalf("DANS key list = %+v, want the compatibility-created key as undescribed", page.Items)
	}
	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if len(list.Items) != 2 || list.Items[0].Status != "resolved" || nullableValue[api.NullableString](t, list.Items[0].KeyId) != "legacy." ||
		list.Items[1].Value != "Ghost." || list.Items[1].Status != "unresolved" {
		t.Fatalf("DANS transfer keys = %+v", list.Items)
	}
	usage := decodeTSIGResponse[api.TSIGKeyUsage](t, h.do(http.MethodGet, "/tsig-keys/legacy./usage", ""), http.StatusOK)
	if len(usage.Zones) != 1 || usage.Zones[0].Id != "a.example." {
		t.Fatalf("DANS usage = %+v", usage)
	}

	deleted := httptest.NewRecorder()
	proxy.DeleteTSIGKey(deleted, operatorRequest(http.MethodDelete, "/api/v1/servers/localhost/tsigkeys/legacy.", nil), api.ServerId("localhost"), "legacy.")
	if deleted.Code != http.StatusNoContent || deleted.Body.Len() != 0 {
		t.Fatalf("compatibility delete = %d %q", deleted.Code, deleted.Body.String())
	}
	if intents, _ := mutations.snapshot(); len(intents) != 3 || intents[2].Action != "powerdns.tsig_key.delete" {
		t.Errorf("delete intent = %+v", intents)
	}
	list = decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if len(list.Items) != 2 || list.Items[0].Value != "LEGACY" || list.Items[0].Status != "unresolved" {
		t.Fatalf("transfer keys after unguarded delete = %+v, want the stale value reported unresolved", list.Items)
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
