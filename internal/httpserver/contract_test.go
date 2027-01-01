package httpserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	contractapi "github.com/ncode/dans/api/openapi"
	"github.com/ncode/dans/internal/contract"
	"github.com/ncode/dans/internal/ratelimit"
)

func TestContractValidationHonorsGlobalAndOperationServerURLs(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	tests := []struct {
		path          string
		wantStatus    int
		wantOperation string
		wantClass     contract.AccessClass
	}{
		{path: "/livez", wantStatus: http.StatusNoContent, wantOperation: "getLiveness", wantClass: contract.AccessAnonymous},
		{path: "/readyz", wantStatus: http.StatusNoContent, wantOperation: "getReadiness", wantClass: contract.AccessAnonymous},
		{path: "/api/docs", wantStatus: http.StatusNoContent, wantOperation: "getAPIDocument", wantClass: contract.AccessAuthenticatedRead},
		{path: "/api/v1/servers/localhost", wantStatus: http.StatusNoContent, wantOperation: "listServer", wantClass: contract.AccessOperatorOnly},
		{path: "/api/v1/livez", wantStatus: http.StatusNotFound},
		{path: "/api/v1/readyz", wantStatus: http.StatusNotFound},
		{path: "/api/v1/api/docs", wantStatus: http.StatusNotFound},
		{path: "/metrics", wantStatus: http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				information, ok := RouteInfoFromContext(request.Context())
				if !ok {
					t.Error("route information missing")
				}
				if information.OperationID != tt.wantOperation || information.AccessClass != tt.wantClass {
					t.Errorf("route = %+v", information)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, tt.path, nil))
			if recorder.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body=%q", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
		})
	}
}

func TestContractValidationRejectsMalformedAndInvalidBeforeDownstream(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	tests := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "malformed", body: `{`, wantStatus: http.StatusBadRequest},
		{name: "duplicate property", body: `{"handle":"team","handle":"other"}`, wantStatus: http.StatusBadRequest},
		{name: "unknown property", body: `{"handle":"team","unknown":true}`, wantStatus: http.StatusUnprocessableEntity},
		{name: "missing required", body: `{}`, wantStatus: http.StatusUnprocessableEntity},
		{name: "wrong type", body: `{"handle":true}`, wantStatus: http.StatusUnprocessableEntity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			handler := middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				calls.Add(1)
			}))
			request := httptest.NewRequest(http.MethodPost, "/api/v1/dans/groups", strings.NewReader(tt.body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d; body=%q", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if calls.Load() != 0 {
				t.Errorf("downstream calls = %d", calls.Load())
			}
		})
	}
}

