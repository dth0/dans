package httpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

type recordingTSIGRejections struct {
	mu         sync.Mutex
	err        error
	rejections []database.TSIGWriteRejection
	actors     []database.Actor
}

func (recorder *recordingTSIGRejections) RecordTSIGWriteRejection(_ context.Context, actor database.Actor, rejection database.TSIGWriteRejection) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if recorder.err != nil {
		return recorder.err
	}
	// The store refuses longer targets without writing a record.
	if len(rejection.TargetID) > 1024 {
		return database.ErrInvalid
	}
	recorder.rejections = append(recorder.rejections, rejection)
	recorder.actors = append(recorder.actors, actor)
	return nil
}

func (recorder *recordingTSIGRejections) snapshot() []database.TSIGWriteRejection {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	return slices.Clone(recorder.rejections)
}

type gatewayHarness struct {
	pdns       *fakePowerDNS
	mutations  *recordingMutationStore
	rejections *recordingTSIGRejections
	failures   *recordingAuditFailureReporter
	proxy      *PowerDNSProxy
}

func newGatewayHarness(t *testing.T) *gatewayHarness {
	t.Helper()
	fake := newFakePowerDNS(t, nil)
	fake.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	fake.addZone("a.example.")
	client, err := upstream.New(upstream.TransportConfig{URL: fake.server.URL, Timeout: time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatalf("construct upstream client: %v", err)
	}
	harness := &gatewayHarness{pdns: fake, mutations: &recordingMutationStore{}, rejections: &recordingTSIGRejections{}, failures: &recordingAuditFailureReporter{}}
	harness.proxy = &PowerDNSProxy{
		Upstream: client, Mutations: harness.mutations, Lifecycle: &recordingZoneLifecycle{mutations: harness.mutations}, TSIGRejections: harness.rejections,
		AuditFailures: harness.failures, LifecycleFailures: harness.failures, UpstreamID: "primary", MutationTimeout: time.Second,
	}
	return harness
}

// managedRequest is an operator request whose authorization snapshot has the
// TSIG mode on.
func managedRequest(method, target, body string) *http.Request {
	request := operatorRequest(method, target, requestBody(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	actor, _ := ActorFromContext(request.Context())
	actor.TSIGManaged, actor.TSIGEpoch = true, 1
	return request.WithContext(context.WithValue(request.Context(), actorKey, actor))
}

const pdnsBase = "/api/v1/servers/localhost"

type gatewayCall struct {
	name, method, path, body string
	serve                    func(*PowerDNSProxy, http.ResponseWriter, *http.Request)
}

var localhost = api.ServerId("localhost")

func TestGatewayRejectsTSIGWritesWhileManagedModeIsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		gatewayCall
		operation, target, route string
	}{
		{gatewayCall{"create key", http.MethodPost, "/tsigkeys", `{"name":"k","algorithm":"hmac-sha256","key":"c2VjcmV0"}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) { p.CreateTSIGKey(w, r, localhost) }},
			"powerdns.tsig_key.create", "primary:" + pdnsBase + "/tsigkeys", "POST /api/v1/dans/servers/localhost/tsig-keys"},
		{gatewayCall{"update key", http.MethodPut, "/tsigkeys/xfr-key.", `{"key":"bmV3"}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutTSIGKey(w, r, localhost, "xfr-key.")
			}},
			"powerdns.tsig_key.update", "primary:" + pdnsBase + "/tsigkeys/xfr-key.", "/rotate"},
		{gatewayCall{"delete key", http.MethodDelete, "/tsigkeys/xfr-key.", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.DeleteTSIGKey(w, r, localhost, "xfr-key.")
			}},
			"powerdns.tsig_key.delete", "primary:" + pdnsBase + "/tsigkeys/xfr-key.", "DELETE /api/v1/dans/servers/localhost/tsig-keys/{tsig_key_id}"},
		{gatewayCall{"create metadata", http.MethodPost, "/zones/a.example./metadata", `{"kind":"TSIG-ALLOW-AXFR","metadata":["xfr-key"]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateMetadata(w, r, localhost, "a.example.")
			}},
			"powerdns.metadata.create", "primary:a.example.", "/transfer-keys/"},
		{gatewayCall{"create metadata with a repeated kind", http.MethodPost, "/zones/a.example./metadata", `{"kind":"tsig-allow-axfr","kind":"SOA-EDIT","metadata":["xfr-key"]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateMetadata(w, r, localhost, "a.example.")
			}},
			"powerdns.metadata.create", "primary:a.example.", "/transfer-keys/"},
		{gatewayCall{"modify metadata", http.MethodPut, "/zones/a.example./metadata/TSIG-ALLOW-AXFR", `{"metadata":["xfr-key"]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.ModifyMetadata(w, r, localhost, "a.example.", "TSIG-ALLOW-AXFR")
			}},
			"powerdns.metadata.update", "primary:a.example.", "/transfer-keys/"},
		{gatewayCall{"delete metadata", http.MethodDelete, "/zones/a.example./metadata/tsig-allow-axfr", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.DeleteMetadata(w, r, localhost, "a.example.", "tsig-allow-axfr")
			}},
			"powerdns.metadata.delete", "primary:a.example.", "DELETE /api/v1/dans/servers/localhost/zones/{zone_id}/transfer-keys/{tsig_key_id}"},
		{gatewayCall{"create zone with master keys", http.MethodPost, "/zones", `{"name":"b.example.","kind":"Master","master_tsig_key_ids":["xfr-key."]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateZone(w, r, localhost, api.CreateZoneParams{})
			}},
			"powerdns.zone.create", "primary:b.example.", "without master_tsig_key_ids"},
		{gatewayCall{"update zone master keys", http.MethodPut, "/zones/a.example.", `{"master_tsig_key_ids":["xfr-key."]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutZone(w, r, localhost, "a.example.")
			}},
			"powerdns.zone.update", "primary:a.example.", "without master_tsig_key_ids"},
		{gatewayCall{"clear zone master keys", http.MethodPut, "/zones/a.example.", `{"kind":"Master","master_tsig_key_ids":[]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutZone(w, r, localhost, "a.example.")
			}},
			"powerdns.zone.update", "primary:a.example.", "without master_tsig_key_ids"},
		{gatewayCall{"update zone with non-list master keys", http.MethodPut, "/zones/a.example.", `{"master_tsig_key_ids":null,"master_tsig_key_ids":"xfr-key."}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutZone(w, r, localhost, "a.example.")
			}},
			"powerdns.zone.update", "primary:a.example.", "without master_tsig_key_ids"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newGatewayHarness(t)
			response := httptest.NewRecorder()
			tt.serve(h.proxy, response, managedRequest(tt.method, pdnsBase+tt.path, tt.body))
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "managed TSIG mode is on") || !strings.Contains(response.Body.String(), tt.route) {
				t.Fatalf("response = %d %s, want 409 naming %q", response.Code, response.Body.String(), tt.route)
			}
			if seen := h.pdns.seen(); len(seen) != 0 {
				t.Errorf("rejected write reached PowerDNS: %v", seen)
			}
			if intents, _ := h.mutations.snapshot(); len(intents) != 0 {
				t.Errorf("rejected write recorded intents: %+v", intents)
			}
			rejections := h.rejections.snapshot()
			if len(rejections) != 1 || rejections[0].Operation != tt.operation || rejections[0].TargetID != tt.target {
				t.Errorf("rejections = %+v, want %s on %s", rejections, tt.operation, tt.target)
			}
			if body := tt.body; body != "" && strings.Contains(response.Body.String(), "c2VjcmV0") {
				t.Error("response echoes the request secret")
			}
		})
	}
}

func TestGatewayForwardsOtherTSIGTrafficWhileManagedModeIsOn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		gatewayCall
		action, upstreamRequest string
	}{
		{gatewayCall{"list keys", http.MethodGet, "/tsigkeys", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) { p.ListTSIGKeys(w, r, localhost) }}, "", "GET /tsigkeys"},
		{gatewayCall{"read key with secret", http.MethodGet, "/tsigkeys/xfr-key.", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.GetTSIGKey(w, r, localhost, "xfr-key.")
			}}, "", "GET /tsigkeys/xfr-key."},
		{gatewayCall{"read transfer metadata", http.MethodGet, "/zones/a.example./metadata/TSIG-ALLOW-AXFR", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.GetMetadata(w, r, localhost, "a.example.", "TSIG-ALLOW-AXFR")
			}}, "", "GET /zones/a.example./metadata/TSIG-ALLOW-AXFR"},
		{gatewayCall{"create AXFR-MASTER-TSIG", http.MethodPost, "/zones/a.example./metadata", `{"kind":"AXFR-MASTER-TSIG","metadata":["xfr-key"]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateMetadata(w, r, localhost, "a.example.")
			}},
			"powerdns.metadata.create", "POST /zones/a.example./metadata"},
		{gatewayCall{"modify AXFR-MASTER-TSIG", http.MethodPut, "/zones/a.example./metadata/AXFR-MASTER-TSIG", `{"metadata":["xfr-key"]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.ModifyMetadata(w, r, localhost, "a.example.", "AXFR-MASTER-TSIG")
			}}, "powerdns.metadata.update", "PUT /zones/a.example./metadata/AXFR-MASTER-TSIG"},
		{gatewayCall{"delete other metadata", http.MethodDelete, "/zones/a.example./metadata/SOA-EDIT", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.DeleteMetadata(w, r, localhost, "a.example.", "SOA-EDIT")
			}}, "powerdns.metadata.delete", "DELETE /zones/a.example./metadata/SOA-EDIT"},
		{gatewayCall{"create secondary zone", http.MethodPost, "/zones", `{"name":"b.example.","kind":"Slave","masters":["192.0.2.1"],"slave_tsig_key_ids":["xfr-key."]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateZone(w, r, localhost, api.CreateZoneParams{})
			}},
			"powerdns.zone.create", "POST /zones"},
		{gatewayCall{"create zone with empty master keys", http.MethodPost, "/zones", `{"name":"b.example.","kind":"Master","master_tsig_key_ids":[]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateZone(w, r, localhost, api.CreateZoneParams{})
			}},
			"powerdns.zone.create", "POST /zones"},
		{gatewayCall{"update zone without master keys", http.MethodPut, "/zones/a.example.", `{"kind":"Master","slave_tsig_key_ids":["xfr-key."]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutZone(w, r, localhost, "a.example.")
			}},
			"powerdns.zone.update", "PUT /zones/a.example."},
		{gatewayCall{"update zone with null master keys", http.MethodPut, "/zones/a.example.", `{"kind":"Master","master_tsig_key_ids":null}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutZone(w, r, localhost, "a.example.")
			}},
			"powerdns.zone.update", "PUT /zones/a.example."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newGatewayHarness(t)
			response := httptest.NewRecorder()
			tt.serve(h.proxy, response, managedRequest(tt.method, pdnsBase+tt.path, tt.body))
			if seen := h.pdns.seen(); !slices.Equal(seen, []string{tt.upstreamRequest}) {
				t.Fatalf("upstream requests = %v, want %s; response %d %s", seen, tt.upstreamRequest, response.Code, response.Body.String())
			}
			if bodies := h.pdns.sentBodies(); bodies[0] != tt.body {
				t.Errorf("forwarded body = %q, want %q", bodies[0], tt.body)
			}
			intents, _ := h.mutations.snapshot()
			if tt.action == "" && len(intents) != 0 || tt.action != "" && (len(intents) != 1 || intents[0].Action != tt.action) {
				t.Errorf("intents = %+v, want %q", intents, tt.action)
			}
			if rejections := h.rejections.snapshot(); len(rejections) != 0 {
				t.Errorf("rejections = %+v", rejections)
			}
		})
	}
}

func TestGatewayRejectionWithoutAuditStillRefusesAndReportsAuditFailure(t *testing.T) {
	t.Parallel()
	h := newGatewayHarness(t)
	h.rejections.err = errors.New("audit unavailable")
	response := httptest.NewRecorder()
	h.proxy.DeleteTSIGKey(response, managedRequest(http.MethodDelete, pdnsBase+"/tsigkeys/xfr-key.", ""), localhost, "xfr-key.")
	if response.Code != http.StatusConflict || len(h.pdns.seen()) != 0 {
		t.Fatalf("response = %d, upstream %v", response.Code, h.pdns.seen())
	}
	if h.failures.count() != 1 {
		t.Errorf("audit failures = %d, want 1", h.failures.count())
	}
}

func TestGatewayForwardsTSIGWritesWhileManagedModeIsOff(t *testing.T) {
	t.Parallel()
	h := newGatewayHarness(t)
	for _, call := range []gatewayCall{
		{"delete metadata", http.MethodDelete, "/zones/a.example./metadata/TSIG-ALLOW-AXFR", "",
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.DeleteMetadata(w, r, localhost, "a.example.", "TSIG-ALLOW-AXFR")
			}},
		{"update key", http.MethodPut, "/tsigkeys/xfr-key.", `{"algorithm":"hmac-sha256","key":"bmV3"}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.PutTSIGKey(w, r, localhost, "xfr-key.")
			}},
		{"create zone with master keys", http.MethodPost, "/zones", `{"name":"b.example.","kind":"Master","master_tsig_key_ids":["xfr-key."]}`,
			func(p *PowerDNSProxy, w http.ResponseWriter, r *http.Request) {
				p.CreateZone(w, r, localhost, api.CreateZoneParams{})
			}},
	} {
		request := operatorRequest(call.method, pdnsBase+call.path, requestBody(call.body))
		request.Header.Set("Content-Type", "application/json")
		call.serve(h.proxy, httptest.NewRecorder(), request)
	}
	if seen := h.pdns.seen(); len(seen) != 3 {
		t.Errorf("upstream requests = %v, want all three forwarded", seen)
	}
	if intents, _ := h.mutations.snapshot(); len(intents) != 3 {
		t.Errorf("intents = %+v", intents)
	}
	if rejections := h.rejections.snapshot(); len(rejections) != 0 {
		t.Errorf("rejections = %+v", rejections)
	}
}

