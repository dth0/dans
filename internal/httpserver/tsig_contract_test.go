package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"

	contractapi "github.com/ncode/dans/api/openapi"
	"github.com/ncode/dans/internal/database"
)

// Deletion and resync stop bodies, early refusals included, must match the
// response schema declared for their status in the published contract.
func TestTSIGStopResponsesMatchTheContract(t *testing.T) {
	t.Parallel()
	document, err := contractapi.Spec()
	if err != nil {
		t.Fatalf("Spec: %v", err)
	}
	router, err := gorillamux.NewRouter(document)
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	uncertain := fmt.Errorf("%w: commit TSIG change: connection lost", database.ErrCommitUncertain)
	afterFirstWrite := func(h *tsigHarness, apply func(*tsigStoreStub)) {
		h.pdns.set(func(fake *fakePowerDNS) {
			fake.afterServe = func(method, _ string) {
				if method != http.MethodGet {
					h.store.set(apply)
				}
			}
		})
	}
	deletion := func(h *tsigHarness) {
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
		h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
		h.pdns.addZone("a.example.", "xfr-key")
		h.pdns.addZone("b.example.", "xfr-key")
	}
	const deletePath, resyncPath, zoneResyncPath = "/tsig-keys/xfr-key", "/tsig-keys/resync", "/zones/a.example./transfer-keys/resync"
	for _, tt := range []struct {
		name, method, path string
		setup              func(*tsigHarness)
		status             int
		progress           bool
	}{
		{"delete mode disabled", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
		}, http.StatusConflict, false},
		{"delete lock wait ended", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.store.set(func(store *tsigStoreStub) { store.lockErr = database.ErrTSIGLockUnavailable })
		}, http.StatusServiceUnavailable, false},
		{"delete key list unreadable", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.pdns.set(func(fake *fakePowerDNS) { fake.rawKeys = `{"not":"a list"}` })
		}, http.StatusServiceUnavailable, false},
		{"resync key list unreadable", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.rawKeys = `{"not":"a list"}` })
		}, http.StatusServiceUnavailable, false},
		{"resync key read rejected", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.keyReadStatus = http.StatusInternalServerError })
		}, http.StatusServiceUnavailable, false},
		{"zone resync metadata unreadable", http.MethodPost, zoneResyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["a.example."] = http.StatusInternalServerError })
		}, http.StatusServiceUnavailable, false},
		{"delete first record uncertain", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.store.set(func(store *tsigStoreStub) { store.intentErr = uncertain })
		}, http.StatusGatewayTimeout, false},
		{"delete detach rejected", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.pdns.set(func(fake *fakePowerDNS) { fake.failWrites["b.example."] = http.StatusInternalServerError })
		}, http.StatusBadGateway, true},
		{"delete next record refused", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			afterFirstWrite(h, func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
		}, http.StatusServiceUnavailable, true},
		{"delete next record uncertain", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			afterFirstWrite(h, func(store *tsigStoreStub) { store.intentErr = uncertain })
		}, http.StatusGatewayTimeout, true},
		{"delete key deletion unknown", http.MethodDelete, deletePath, func(h *tsigHarness) {
			deletion(h)
			h.pdns.set(func(fake *fakePowerDNS) { fake.abortDelete = true })
		}, http.StatusGatewayTimeout, true},
		{"resync mode disabled", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
		}, http.StatusConflict, false},
		{"resync lock wait ended", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.store.set(func(store *tsigStoreStub) { store.lockErr = database.ErrTSIGLockUnavailable })
		}, http.StatusServiceUnavailable, false},
		{"resync first record uncertain", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.store.set(func(store *tsigStoreStub) { store.intentErr = uncertain })
		}, http.StatusGatewayTimeout, false},
		{"resync push rejected", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.writeStatus = http.StatusInternalServerError })
		}, http.StatusBadGateway, true},
		{"resync first push unknown", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.abortPut = true })
		}, http.StatusGatewayTimeout, true},
		{"resync next record refused", http.MethodPost, resyncPath, func(h *tsigHarness) {
			afterFirstWrite(h, func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
		}, http.StatusServiceUnavailable, true},
		{"resync zone gone after progress", http.MethodPost, resyncPath, func(h *tsigHarness) {
			h.store.seedAttachment("gone.example.", "in-sync")
		}, http.StatusConflict, true},
		{"zone resync mode disabled", http.MethodPost, zoneResyncPath, func(h *tsigHarness) {
			h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
		}, http.StatusConflict, false},
		{"zone resync lock wait ended", http.MethodPost, zoneResyncPath, func(h *tsigHarness) {
			h.store.set(func(store *tsigStoreStub) { store.lockErr = database.ErrTSIGLockUnavailable })
		}, http.StatusServiceUnavailable, false},
		{"zone resync push rejected", http.MethodPost, zoneResyncPath, func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) { fake.writeStatus = http.StatusInternalServerError })
		}, http.StatusBadGateway, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			if tt.path != deletePath {
				h = driftHarness(t)
			}
			tt.setup(h)
			request := operatorRequest(tt.method, tsigBase+tt.path, nil)
			response := h.send(request)
			if response.Code != tt.status {
				t.Fatalf("status = %d, want %d; body=%s", response.Code, tt.status, response.Body.String())
			}
			var body map[string]any
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode: %v; body=%s", err, response.Body.String())
			}
			_, failed := body["failed"]
			if failed != tt.progress {
				t.Errorf("progress = %t, want %t; body=%s", failed, tt.progress, response.Body.String())
			}
			if err := validateContractResponse(router, request, response); err != nil {
				t.Errorf("response does not match the contract: %s; body=%s", strings.ReplaceAll(err.Error(), "\n", " "), response.Body.String())
			}
		})
	}
	// The validator itself rejects a stop body the contract does not declare.
	for _, body := range []string{`{"error":"conflict","detached":"a.example."}`, `{"detached":[],"failed":[]}`} {
		request := operatorRequest(http.MethodDelete, tsigBase+deletePath, nil)
		response := httptest.NewRecorder()
		writeFakeJSON(response, http.StatusConflict, json.RawMessage(body))
		if err := validateContractResponse(router, request, response); err == nil {
			t.Errorf("undeclared body %s passed validation", body)
		}
	}
}

func validateContractResponse(router routers.Router, request *http.Request, response *httptest.ResponseRecorder) error {
	route, parameters, err := router.FindRoute(request)
	if err != nil {
		return err
	}
	options := &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc, IncludeResponseStatus: true, MultiError: true}
	input := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: request, PathParams: parameters, Route: route, Options: options},
		Status:                 response.Code, Header: response.Header(), Options: options,
	}
	input.SetBodyBytes(response.Body.Bytes())
	return openapi3filter.ValidateResponse(request.Context(), input)
}