func TestContractValidationPreservesValidatedBodyAndPathParameters(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	const body = `{"handle":"team"}`
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		gotBody, err := io.ReadAll(request.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if string(gotBody) != body {
			t.Errorf("body = %q", gotBody)
		}
		information, _ := RouteInfoFromContext(request.Context())
		if information.Template != "/api/v1/dans/groups" || len(information.PathParameters) != 0 {
			t.Errorf("route information = %+v", information)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/dans/groups", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Errorf("status = %d body=%q", recorder.Code, recorder.Body.String())
	}
}

func TestContractRoutesTransferOperationsAsOperatorOnly(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	builtin := ratelimit.BuiltinPolicy()
	const base = "/api/v1/dans/servers/localhost"
	tests := []struct {
		method, path, body, operation string
	}{
		{http.MethodGet, "/api/v1/dans/axfr-mode", "", "getAXFRMode"},
		{http.MethodPost, "/api/v1/dans/axfr-mode/enable", "", "enableAXFRMode"},
		{http.MethodPost, "/api/v1/dans/axfr-mode/disable", "", "disableAXFRMode"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/axfr-groups", "", "listAXFRGroups"},
		{http.MethodPost, "/api/v1/dans/servers/localhost/axfr-groups", `{"name":"test","auto_ns":true}`, "createAXFRGroup"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/axfr-groups/10000000-0000-4000-8000-000000000001", "", "getAXFRGroup"},
		{http.MethodPut, "/api/v1/dans/servers/localhost/axfr-groups/10000000-0000-4000-8000-000000000001", `{"definition":{"name":"test","auto_ns":true},"preview_id":"sample"}`, "updateAXFRGroup"},
		{http.MethodDelete, "/api/v1/dans/servers/localhost/axfr-groups/10000000-0000-4000-8000-000000000001", "", "deleteAXFRGroup"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/axfr-groups/10000000-0000-4000-8000-000000000001/usage", "", "getAXFRGroupUsage"},
		{http.MethodPost, "/api/v1/dans/servers/localhost/axfr-groups/10000000-0000-4000-8000-000000000001/preview", `{"name":"test","auto_ns":true}`, "previewAXFRGroup"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/axfr-groups/drift", "", "getAXFRDrift"},
		{http.MethodPost, "/api/v1/dans/servers/localhost/axfr-groups/resync", "", "resyncAXFRGroups"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources", "", "listZoneAXFRSources"},
		{http.MethodPut, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources/groups/10000000-0000-4000-8000-000000000001", "", "attachZoneAXFRGroup"},
		{http.MethodDelete, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources/groups/10000000-0000-4000-8000-000000000001", "", "detachZoneAXFRGroup"},
		{http.MethodDelete, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources/unmanaged/sample", "", "removeUnmanagedAXFRSource"},
		{http.MethodGet, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources/drift", "", "getZoneAXFRDrift"},
		{http.MethodPost, "/api/v1/dans/servers/localhost/zones/example.com./axfr-sources/resync", "", "resyncZoneAXFRSources"},
		{http.MethodGet, base + "/tsig-keys?limit=2&name_prefix=xfr", "", "listTSIGKeyDescriptions"},
		{http.MethodPost, base + "/tsig-keys", `{"name":"xfr.example","description":"site A secondary"}`, "createDescribedTSIGKey"},
		{http.MethodGet, base + "/tsig-keys/xfr.example.", "", "getDescribedTSIGKey"},
		{http.MethodDelete, base + "/tsig-keys/xfr.example.", "", "deleteDescribedTSIGKey"},
		{http.MethodPut, base + "/tsig-keys/xfr.example./description", `{"description":"site B"}`, "putTSIGKeyDescription"},
		{http.MethodPost, base + "/tsig-keys/xfr.example./reveal", "", "revealTSIGKeySecret"},
		{http.MethodPost, base + "/tsig-keys/xfr.example./rotate", `{}`, "rotateTSIGKey"},
		{http.MethodPost, base + "/tsig-keys/xfr.example./rotate", "", "rotateTSIGKey"},
		{http.MethodGet, base + "/tsig-keys/drift", "", "getTSIGKeyDrift"},
		{http.MethodPost, base + "/tsig-keys/resync", "", "resyncTSIGKeys"},
		{http.MethodGet, base + "/zones/example.com./transfer-keys/drift", "", "getZoneTransferKeyDrift"},
		{http.MethodPost, base + "/zones/example.com./transfer-keys/resync", "", "resyncZoneTransferKeys"},
		{http.MethodGet, "/api/v1/dans/tsig-mode", "", "getTSIGMode"},
		{http.MethodPost, "/api/v1/dans/tsig-mode/enable", "", "enableTSIGMode"},
		{http.MethodPost, "/api/v1/dans/tsig-mode/disable", "", "disableTSIGMode"},
		{http.MethodGet, base + "/tsig-keys/xfr.example./usage", "", "getTSIGKeyUsage"},
		{http.MethodGet, base + "/zones/example.com./transfer-keys", "", "listZoneTransferKeys"},
		{http.MethodPut, base + "/zones/example.com./transfer-keys/xfr.example.", "", "attachZoneTransferKey"},
		{http.MethodDelete, base + "/zones/example.com./transfer-keys/xfr.example.", "", "detachZoneTransferKey"},
	}
	for _, tt := range tests {
		t.Run(tt.operation, func(t *testing.T) {
			t.Parallel()
			var reached atomic.Bool
			handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				reached.Store(true)
				information, _ := RouteInfoFromContext(request.Context())
				if information.OperationID != tt.operation || information.AccessClass != contract.AccessOperatorOnly {
					t.Errorf("route = %+v, want %s operator-only", information, tt.operation)
				}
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
			if recorder.Code != http.StatusNoContent || !reached.Load() {
				t.Fatalf("status = %d body=%q, want the operation routed", recorder.Code, recorder.Body.String())
			}
			if got := builtin.OperationBucket(tt.operation); got != builtin.DefaultOperation {
				t.Errorf("OperationBucket(%s) = %+v, want built-in default %+v", tt.operation, got, builtin.DefaultOperation)
			}
			if cost := builtin.ChangeCost(tt.operation, nil); cost != 0 {
				t.Errorf("ChangeCost(%s) = %d, want 0", tt.operation, cost)
			}
		})
	}
}

func TestContractRejectsInvalidTSIGKeyCreationBeforeDownstream(t *testing.T) {
	t.Parallel()

	middleware := newTestContract(t)
	tests := map[string]string{
		"hmac-md5":            `{"name":"k","description":"d","algorithm":"hmac-md5"}`,
		"hmac-sha1":           `{"name":"k","description":"d","algorithm":"hmac-sha1"}`,
		"hmac-sha224":         `{"name":"k","description":"d","algorithm":"hmac-sha224"}`,
		"unknown algorithm":   `{"name":"k","description":"d","algorithm":"gss-tsig"}`,
		"empty description":   `{"name":"k","description":""}`,
		"long description":    `{"name":"k","description":"` + strings.Repeat("é", 1025) + `"}`,
		"missing description": `{"name":"k"}`,
		"undeclared property": `{"name":"k","description":"d","key":"c2VjcmV0"}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			handler := middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
			request := httptest.NewRequest(http.MethodPost, "/api/v1/dans/servers/localhost/tsig-keys", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			if recorder.Code != http.StatusUnprocessableEntity || calls.Load() != 0 {
				t.Errorf("status = %d calls = %d body=%q, want 422 before downstream", recorder.Code, calls.Load(), recorder.Body.String())
			}
		})
	}
}
func newTestContract(t *testing.T) Middleware {
	t.Helper()
	document, err := contractapi.Spec()
	if err != nil {
		t.Fatalf("GetSpec: %v", err)
	}
	middleware, err := NewContractValidation(document)
	if err != nil {
		t.Fatalf("NewContractValidation: %v", err)
	}
	return middleware
}