func TestGatewayRejectionAuditsOversizedTargets(t *testing.T) {
	t.Parallel()
	h := newGatewayHarness(t)
	id := strings.Repeat("k", 2000)
	response := httptest.NewRecorder()
	h.proxy.DeleteTSIGKey(response, managedRequest(http.MethodDelete, pdnsBase+"/tsigkeys/"+id, ""), localhost, api.TSIGKeyID(id))
	if response.Code != http.StatusConflict || len(h.pdns.seen()) != 0 {
		t.Fatalf("response = %d, upstream %v", response.Code, h.pdns.seen())
	}
	rejections := h.rejections.snapshot()
	if len(rejections) != 1 || len(rejections[0].TargetID) != database.MaxAuditTargetBytes || !strings.HasPrefix(rejections[0].TargetID, "primary:"+pdnsBase+"/tsigkeys/kkk") {
		t.Errorf("rejections = %d, target %d bytes", len(rejections), len(rejections[0].TargetID))
	}
	if h.failures.count() != 0 {
		t.Errorf("audit failures = %d, want 0", h.failures.count())
	}
}

func TestAuditTargetIDFitsTheAuditStore(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", database.MaxAuditTargetBytes-1) + "é"
	for _, tt := range []struct{ in, want string }{
		{"primary:a.example.", "primary:a.example."},
		{"primary:a\x00b", "primary:a\uFFFDb"},
		{"primary:a\xffb", "primary:a\uFFFDb"},
		{long, strings.Repeat("a", database.MaxAuditTargetBytes-1)},
	} {
		if got := auditTargetID(tt.in); got != tt.want || !utf8.ValidString(got) || len(got) > database.MaxAuditTargetBytes {
			t.Errorf("auditTargetID(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
