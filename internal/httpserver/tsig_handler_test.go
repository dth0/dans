package httpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
)

const otherIdentityID = "00000000-0000-4000-8000-000000000099"

// deref reads an optional list, which is absent when nil.
func deref[T any](list *[]T) []T {
	if list == nil {
		return nil
	}
	return *list
}

const tsigModeBase = "/api/v1/dans/tsig-mode"

func nullableValue[T any](t *testing.T, value interface{ Get() (T, error) }) T {
	t.Helper()
	got, err := value.Get()
	if err != nil {
		t.Fatalf("nullable value is null: %v", err)
	}
	return got
}

func (harness *tsigHarness) switchMode(path string) *httptest.ResponseRecorder {
	return harness.send(operatorRequest(http.MethodPost, tsigModeBase+path, nil))
}

// tsigOperations lists every DANS TSIG route except the mode routes.
var tsigOperations = []struct{ name, method, path, body string }{
	{"listTSIGKeyDescriptions", http.MethodGet, "/tsig-keys", ""},
	{"createDescribedTSIGKey", http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
	{"getTSIGKeyDrift", http.MethodGet, "/tsig-keys/drift", ""},
	{"resyncTSIGKeys", http.MethodPost, "/tsig-keys/resync", ""},
	{"getDescribedTSIGKey", http.MethodGet, "/tsig-keys/xfr-key", ""},
	{"deleteDescribedTSIGKey", http.MethodDelete, "/tsig-keys/xfr-key", ""},
	{"putTSIGKeyDescription", http.MethodPut, "/tsig-keys/xfr-key/description", `{"description":"x"}`},
	{"revealTSIGKeySecret", http.MethodPost, "/tsig-keys/xfr-key/reveal", ""},
	{"rotateTSIGKey", http.MethodPost, "/tsig-keys/xfr-key/rotate", `{}`},
	{"getTSIGKeyUsage", http.MethodGet, "/tsig-keys/xfr-key/usage", ""},
	{"listZoneTransferKeys", http.MethodGet, "/zones/a.example./transfer-keys", ""},
	{"getZoneTransferKeyDrift", http.MethodGet, "/zones/a.example./transfer-keys/drift", ""},
	{"resyncZoneTransferKeys", http.MethodPost, "/zones/a.example./transfer-keys/resync", ""},
	{"attachZoneTransferKey", http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
	{"detachZoneTransferKey", http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""},
}

func TestTSIGModeReadAndSwitch(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("old-key", "hmac-sha256", "b2xk", "Earlier epoch")
	h.store.seedAttachment("a.example.", "old-key")

	mode := decodeTSIGResponse[api.TSIGMode](t, h.send(operatorRequest(http.MethodGet, tsigModeBase, nil)), http.StatusOK)
	if mode.Mode != "on" || mode.Epoch != 1 || !mode.EnableAllowed {
		t.Fatalf("mode = %+v", mode)
	}
	disabled := decodeTSIGResponse[api.TSIGModeSwitch](t, h.switchMode("/disable"), http.StatusOK)
	if disabled.Mode != "off" || !disabled.Changed || disabled.Epoch != 1 || nullableValue[api.NullableResourceID](t, disabled.ChangedBy).String() != testIdentityID {
		t.Fatalf("disable = %+v", disabled)
	}
	if again := decodeTSIGResponse[api.TSIGModeSwitch](t, h.switchMode("/disable"), http.StatusOK); again.Changed || again.Mode != "off" {
		t.Errorf("repeated disable = %+v", again)
	}
	enabled := decodeTSIGResponse[api.TSIGModeSwitch](t, h.switchMode("/enable"), http.StatusOK)
	if enabled.Mode != "on" || !enabled.Changed || enabled.Epoch != 2 {
		t.Fatalf("enable = %+v", enabled)
	}
	if _, kept := h.store.key("old-key"); kept || len(h.store.attached()) != 0 {
		t.Errorf("earlier-epoch records survived: key %v, attachments %v", kept, h.store.attached())
	}
	_, _, audits := h.store.snapshot()
	var actions []string
	for _, audit := range audits {
		actions = append(actions, audit.Action)
	}
	if !slices.Equal(actions, []string{"dans.tsig_mode.disable", "dans.tsig_mode.enable"}) {
		t.Errorf("audits = %v", actions)
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("mode switches reached PowerDNS: %v", seen)
	}
}

func TestTSIGModeEnableRequiresInstanceGate(t *testing.T) {
	t.Parallel()
	h := newTSIGHarnessWithGate(t, time.Second, false)
	if mode := decodeTSIGResponse[api.TSIGMode](t, h.send(operatorRequest(http.MethodGet, tsigModeBase, nil)), http.StatusOK); mode.EnableAllowed {
		t.Errorf("enable_allowed = true with the gate off")
	}
	// Disabling is always allowed.
	decodeTSIGResponse[api.TSIGModeSwitch](t, h.switchMode("/disable"), http.StatusOK)
	response := h.switchMode("/enable")
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "feature_mode_allowed") {
		t.Fatalf("enable with the gate off = %d %s", response.Code, response.Body.String())
	}
	if mode := h.store.currentMode(); mode.On || mode.Epoch != 1 {
		t.Errorf("mode changed: %+v", mode)
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Action != "dans.tsig_mode.disable" {
		t.Errorf("audits = %+v", audits)
	}
}

func TestTSIGModeRoutesRefuseNonOperators(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	for _, request := range []struct{ method, path string }{
		{http.MethodGet, tsigModeBase}, {http.MethodPost, tsigModeBase + "/enable"}, {http.MethodPost, tsigModeBase + "/disable"},
	} {
		if response := h.send(actorRequest(request.method, request.path, nil)); response.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", request.method, request.path, response.Code)
		}
	}
	if mode := h.store.currentMode(); !mode.On || mode.Epoch != 1 {
		t.Errorf("mode changed: %+v", mode)
	}
}

func TestTSIGModeSwitchFailsWhenTheModeLockWaitEnds(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) {
		store.switchErr = fmt.Errorf("%w: lock timeout", database.ErrTSIGLockUnavailable)
	})
	if response := h.switchMode("/disable"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
	}
	if mode := h.store.currentMode(); !mode.On {
		t.Error("mode switched without the lock")
	}
}

// The create holds the shared mode lock while its PowerDNS write is paused;
// the switch waits for it, and the next create sees the mode off.
func TestTSIGModeSwitchWaitsForInFlightChange(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	create := func() int {
		return h.do(http.MethodPost, "/tsig-keys", `{"name":"xfr-key","description":"In flight"}`).Code
	}
	disable := func() int { return h.switchMode("/disable").Code }
	created, disabled := overlapTSIGChanges(t, h.pdns, func() bool { return h.store.lockWaiters.Load() > 0 }, create, disable)
	if created != http.StatusCreated || disabled != http.StatusOK {
		t.Fatalf("create = %d, disable = %d", created, disabled)
	}
	if !h.pdns.hasKey("xfr-key") {
		t.Error("the in-flight create did not finish")
	}
	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"later-key","description":"Too late"}`); response.Code != http.StatusConflict {
		t.Errorf("create after disable = %d", response.Code)
	}
}

func TestTSIGRoutesReportModeDisabledWithoutSideEffects(t *testing.T) {
	t.Parallel()
	for _, operation := range tsigOperations {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.pdns.addZone("a.example.", "xfr-key")
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
			h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
			response := h.do(operation.method, operation.path, operation.body)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "managed TSIG mode is disabled") {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			intents, outcomes, audits := h.store.snapshot()
			if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 || len(outcomes) != 0 || len(audits) != 0 {
				t.Errorf("upstream %v, intents %v, outcomes %v, audits %v", seen, intents, outcomes, audits)
			}
			if row, _ := h.store.key("xfr-key"); row.Description != "Managed" || row.Secret != "c2VjcmV0" {
				t.Errorf("managed key changed: %+v", row)
			}
		})
	}
}

// Reads use the mode of the request's authorization snapshot; changes re-read
// it under the mode lock, so a switch committed after the snapshot stops them.
func TestTSIGSnapshotModeAndSwitchesCommittedAfterIt(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.set(func(store *tsigStoreStub) { store.mode.On = false })
	if response := h.sendWithSnapshot(operatorRequest(http.MethodGet, tsigBase+"/tsig-keys", nil), true, 1); response.Code != http.StatusOK {
		t.Errorf("read with an on snapshot = %d", response.Code)
	}
	create := operatorRequest(http.MethodPost, tsigBase+"/tsig-keys", []byte(`{"name":"new-key","description":"New"}`))
	if response := h.sendWithSnapshot(create, true, 1); response.Code != http.StatusConflict {
		t.Errorf("change after a later disable = %d, want 409", response.Code)
	}
	h.store.set(func(store *tsigStoreStub) { store.mode.On = true })
	if response := h.sendWithSnapshot(operatorRequest(http.MethodGet, tsigBase+"/tsig-keys", nil), false, 0); response.Code != http.StatusConflict {
		t.Errorf("read with an off snapshot = %d, want 409", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("writes = %v", writes)
	}
}

// A change whose pre-lock reads were made in an earlier epoch is refused even
// though the mode is on again by the time it locks: the same-named key of the
// new epoch is a different key.
func TestTSIGDeleteRefusesWhenTheModeCycledDuringItsScan(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.", "xfr-key")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Old epoch")
	h.store.seedAttachment("a.example.", "xfr-key")
	reached, released := make(chan struct{}), make(chan struct{})
	var hold, open sync.Once
	release := func() { open.Do(func() { close(released) }) }
	defer release()
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.gate = func(method, path string) {
			if method != http.MethodGet || path != "/zones" {
				return
			}
			held := false
			hold.Do(func() { held = true; close(reached) })
			if held {
				<-released
			}
		}
	})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- h.do(http.MethodDelete, "/tsig-keys/xfr-key.", "") }()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the deletion never reached its reference scan")
	}
	for _, path := range []string{"/disable", "/enable"} {
		if response := h.switchMode(path); response.Code != http.StatusOK {
			t.Fatalf("%s = %d", path, response.Code)
		}
	}
	replacement := h.store.seedKey("xfr-key", "hmac-sha256", "bmV3LXNlY3JldA==", "New epoch")
	h.store.seedAttachment("a.example.", "xfr-key")
	release()
	response := <-done
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "switched during the request") {
		t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("writes = %v", writes)
	}
	if row, ok := h.store.key("xfr-key"); !ok || row.ID != replacement.ID {
		t.Errorf("replacement key = %+v, %v", row, ok)
	}
	if attached := h.store.attached(); !slices.Equal(attached, []string{"a.example./xfr-key."}) {
		t.Errorf("attachments = %v", attached)
	}
	if intents, _, _ := h.store.snapshot(); len(intents) != 0 {
		t.Errorf("intents = %v", intents)
	}
}

// Every managed change compares the locked epoch with its snapshot's.
func TestTSIGChangesRefuseASnapshotFromAnEarlierEpoch(t *testing.T) {
	t.Parallel()
	for _, operation := range tsigOperations {
		if operation.method == http.MethodGet {
			continue
		}
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.pdns.addZone("a.example.", "xfr-key")
			h.store.set(func(store *tsigStoreStub) { store.mode.Epoch = 2 })
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "New epoch")
			h.store.seedAttachment("a.example.", "xfr-key")
			response := h.sendWithSnapshot(operatorRequest(operation.method, tsigBase+operation.path, requestBody(operation.body)), true, 1)
			if response.Code < 400 {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if writes := h.pdns.writes(); len(writes) != 0 {
				t.Errorf("writes = %v", writes)
			}
			if intents, _, _ := h.store.snapshot(); len(intents) != 0 {
				t.Errorf("intents = %v", intents)
			}
		})
	}
}
func TestTSIGListMergesManagedAndUnmanagedKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("alpha", "hmac-sha256", "YWxwaGE=")
	h.pdns.addKey("Bravo", "hmac-sha512", "YnJhdm8=")
	h.store.seedKey("alpha", "hmac-sha256", "YWxwaGE=", "Secondary A")
	h.store.seedKey("charlie", "hmac-sha384", "Y2hhcmxpZQ==", "Missing upstream")

	response := h.do(http.MethodGet, "/tsig-keys", "")
	page := decodeTSIGResponse[api.ManagedTSIGKeyPage](t, response, http.StatusOK)
	if len(page.Items) != 3 || !page.NextCursor.IsNull() {
		t.Fatalf("page = %+v", page)
	}
	for index, want := range []struct{ id, status, algorithm string }{
		{"alpha.", "managed", "hmac-sha256"}, {"bravo.", "unmanaged", "hmac-sha512"}, {"charlie.", "managed", "hmac-sha384"},
	} {
		item := page.Items[index]
		if item.Id != want.id || string(item.Status) != want.status || item.Algorithm != want.algorithm {
			t.Errorf("item %d = %s %s %s, want %+v", index, item.Id, item.Status, item.Algorithm, want)
		}
	}
	if got := nullableValue[api.NullableString](t, page.Items[0].Description); got != "Secondary A" {
		t.Errorf("description = %q", got)
	}
	if got := nullableValue[api.NullableResourceID](t, page.Items[0].CreatedBy); got.String() != testIdentityID {
		t.Errorf("created by = %s", got)
	}
	if !page.Items[1].Description.IsNull() || !page.Items[1].CreatedBy.IsNull() {
		t.Errorf("unmanaged item = %+v", page.Items[1])
	}
	for _, secret := range []string{"YWxwaGE=", "YnJhdm8=", "Y2hhcmxpZQ=="} {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("list exposes a secret: %s", response.Body.String())
		}
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("listing wrote upstream: %v", writes)
	}
}

func TestTSIGListFindsPrefixBeyondFirstPageAndContinuesCursor(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	for index := range 6 {
		h.pdns.addKey(fmt.Sprintf("k%02d", index), "hmac-sha256", "a2V5")
	}
	h.store.seedKey("k03", "hmac-sha256", "a2V5", "Managed")
	h.pdns.addKey("zeta", "hmac-sha256", "emV0YQ==")

	filtered := decodeTSIGResponse[api.ManagedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys?limit=2&name_prefix=ZE", ""), http.StatusOK)
	if len(filtered.Items) != 1 || filtered.Items[0].Id != "zeta." || !filtered.NextCursor.IsNull() {
		t.Fatalf("filtered page = %+v", filtered)
	}

	var seen []string
	cursor := ""
	for range 5 {
		path := "/tsig-keys?limit=3&name_prefix=k"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page := decodeTSIGResponse[api.ManagedTSIGKeyPage](t, h.do(http.MethodGet, path, ""), http.StatusOK)
		for _, item := range page.Items {
			seen = append(seen, item.Id+":"+string(item.Status))
		}
		if page.NextCursor.IsNull() {
			cursor = ""
			break
		}
		cursor = string(nullableValue[api.NullableString](t, page.NextCursor))
		if mismatched := h.do(http.MethodGet, "/tsig-keys?limit=3&name_prefix=z&cursor="+url.QueryEscape(cursor), ""); mismatched.Code != http.StatusUnprocessableEntity {
			t.Errorf("cursor reused with another prefix = %d", mismatched.Code)
		}
	}
	want := []string{"k00.:unmanaged", "k01.:unmanaged", "k02.:unmanaged", "k03.:managed", "k04.:unmanaged", "k05.:unmanaged"}
	if !slices.Equal(seen, want) || cursor != "" {
		t.Errorf("paged ids = %v (cursor %q), want %v", seen, cursor, want)
	}
}

func TestTSIGListCursorsForLongestKeyIDsPassRequestValidation(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	labels := func(fill string) string {
		return strings.Repeat(strings.Repeat(fill, 63)+".", 3) + strings.Repeat(fill, 60)
	}
	// Underscores escape to three characters, \DDD octets to six.
	names := []string{labels("_") + "a", labels("_") + "b", labels(`\255`) + "a", labels(`\255`) + "b"}
	for _, name := range names {
		h.pdns.addKey(name, "hmac-sha256", "a2V5")
	}
	validated := newTestContract(t)(h.handler)
	serve := func(target string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := operatorRequest(http.MethodGet, target, nil)
		actor, _ := ActorFromContext(request.Context())
		actor.TSIGManaged, actor.TSIGEpoch = true, 1
		validated.ServeHTTP(response, request.WithContext(context.WithValue(request.Context(), actorKey, actor)))
		return response
	}
	seen := 0
	cursor := ""
	for range len(names) + 1 {
		path := tsigBase + "/tsig-keys?limit=1"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page := decodeTSIGResponse[api.ManagedTSIGKeyPage](t, serve(path), http.StatusOK)
		seen += len(page.Items)
		for _, item := range page.Items {
			// Browsers percent-encode '=' in path segments; Go clients do not.
			for _, escaped := range []string{url.PathEscape(item.Id), strings.ReplaceAll(url.PathEscape(item.Id), "=", "%3D")} {
				if lookup := serve(tsigBase + "/tsig-keys/" + escaped); lookup.Code != http.StatusOK {
					t.Errorf("GET listed ID as %d characters = %d; body=%s", len(escaped), lookup.Code, lookup.Body.String())
				}
			}
		}
		if page.NextCursor.IsNull() {
			cursor = ""
			break
		}
		cursor = string(nullableValue[api.NullableString](t, page.NextCursor))
		if len(cursor) > 1024 {
			t.Fatalf("cursor is %d characters, over the 1,024 limit", len(cursor))
		}
	}
	if seen != len(names) || cursor != "" {
		t.Errorf("paged %d keys (cursor %q), want %d", seen, cursor, len(names))
	}
}

func TestTSIGOperationsRefuseNonOperatorsWithoutUpstreamRequests(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.", "xfr-key")
	for _, operation := range tsigOperations {
		response := h.doAsNonOperator(operation.method, operation.path, operation.body)
		if response.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", operation.name, response.Code)
		}
		if strings.Contains(response.Body.String(), "xfr-key") || strings.Contains(response.Body.String(), "c2VjcmV0") {
			t.Errorf("%s leaked data: %s", operation.name, response.Body.String())
		}
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("non-operator requests reached PowerDNS: %v", seen)
	}
}

func TestTSIGOperationsRejectUnknownServerWithoutUpstreamRequests(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.", "xfr-key")
	const otherBase = "/api/v1/dans/servers/other"
	for _, operation := range tsigOperations {
		if response := h.send(operatorRequest(operation.method, otherBase+operation.path, requestBody(operation.body))); response.Code != http.StatusUnprocessableEntity {
			t.Errorf("operator %s = %d, want 422", operation.name, response.Code)
		}
		if response := h.send(actorRequest(operation.method, otherBase+operation.path, requestBody(operation.body))); response.Code != http.StatusForbidden {
			t.Errorf("non-operator %s = %d, want 403", operation.name, response.Code)
		}
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("unknown-server requests reached PowerDNS: %v", seen)
	}
}

func TestTSIGCreateGeneratesSecretSizedForAlgorithm(t *testing.T) {
	t.Parallel()
	for algorithm, octets := range map[string]int{"hmac-sha256": 32, "hmac-sha384": 48, "hmac-sha512": 64} {
		t.Run(algorithm, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			body := fmt.Sprintf(`{"name":"xfr-key","algorithm":%q,"description":"Secondary transfers"}`, algorithm)
			created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", body), http.StatusCreated)
			raw, err := base64.StdEncoding.DecodeString(created.Secret)
			if err != nil || len(raw) != octets {
				t.Fatalf("generated secret has %d octets (%v), want %d", len(raw), err, octets)
			}
			if created.Id != "xfr-key." || created.Name != "xfr-key" || created.Algorithm != algorithm || created.Description != "Secondary transfers" {
				t.Errorf("created = %+v", created)
			}
			if h.pdns.secretOf("xfr-key") != created.Secret || h.pdns.algorithmOf("xfr-key") != algorithm {
				t.Errorf("PowerDNS holds %q/%q", h.pdns.algorithmOf("xfr-key"), h.pdns.secretOf("xfr-key"))
			}
			row, ok := h.store.key("xfr-key")
			if !ok || row.Secret != created.Secret || row.Description != "Secondary transfers" || row.CreatedByIdentityID != testIdentityID || row.Epoch != 1 {
				t.Errorf("row = %+v, %t", row, ok)
			}
			intents, outcomes, _ := h.store.snapshot()
			if len(intents) != 1 || intents[0].Action != "dans.tsig_key.create" || intents[0].TargetKind != "tsig_key" || intents[0].TargetID != "primary:xfr-key." {
				t.Errorf("intents = %+v", intents)
			}
			if len(outcomes) != 1 || outcomes[0].Result != "succeeded" {
				t.Errorf("outcomes = %+v", outcomes)
			}
			if writes := h.pdns.writes(); !slices.Equal(writes, []string{"POST /tsigkeys"}) {
				t.Errorf("writes = %v", writes)
			}
			item := h.do(http.MethodGet, "/tsig-keys/xfr-key", "")
			if item.Code != http.StatusOK || strings.Contains(item.Body.String(), created.Secret) {
				t.Errorf("metadata view = %d %s", item.Code, item.Body.String())
			}
			assertNoSecretInTSIGAudit(t, h, created.Secret)
		})
	}
}

func TestTSIGCreateWithSuppliedSecretKeepsSecretOutOfAudit(t *testing.T) {
	t.Parallel()
	digests := make([][]byte, 0, 2)
	for _, secret := range []string{"c3VwcGxpZWQtc2VjcmV0LW9uZQ==", "YW5vdGhlci1zdXBwbGllZC1zZWNyZXQ="} {
		h := newTSIGHarness(t, time.Second)
		body := fmt.Sprintf(`{"name":"given","algorithm":"hmac-sha512","description":"Supplied","secret":%q}`, secret)
		created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", body), http.StatusCreated)
		if created.Secret != secret || h.pdns.secretOf("given") != secret || created.Algorithm != "hmac-sha512" {
			t.Fatalf("created = %+v, stored %q", created, h.pdns.secretOf("given"))
		}
		if row, _ := h.store.key("given"); row.Secret != secret {
			t.Errorf("row secret = %q", row.Secret)
		}
		intents, _, _ := h.store.snapshot()
		digests = append(digests, intents[0].RequestDigest)
		assertNoSecretInTSIGAudit(t, h, secret)
	}
	if !slices.Equal(digests[0], digests[1]) {
		t.Error("request digest depends on the supplied secret")
	}
}

func TestTSIGRejectsNULDescriptionWithoutUpstreamRequest(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Kept")
	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"a\u0000b"}`); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with NUL description = %d, want 422; body=%s", response.Code, response.Body.String())
	}
	if response := h.do(http.MethodPut, "/tsig-keys/xfr-key./description", `{"description":"a\u0000b"}`); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("put description with NUL = %d, want 422; body=%s", response.Code, response.Body.String())
	}
	intents, _, audits := h.store.snapshot()
	if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 || len(audits) != 0 {
		t.Errorf("NUL descriptions reached PowerDNS %v, intents %v, or audit %v", seen, intents, audits)
	}
	if row, _ := h.store.key("xfr-key"); row.Description != "Kept" {
		t.Errorf("description = %q", row.Description)
	}
}

func TestTSIGCreateRejectsInvalidInputWithoutUpstreamRequest(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	for _, body := range []string{
		`{"name":"k","algorithm":"hmac-md5","description":"d"}`,
		`{"name":"k","algorithm":"hmac-sha1","description":"d"}`,
		`{"name":"k","algorithm":"hmac-sha224","description":"d"}`,
		`{"name":"k","algorithm":"unknown","description":"d"}`,
		`{"name":"bad name","description":"d"}`,
		`{"name":"k","description":""}`,
		`{"name":"k","description":"` + strings.Repeat("d", 1025) + `"}`,
		`{"name":"k","description":"d","secret":"not base64!"}`,
	} {
		if response := h.do(http.MethodPost, "/tsig-keys", body); response.Code != http.StatusUnprocessableEntity {
			t.Errorf("%.60s = %d, want 422", body, response.Code)
		}
	}
	intents, _, _ := h.store.snapshot()
	if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 {
		t.Errorf("rejected creations reached PowerDNS %v or audit %v", seen, intents)
	}
	if _, created := h.store.key("k"); created {
		t.Error("rejected creation stored a key")
	}
}

func TestTSIGCreateRefusesTakenNamesWithoutWrites(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("managed", "hmac-sha256", "bWFuYWdlZA==", "Original")
	h.pdns.addKey("Unmanaged", "hmac-sha256", "dW5tYW5hZ2Vk")
	for _, name := range []string{"MANAGED.", "unmanaged"} {
		if response := h.do(http.MethodPost, "/tsig-keys", fmt.Sprintf(`{"name":%q,"description":"Replacement"}`, name)); response.Code != http.StatusConflict {
			t.Errorf("create %s = %d; body=%s", name, response.Code, response.Body.String())
		}
	}
	if row, _ := h.store.key("managed"); row.Description != "Original" || row.Secret != "bWFuYWdlZA==" {
		t.Errorf("managed key changed: %+v", row)
	}
	if _, recorded := h.store.key("unmanaged"); recorded {
		t.Error("unmanaged key was recorded as managed")
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 {
		t.Errorf("writes %v, intents %v", writes, intents)
	}
}

func TestTSIGCreateFailuresUndoOrKeepTheRowAndAreNotReplayed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		apply  func(*fakePowerDNS)
		result string
		kept   bool
		status int
	}{
		{"definite", func(fake *fakePowerDNS) { fake.createStatus = http.StatusInternalServerError }, "failed", false, http.StatusBadGateway},
		{"unknown", func(fake *fakePowerDNS) { fake.abortCreate = true }, "unknown", true, http.StatusGatewayTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.set(tt.apply)
			if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"fails","description":"Pushed once"}`); response.Code != tt.status {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if _, kept := h.store.key("fails"); kept != tt.kept {
				t.Errorf("row kept = %v, want %v", kept, tt.kept)
			}
			_, outcomes, _ := h.store.snapshot()
			if len(outcomes) != 1 || outcomes[0].Result != tt.result {
				t.Errorf("outcomes = %+v", outcomes)
			}
			if writes := h.pdns.writes(); len(writes) != 1 {
				t.Errorf("upstream writes = %v, want exactly one", writes)
			}
		})
	}
}

func TestTSIGCreateFailsClosedWhenIntentCannotBeRetained(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"d"}`); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", response.Code)
	}
	if _, stored := h.store.key("k"); stored {
		t.Error("key stored without its intent")
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("upstream writes = %v", writes)
	}
}

// A commit DANS cannot confirm may have stored the change, so it is reported
// as an unknown outcome rather than a refusal, and nothing is sent upstream.
func TestTSIGChangesReportUncertainCommitsAsUnknown(t *testing.T) {
	t.Parallel()
	uncertain := fmt.Errorf("%w: commit TSIG change: connection lost", database.ErrCommitUncertain)
	for _, tt := range []struct{ name, method, path, body string }{
		{"create", http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
		{"rotate", http.MethodPost, "/tsig-keys/xfr-key/rotate", `{}`},
		{"attach", http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
		{"delete", http.MethodDelete, "/tsig-keys/xfr-key", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
			h.pdns.addZone("a.example.")
			h.store.set(func(store *tsigStoreStub) { store.intentErr = uncertain })
			response := h.do(tt.method, tt.path, tt.body)
			if response.Code != http.StatusGatewayTimeout || !strings.Contains(response.Body.String(), "could not confirm whether it stored this change") {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if writes := h.pdns.writes(); len(writes) != 0 {
				t.Errorf("writes = %v", writes)
			}
		})
	}
	t.Run("mode switch", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, time.Second)
		h.store.set(func(store *tsigStoreStub) { store.switchErr = fmt.Errorf("%w: commit TSIG mode switch: connection lost", database.ErrCommitUncertain) })
		if response := h.switchMode("/disable"); response.Code != http.StatusGatewayTimeout {
			t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
		}
	})
}

// A multi-step change that cannot confirm the commit of its next step's record
// stops with that step's outcome unknown.
func TestTSIGProgressReportsUncertainCommitsAsUnknown(t *testing.T) {
	t.Parallel()
	uncertain := fmt.Errorf("%w: commit TSIG change: connection lost", database.ErrCommitUncertain)
	afterFirstWrite := func(h *tsigHarness) {
		var once sync.Once
		h.pdns.set(func(fake *fakePowerDNS) {
			fake.afterServe = func(method, _ string) {
				if method != http.MethodGet {
					once.Do(func() { h.store.set(func(store *tsigStoreStub) { store.intentErr = uncertain }) })
				}
			}
		})
	}
	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, time.Second)
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
		h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
		h.pdns.addZone("a.example.", "xfr-key")
		h.pdns.addZone("b.example.", "xfr-key")
		afterFirstWrite(h)
		failure := decodeTSIGResponse[api.TSIGKeyDeleteFailed](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), http.StatusGatewayTimeout)
		if len(deref(failure.Detached)) != 1 || len(deref(failure.Failed)) != 1 || deref(failure.Failed)[0].Id != "b.example." || !strings.Contains(failure.Error, "could not confirm") {
			t.Errorf("failure = %+v", failure)
		}
		if writes := h.pdns.writes(); len(writes) != 1 {
			t.Errorf("writes = %v", writes)
		}
	})
	t.Run("resync", func(t *testing.T) {
		t.Parallel()
		h := driftHarness(t)
		afterFirstWrite(h)
		result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusGatewayTimeout)
		if len(result.Applied) != 1 || len(result.Failed) != 1 || !strings.Contains(nullableValue[api.NullableString](t, result.Error), "could not confirm") {
			t.Errorf("result = %+v", result)
		}
		if writes := h.pdns.writes(); len(writes) != 1 {
			t.Errorf("writes = %v", writes)
		}
	})
}
func TestTSIGCreateReturnsSecretWhenOutcomeTransactionFails(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) { store.outcomeErr = database.ErrAuditUnavailable })
	created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"d"}`), http.StatusCreated)
	if row, _ := h.store.key("k"); created.Secret == "" || row.Secret != created.Secret {
		t.Errorf("created = %+v, row = %+v", created, row)
	}
	if h.failures.count() != 1 {
		t.Errorf("audit failure reports = %d", h.failures.count())
	}
}

func TestTSIGRejectedChangeWhoseUndoFailsIsReportedAsUnknown(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.")
	h.pdns.set(func(fake *fakePowerDNS) { fake.failWrites["a.example."] = http.StatusUnprocessableEntity })
	h.store.set(func(store *tsigStoreStub) { store.outcomeErr = database.ErrAuditUnavailable })

	response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", "")
	if response.Code != http.StatusGatewayTimeout || !strings.Contains(response.Body.String(), "could not undo its stored change") {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	// The stored attachment the undo would have removed is still there,
	// which is why the outcome cannot be reported as a definite failure.
	if got := h.store.attached(); !slices.Equal(got, []string{"a.example./xfr-key."}) {
		t.Errorf("attachments = %v", got)
	}
	if h.failures.count() != 1 {
		t.Errorf("audit failure reports = %d", h.failures.count())
	}

	// Without an undo, a rejected change stays a definite failure.
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addZone("b.example.", "legacy")
	h.pdns.set(func(fake *fakePowerDNS) { fake.failWrites["b.example."] = http.StatusInternalServerError })
	if response := h.do(http.MethodDelete, "/zones/b.example./transfer-keys/legacy", ""); response.Code != http.StatusBadGateway {
		t.Errorf("unmanaged detach status = %d, want 502", response.Code)
	}
}

func TestTSIGDescribeChangesOnlyManagedKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Before")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addKey("ext-key", "hmac-sha384", "ZXh0")

	item := decodeTSIGResponse[api.ManagedTSIGKey](t, h.do(http.MethodPut, "/tsig-keys/XFR-KEY/description", `{"description":"After"}`), http.StatusOK)
	if item.Id != "xfr-key." || item.Status != api.ManagedTSIGKeyStatusManaged || nullableValue[api.NullableString](t, item.Description) != "After" {
		t.Fatalf("item = %+v", item)
	}
	if row, _ := h.store.key("xfr-key"); row.Description != "After" || row.Secret != "c2VjcmV0" {
		t.Errorf("row = %+v", row)
	}
	for _, key := range []string{"ext-key", "missing"} {
		if response := h.do(http.MethodPut, "/tsig-keys/"+key+"/description", `{"description":"Nothing"}`); response.Code != http.StatusNotFound {
			t.Errorf("describe %s = %d, want 404", key, response.Code)
		}
	}
	if _, recorded := h.store.key("ext-key"); recorded {
		t.Error("describe recorded an unmanaged key")
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Action != "dans.tsig_key_description.update" || audits[0].Target != "primary:xfr-key." {
		t.Errorf("audits = %+v", audits)
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("describe reached PowerDNS: %v", seen)
	}
}

func TestTSIGRotateReplacesTheSecretOnce(t *testing.T) {
	t.Parallel()
	const old = "b2xkLXNlY3JldA=="
	for _, tt := range []struct{ name, body, supplied string }{
		{"no body", "", ""},
		{"no secret", `{}`, ""},
		{"supplied", `{"secret":"bmV3LXN1cHBsaWVkLXNlY3JldA=="}`, "bmV3LXN1cHBsaWVkLXNlY3JldA=="},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			supplied := tt.supplied
			h := newTSIGHarness(t, time.Second)
			h.store.seedKey("xfr-key", "hmac-sha384", old, "Rotating")
			h.pdns.addKey("xfr-key", "hmac-sha384", old)
			rotated := decodeTSIGResponse[api.TSIGKeySecret](t, h.do(http.MethodPost, "/tsig-keys/xfr-key/rotate", tt.body), http.StatusOK)
			if rotated.Secret == old || supplied != "" && rotated.Secret != supplied || rotated.Algorithm != "hmac-sha384" || rotated.Id != "xfr-key." {
				t.Fatalf("rotated = %+v", rotated)
			}
			if raw, _ := base64.StdEncoding.DecodeString(rotated.Secret); supplied == "" && len(raw) != 48 {
				t.Errorf("generated secret has %d octets, want 48", len(raw))
			}
			if row, _ := h.store.key("xfr-key"); row.Secret != rotated.Secret || h.pdns.secretOf("xfr-key") != rotated.Secret {
				t.Errorf("row %q, PowerDNS %q, want %q", row.Secret, h.pdns.secretOf("xfr-key"), rotated.Secret)
			}
			if writes := h.pdns.writes(); !slices.Equal(writes, []string{"PUT /tsigkeys/xfr-key."}) {
				t.Errorf("writes = %v", writes)
			}
			intents, outcomes, _ := h.store.snapshot()
			if len(intents) != 1 || intents[0].Action != "dans.tsig_key.rotate" || intents[0].TargetID != "primary:xfr-key." || len(outcomes) != 1 || outcomes[0].Result != "succeeded" {
				t.Errorf("intents = %+v, outcomes = %+v", intents, outcomes)
			}
			assertNoSecretInTSIGAudit(t, h, rotated.Secret)
			assertNoSecretInTSIGAudit(t, h, old)
		})
	}
}

func TestTSIGRotateRefusesUnmanagedKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("ext-key", "hmac-sha256", "ZXh0")
	if response := h.do(http.MethodPost, "/tsig-keys/ext-key/rotate", `{}`); response.Code != http.StatusNotFound {
		t.Fatalf("status = %d", response.Code)
	}
	if response := h.do(http.MethodPost, "/tsig-keys/ext-key/rotate", `{"secret":"not base64!"}`); response.Code != http.StatusNotFound && response.Code != http.StatusUnprocessableEntity {
		t.Errorf("invalid secret status = %d", response.Code)
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || h.pdns.secretOf("ext-key") != "ZXh0" {
		t.Errorf("writes %v, intents %v", writes, intents)
	}
}

func TestTSIGRotateFailuresRevertOrKeepTheRow(t *testing.T) {
	t.Parallel()
	const old = "b2xkLXNlY3JldA=="
	for _, tt := range []struct {
		name     string
		apply    func(*fakePowerDNS)
		result   string
		reverted bool
		status   int
	}{
		{"definite", func(fake *fakePowerDNS) { fake.putStatus = http.StatusInternalServerError }, "failed", true, http.StatusBadGateway},
		{"unknown", func(fake *fakePowerDNS) { fake.abortPut = true }, "unknown", false, http.StatusGatewayTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.store.seedKey("xfr-key", "hmac-sha256", old, "Rotating")
			h.pdns.addKey("xfr-key", "hmac-sha256", old)
			h.pdns.set(tt.apply)
			response := h.do(http.MethodPost, "/tsig-keys/xfr-key/rotate", `{}`)
			if response.Code != tt.status || strings.Contains(response.Body.String(), "secret") {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if row, _ := h.store.key("xfr-key"); (row.Secret == old) != tt.reverted {
				t.Errorf("row secret reverted = %v, want %v", row.Secret == old, tt.reverted)
			}
			_, outcomes, _ := h.store.snapshot()
			if writes := h.pdns.writes(); len(writes) != 1 || len(outcomes) != 1 || outcomes[0].Result != tt.result {
				t.Errorf("writes = %v, outcomes = %+v", writes, outcomes)
			}
		})
	}
}

func TestTSIGRevealCommitsAuditBeforeReadingStoredSecret(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c3RvcmVkLXNlY3JldA==", "Managed")
	// PowerDNS drifted; reveal returns the stored secret without asking it.
	h.pdns.addKey("xfr-key", "hmac-sha256", "ZHJpZnRlZA==")
	response := h.do(http.MethodPost, "/tsig-keys/XFR-KEY/reveal", "")
	secret := decodeTSIGResponse[api.TSIGKeySecret](t, response, http.StatusOK)
	if secret.Secret != "c3RvcmVkLXNlY3JldA==" || secret.Id != "xfr-key." || secret.Name != "xfr-key" || secret.Algorithm != "hmac-sha256" {
		t.Fatalf("secret = %+v", secret)
	}
	events := h.events.snapshot()
	audit := slices.Index(events, "audit dans.tsig_key.reveal committed")
	read := slices.Index(events, "store read xfr-key.")
	if audit < 0 || read < 0 || audit > read {
		t.Errorf("event order = %v", events)
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Target != "primary:xfr-key." {
		t.Errorf("audits = %+v", audits)
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("reveal reached PowerDNS: %v", seen)
	}
	assertNoSecretInTSIGAudit(t, h, secret.Secret)
}

func TestTSIGRevealOfKeyThatIsNotManagedRecordsNoEvent(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	for _, key := range []string{"legacy", "missing"} {
		if response := h.do(http.MethodPost, "/tsig-keys/"+key+"/reveal", ""); response.Code != http.StatusNotFound {
			t.Errorf("reveal %s = %d %s, want 404", key, response.Code, response.Body.String())
		}
	}
	if _, _, audits := h.store.snapshot(); len(audits) != 0 {
		t.Errorf("audits = %+v", audits)
	}
}

func TestTSIGRevealFailsClosedWhenAuditIsUnavailable(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.set(func(store *tsigStoreStub) { store.revealErr = database.ErrAuditUnavailable })
	response := h.do(http.MethodPost, "/tsig-keys/xfr-key/reveal", "")
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "c2VjcmV0") {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	if slices.Contains(h.events.snapshot(), "store read xfr-key.") {
		t.Error("secret read without audit")
	}
}

func TestTSIGTransferKeysReportManagedUnmanagedAndMissingValues(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addKey("legacy", "hmac-sha512", "bGVnYWN5")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Secondary")
	h.store.seedKey("gone-key", "hmac-sha256", "Z29uZQ==", "Removed directly")
	h.store.seedAttachment("a.example.", "xfr-key")
	h.store.seedAttachment("a.example.", "gone-key")
	h.pdns.addZone("a.example.")
	// Written as the PowerDNS-compatible metadata route would.
	h.pdns.set(func(fake *fakePowerDNS) { fake.metadata["a.example."] = []string{"XFR-KEY", "Legacy.", "Ghost-Key."} })

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if list.ZoneId != "a.example." || len(list.Items) != 4 {
		t.Fatalf("list = %+v", list)
	}
	managed, legacy, ghost, missing := list.Items[0], list.Items[1], list.Items[2], list.Items[3]
	if managed.Value != "XFR-KEY" || managed.Status != "managed" || nullableValue[api.NullableString](t, managed.KeyId) != "xfr-key." ||
		nullableValue[api.NullableString](t, managed.Description) != "Secondary" || nullableValue[api.NullableString](t, managed.DetachId) != "xfr-key." {
		t.Errorf("managed = %+v", managed)
	}
	if legacy.Status != "unmanaged" || nullableValue[api.NullableString](t, legacy.Algorithm) != "hmac-sha512" || !legacy.Description.IsNull() ||
		nullableValue[api.NullableString](t, legacy.DetachId) != "legacy." {
		t.Errorf("legacy = %+v", legacy)
	}
	if ghost.Value != "Ghost-Key." || ghost.Status != "unmanaged" || !ghost.KeyId.IsNull() || nullableValue[api.NullableString](t, ghost.DetachId) != "ghost-key." {
		t.Errorf("ghost = %+v", ghost)
	}
	if missing.Value != "gone-key" || missing.Status != "missing_upstream" || nullableValue[api.NullableString](t, missing.DetachId) != "gone-key." {
		t.Errorf("missing = %+v", missing)
	}
	if response := h.do(http.MethodGet, "/zones/missing.example./transfer-keys", ""); response.Code != http.StatusNotFound {
		t.Errorf("missing zone = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("listing wrote upstream: %v", writes)
	}
}

func TestTSIGAttachMergesBesideUnmanagedValuesInOneAuditedWrite(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.", "legacy")

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/XFR-KEY", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"legacy", "xfr-key"}) {
		t.Errorf("metadata = %v", got)
	}
	if len(list.Items) != 2 || list.Items[0].Status != "unmanaged" || list.Items[1].Status != "managed" {
		t.Errorf("list = %+v", list.Items)
	}
	if got := h.store.attached(); !slices.Equal(got, []string{"a.example./xfr-key."}) {
		t.Errorf("attachments = %v", got)
	}
	if writes := h.pdns.writes(); !slices.Equal(writes, []string{"PUT /zones/a.example./metadata/TSIG-ALLOW-AXFR"}) {
		t.Errorf("writes = %v", writes)
	}
	intents, outcomes, _ := h.store.snapshot()
	if len(intents) != 1 || intents[0].Action != "dans.zone_transfer_key.attach" || intents[0].TargetKind != "powerdns_zone" ||
		intents[0].TargetID != "primary:a.example." || intents[0].Details["tsig_key_id"] != "xfr-key." {
		t.Errorf("intents = %+v", intents)
	}
	if len(outcomes) != 1 || outcomes[0].Result != "succeeded" || *outcomes[0].ResponseCode != http.StatusOK {
		t.Errorf("outcomes = %+v", outcomes)
	}
}

func TestTSIGTransferChangeReportsAppliedWriteWhenStoreReadsFailAfterIt(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.", "legacy")
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.afterServe = func(method, _ string) {
			if method != http.MethodGet {
				h.store.set(func(store *tsigStoreStub) { store.listErr = database.ErrAuditUnavailable })
			}
		}
	})

	attached := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
	if len(attached.Items) != 2 || attached.Items[0].Status != "unmanaged" || attached.Items[1].Status != "managed" {
		t.Errorf("attach list = %+v", attached.Items)
	}
	h.store.set(func(store *tsigStoreStub) { store.listErr = nil })
	detached := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
	if len(detached.Items) != 1 || detached.Items[0].Value != "legacy" || detached.Items[0].Status != "unmanaged" {
		t.Errorf("detach list = %+v", detached.Items)
	}
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"legacy"}) {
		t.Errorf("metadata = %v", got)
	}
}

func TestTSIGAttachRefusesUnmanagedKeysAndSkipsUnchangedLists(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.", "XFR-KEY.")

	for _, key := range []string{"legacy", "missing"} {
		if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/"+key, ""); response.Code != http.StatusConflict {
			t.Errorf("attach %s = %d, want 409", key, response.Code)
		}
	}
	// PowerDNS already lists the key: the attachment is recorded, not written.
	first := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
	repeated := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
	for _, list := range []api.ZoneTransferKeyList{first, repeated} {
		if len(list.Items) != 1 || list.Items[0].Value != "XFR-KEY." || list.Items[0].Status != "managed" {
			t.Errorf("attach list = %+v", list.Items)
		}
	}
	if got := h.store.attached(); !slices.Equal(got, []string{"a.example./xfr-key."}) {
		t.Errorf("attachments = %v", got)
	}
	if response := h.do(http.MethodDelete, "/zones/a.example./transfer-keys/never-attached", ""); response.Code != http.StatusOK {
		t.Errorf("no-op detach = %d", response.Code)
	}
	intents, _, audits := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 {
		t.Errorf("unchanged lists wrote %v with intents %v", writes, intents)
	}
	if len(audits) != 1 || audits[0].Action != "dans.zone_transfer_key.record" {
		t.Errorf("audits = %+v", audits)
	}
}

func TestTSIGDetachPreservesOtherValuesWithoutRecordingUnmanagedOnes(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.pdns.addKey("second", "hmac-sha256", "c2Vjb25k")
	h.store.seedKey("second", "hmac-sha256", "c2Vjb25k", "Managed")
	h.store.seedAttachment("a.example.", "second")
	h.pdns.addZone("a.example.", "first", "ghost", "Second.")

	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/first", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"ghost", "Second."}) {
		t.Errorf("after detaching an unmanaged key = %v", got)
	}
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/GHOST.", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"Second."}) {
		t.Errorf("after detaching a deleted key = %v", got)
	}
	if _, recorded := h.store.key("first"); recorded {
		t.Error("detach recorded an unmanaged key")
	}
	emptied := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/second", ""), http.StatusOK)
	if len(emptied.Items) != 0 || h.pdns.transferValues("a.example.") != nil || len(h.store.attached()) != 0 {
		t.Errorf("emptied list = %+v, metadata %v, attachments %v", emptied.Items, h.pdns.transferValues("a.example."), h.store.attached())
	}
	writes := h.pdns.writes()
	if len(writes) != 3 || writes[2] != "DELETE /zones/a.example./metadata/TSIG-ALLOW-AXFR" {
		t.Errorf("writes = %v", writes)
	}
	intents, outcomes, _ := h.store.snapshot()
	if len(intents) != 3 || intents[1].Action != "dans.zone_transfer_key.detach" || intents[1].Details["tsig_key_id"] != "ghost." || len(outcomes) != 3 {
		t.Errorf("intents = %+v, outcomes = %+v", intents, outcomes)
	}
}

func TestTSIGDetachForgetsAttachmentPowerDNSNoLongerLists(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.seedAttachment("a.example.", "xfr-key")
	h.store.seedAttachment("gone.example.", "xfr-key")
	h.pdns.addZone("a.example.", "legacy")

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
	if len(list.Items) != 1 || list.Items[0].Value != "legacy" {
		t.Errorf("list = %+v", list.Items)
	}
	// The zone itself is gone from PowerDNS.
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/gone.example./transfer-keys/xfr-key", ""), http.StatusOK)
	if got := h.store.attached(); len(got) != 0 {
		t.Errorf("attachments = %v", got)
	}
	intents, _, audits := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || len(audits) != 2 || audits[0].Action != "dans.zone_transfer_key.forget" {
		t.Errorf("writes %v, intents %v, audits %+v", writes, intents, audits)
	}
}

func TestTSIGDetachIDTargetsTheLiteralValue(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("my_key", "hmac-sha256", "bXlrZXk=")
	h.pdns.addZone("a.example.")
	h.pdns.set(func(fake *fakePowerDNS) { fake.metadata["a.example."] = []string{"my_key", "my=5Fkey", "bad..value"} })

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if len(list.Items) != 3 {
		t.Fatalf("list = %+v", list.Items)
	}
	live, literal, invalid := list.Items[0], list.Items[1], list.Items[2]
	if live.Status != "unmanaged" || nullableValue[api.NullableString](t, live.KeyId) != "my=5Fkey." || nullableValue[api.NullableString](t, live.DetachId) != "my=5Fkey." {
		t.Errorf("live = %+v", live)
	}
	if literal.Status != "unmanaged" || !literal.KeyId.IsNull() || nullableValue[api.NullableString](t, literal.DetachId) != "my=3D5fkey." {
		t.Errorf("literal = %+v", literal)
	}
	if invalid.Status != "unmanaged" || !invalid.DetachId.IsNull() {
		t.Errorf("invalid = %+v", invalid)
	}

	detachID := string(nullableValue[api.NullableString](t, literal.DetachId))
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/"+url.PathEscape(detachID), ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"my_key", "bad..value"}) {
		t.Errorf("after detaching the literal value = %v, want the live key kept", got)
	}
}

func TestTSIGTransferKeysRejectMalformedMetadata(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"{}", `{"kind":"TSIG-ALLOW-AXFR","metadata":["other",null],"type":"Metadata"}`} {
		h := newTSIGHarness(t, time.Second)
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
		h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
		h.pdns.addZone("a.example.", "other")
		h.pdns.set(func(fake *fakePowerDNS) { fake.rawMetadata["a.example."] = body })
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			path := "/zones/a.example./transfer-keys"
			if method != http.MethodGet {
				path += "/xfr-key"
			}
			if response := h.do(method, path, ""); response.Code != http.StatusBadGateway {
				t.Errorf("%s with %s = %d, want 502; body=%s", method, body, response.Code, response.Body.String())
			}
		}
		if writes := h.pdns.writes(); len(writes) != 0 || len(h.store.attached()) != 0 {
			t.Errorf("malformed metadata %s led to writes %v or attachments %v", body, writes, h.store.attached())
		}
	}
}

func TestTSIGTransferWritesFailClosedAndAreNotRetried(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.store.seedKey("first", "hmac-sha256", "Zmlyc3Q=", "Managed")
	h.pdns.addZone("a.example.")
	h.store.set(func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
	if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/first", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("attach without intent = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 || len(h.store.attached()) != 0 {
		t.Errorf("write %v or attachment %v without intent", writes, h.store.attached())
	}

	h.store.set(func(store *tsigStoreStub) { store.intentErr = nil })
	h.pdns.set(func(fake *fakePowerDNS) { fake.writeStatus = http.StatusInternalServerError })
	if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/first", ""); response.Code != http.StatusBadGateway {
		t.Errorf("rejected attach = %d", response.Code)
	}
	_, outcomes, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 1 || len(outcomes) != 1 || outcomes[0].Result != "failed" || len(h.store.attached()) != 0 {
		t.Errorf("writes = %v, outcomes = %+v, attachments %v", writes, outcomes, h.store.attached())
	}
}

func TestTSIGDeleteDetachesEveryZoneThenDeletesTheKey(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
	h.store.seedAttachment("a.example.", "xfr-key")
	h.store.seedAttachment("b.example.", "xfr-key")
	h.pdns.addZone("b.example.", "XFR-KEY.")
	h.pdns.addZone("a.example.", "legacy", "xfr-key")
	h.pdns.addZone("c.example.", "legacy")

	deleted := decodeTSIGResponse[api.TSIGKeyDeleted](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), http.StatusOK)
	if deleted.Id != "xfr-key." || deleted.Status != "managed" || len(deleted.Detached) != 2 || deleted.Detached[0].Id != "a.example." || deleted.Detached[1].Id != "b.example." {
		t.Errorf("deleted = %+v", deleted)
	}
	if !slices.Equal(h.pdns.transferValues("a.example."), []string{"legacy"}) || h.pdns.transferValues("b.example.") != nil || h.pdns.hasKey("xfr-key") {
		t.Errorf("a %v, b %v, key present %v", h.pdns.transferValues("a.example."), h.pdns.transferValues("b.example."), h.pdns.hasKey("xfr-key"))
	}
	if _, kept := h.store.key("xfr-key"); kept || len(h.store.attached()) != 0 {
		t.Errorf("records survived: key %v, attachments %v", kept, h.store.attached())
	}
	want := []string{"PUT /zones/a.example./metadata/TSIG-ALLOW-AXFR", "DELETE /zones/b.example./metadata/TSIG-ALLOW-AXFR", "DELETE /tsigkeys/xfr-key."}
	if writes := h.pdns.writes(); !slices.Equal(writes, want) {
		t.Errorf("writes = %v", writes)
	}
	intents, outcomes, _ := h.store.snapshot()
	var actions []string
	for _, intent := range intents {
		actions = append(actions, intent.Action+" "+intent.TargetID)
	}
	if !slices.Equal(actions, []string{"dans.zone_transfer_key.detach primary:a.example.", "dans.zone_transfer_key.detach primary:b.example.", "dans.tsig_key.delete primary:xfr-key."}) || len(outcomes) != 3 {
		t.Errorf("intents = %v, outcomes = %+v", actions, outcomes)
	}
}

func TestTSIGDeleteStopsAtFirstFailureAndReportsDetachedZones(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		apply  func(*fakePowerDNS)
		status int
	}{
		{"second zone write fails", func(fake *fakePowerDNS) { fake.failWrites["b.example."] = http.StatusInternalServerError }, http.StatusBadGateway},
		{"key deletion outcome unknown", func(fake *fakePowerDNS) { fake.abortDelete = true }, http.StatusGatewayTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
			h.pdns.addZone("a.example.", "xfr-key")
			h.pdns.addZone("b.example.", "xfr-key")
			h.pdns.set(tt.apply)
			failure := decodeTSIGResponse[api.TSIGKeyDeleteFailed](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), tt.status)
			if tt.status == http.StatusBadGateway {
				if len(deref(failure.Detached)) != 1 || deref(failure.Detached)[0].Id != "a.example." || len(deref(failure.Failed)) != 1 || deref(failure.Failed)[0].Id != "b.example." || failure.Error == "" {
					t.Errorf("failure = %+v", failure)
				}
				if !h.pdns.hasKey("xfr-key") || !slices.Equal(h.pdns.transferValues("b.example."), []string{"xfr-key"}) {
					t.Error("key deleted or second zone changed after a detach failure")
				}
				if _, kept := h.store.key("xfr-key"); !kept {
					t.Error("managed key removed after a detach failure")
				}
				if writes := h.pdns.writes(); len(writes) != 2 {
					t.Errorf("writes = %v, want two detaches and no retry", writes)
				}
			} else if len(deref(failure.Detached)) != 2 || len(deref(failure.Failed)) != 0 {
				t.Errorf("failure = %+v", failure)
			}
			if h.pdns.transferValues("a.example.") != nil {
				t.Error("first detach was rolled back")
			}
		})
	}
}

func TestTSIGDeleteRefusedAfterPartialProgressReportsUnavailable(t *testing.T) {
	t.Parallel()
	afterFirstDetach := func(h *tsigHarness, apply func()) {
		h.pdns.set(func(fake *fakePowerDNS) {
			fake.afterServe = func(method, path string) {
				if method != http.MethodGet && strings.Contains(path, "a.example.") {
					apply()
				}
			}
		})
	}
	for _, tt := range []struct {
		name   string
		fail   func(*tsigHarness)
		failed []string
		writes int
	}{
		{"next zone read fails", func(h *tsigHarness) {
			afterFirstDetach(h, func() {
				h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["b.example."] = http.StatusInternalServerError })
			})
		}, []string{"b.example."}, 1},
		{"key deletion intent cannot be stored", func(h *tsigHarness) {
			h.pdns.set(func(fake *fakePowerDNS) {
				fake.afterServe = func(method, path string) {
					if method != http.MethodGet && strings.Contains(path, "b.example.") {
						h.store.set(func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
					}
				}
			})
		}, nil, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
			h.pdns.addZone("a.example.", "xfr-key")
			h.pdns.addZone("b.example.", "xfr-key")
			tt.fail(h)
			failure := decodeTSIGResponse[api.TSIGKeyDeleteFailed](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), http.StatusServiceUnavailable)
			var failed []string
			for _, zone := range deref(failure.Failed) {
				failed = append(failed, zone.Id)
			}
			if len(deref(failure.Detached)) == 0 || deref(failure.Detached)[0].Id != "a.example." || !slices.Equal(failed, tt.failed) || failure.Error == "" {
				t.Errorf("failure = %+v", failure)
			}
			if writes := h.pdns.writes(); len(writes) != tt.writes || !h.pdns.hasKey("xfr-key") {
				t.Errorf("writes = %v, key kept = %v", writes, h.pdns.hasKey("xfr-key"))
			}
		})
	}
}

func TestTSIGDeleteUnmanagedKeyRecordsNothing(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addZone("a.example.", "other")
	deleted := decodeTSIGResponse[api.TSIGKeyDeleted](t, h.do(http.MethodDelete, "/tsig-keys/legacy", ""), http.StatusOK)
	if deleted.Status != "unmanaged" || len(deleted.Detached) != 0 || h.pdns.hasKey("legacy") {
		t.Errorf("deleted = %+v", deleted)
	}
	intents, outcomes, _ := h.store.snapshot()
	if writes := h.pdns.writes(); !slices.Equal(writes, []string{"DELETE /tsigkeys/legacy."}) || len(intents) != 1 || intents[0].Action != "dans.tsig_key.delete" || len(outcomes) != 1 {
		t.Errorf("writes %v, intents %+v, outcomes %+v", writes, intents, outcomes)
	}
	if _, recorded := h.store.key("legacy"); recorded {
		t.Error("unmanaged key was recorded")
	}
	if response := h.do(http.MethodDelete, "/tsig-keys/never-existed", ""); response.Code != http.StatusNotFound {
		t.Errorf("missing key delete = %d", response.Code)
	}
}

func TestTSIGDeleteManagedKeyAlreadyAbsentUpstream(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("gone-key", "hmac-sha256", "Z29uZQ==", "Removed directly")
	h.pdns.addZone("a.example.")
	if response := h.do(http.MethodDelete, "/tsig-keys/gone-key", ""); response.Code != http.StatusOK {
		t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
	}
	if _, kept := h.store.key("gone-key"); kept {
		t.Error("managed key survived")
	}
	_, outcomes, _ := h.store.snapshot()
	if len(outcomes) != 1 || outcomes[0].Result != "succeeded" || *outcomes[0].ResponseCode != http.StatusNotFound {
		t.Errorf("outcomes = %+v", outcomes)
	}
}

func TestTSIGDeleteFailsClosedOnMalformedScanResponses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		apply func(*fakePowerDNS)
	}{
		{"null zone list", func(fake *fakePowerDNS) { fake.rawZones = "null" }},
		{"object zone list", func(fake *fakePowerDNS) { fake.rawZones = "{}" }},
		{"null key list", func(fake *fakePowerDNS) { fake.rawKeys = "null" }},
		{"empty metadata object", func(fake *fakePowerDNS) { fake.rawMetadata["b.example."] = "{}" }},
		{"metadata of another kind", func(fake *fakePowerDNS) {
			fake.rawMetadata["b.example."] = `{"kind":"ALLOW-AXFR-FROM","metadata":[],"type":"Metadata"}`
		}},
		{"null metadata values", func(fake *fakePowerDNS) {
			fake.rawMetadata["b.example."] = `{"kind":"TSIG-ALLOW-AXFR","metadata":null,"type":"Metadata"}`
		}},
		// Go decodes a null element of a []string as "", which names no key.
		{"null metadata value", func(fake *fakePowerDNS) {
			fake.rawMetadata["b.example."] = `{"kind":"TSIG-ALLOW-AXFR","metadata":[null],"type":"Metadata"}`
		}},
		{"null metadata value beside another key", func(fake *fakePowerDNS) {
			fake.rawMetadata["b.example."] = `{"kind":"TSIG-ALLOW-AXFR","metadata":["other",null],"type":"Metadata"}`
		}},
		{"null zone list entry", func(fake *fakePowerDNS) { fake.rawZones = "[null]" }},
		{"null key list entry", func(fake *fakePowerDNS) { fake.rawKeys = "[null]" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.pdns.addZone("a.example.")
			h.pdns.addZone("b.example.", "xfr-key")
			h.pdns.set(tt.apply)
			if response := h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""); response.Code != http.StatusServiceUnavailable {
				t.Errorf("usage = %d, want 503; body=%s", response.Code, response.Body.String())
			}
			if response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""); response.Code != http.StatusServiceUnavailable {
				t.Errorf("delete = %d, want 503; body=%s", response.Code, response.Body.String())
			}
			intents, _, _ := h.store.snapshot()
			if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || !h.pdns.hasKey("xfr-key") {
				t.Errorf("deletion proceeded: writes %v intents %v", writes, intents)
			}
		})
	}
}

// driftHarness has, with the mode on:
//   - in-sync: managed, attached to a.example. and listed there
//   - missing: managed, absent from PowerDNS
//   - algorithm: managed as hmac-sha256, hmac-sha512 in PowerDNS
//   - secret: managed with a different secret than PowerDNS
//   - legacy: unmanaged, listed in a.example.
//
// and an attachment of secret to a.example. that PowerDNS does not list.
func driftHarness(t *testing.T) *tsigHarness {
	t.Helper()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("in-sync", "hmac-sha256", "aW4tc3luYw==", "Fine")
	h.store.seedKey("missing", "hmac-sha256", "bWlzc2luZw==", "Gone")
	h.store.seedKey("algorithm", "hmac-sha256", "YWxnb3JpdGht", "Wrong algorithm")
	h.store.seedKey("secret", "hmac-sha256", "c3RvcmVkLXNlY3JldA==", "Wrong secret")
	h.store.seedAttachment("a.example.", "in-sync")
	h.store.seedAttachment("a.example.", "secret")
	h.pdns.addKey("in-sync", "hmac-sha256", "aW4tc3luYw==")
	h.pdns.addKey("algorithm", "hmac-sha512", "YWxnb3JpdGht")
	h.pdns.addKey("secret", "hmac-sha256", "dXBzdHJlYW0tc2VjcmV0")
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.addZone("a.example.", "in-sync", "legacy")
	return h
}

func driftSummary(items []api.TSIGDriftItem) []string {
	summary := make([]string, len(items))
	for index, item := range items {
		key, _ := item.KeyId.Get()
		zone, _ := item.ZoneId.Get()
		summary[index] = fmt.Sprintf("%s %s %s %s", item.Kind, item.Status, key, zone)
	}
	return summary
}

func TestTSIGDriftReportsEveryDifferenceWithoutSecrets(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	response := h.do(http.MethodGet, "/tsig-keys/drift", "")
	report := decodeTSIGResponse[api.TSIGDriftReport](t, response, http.StatusOK)
	want := []string{
		"key algorithm_mismatch algorithm. ",
		"key missing_upstream missing. ",
		"key secret_mismatch secret. ",
		"key unmanaged legacy. ",
		"attachment missing_upstream secret. a.example.",
		"attachment unmanaged legacy. a.example.",
	}
	if got := driftSummary(report.Items); !slices.Equal(got, want) {
		t.Errorf("drift = %v\nwant %v", got, want)
	}
	if mismatch := report.Items[0]; nullableValue[api.NullableString](t, mismatch.UpstreamAlgorithm) != "hmac-sha512" || nullableValue[api.NullableString](t, mismatch.Algorithm) != "hmac-sha256" {
		t.Errorf("algorithm mismatch = %+v", mismatch)
	}
	for _, secret := range []string{"c3RvcmVkLXNlY3JldA==", "dXBzdHJlYW0tc2VjcmV0", "aW4tc3luYw=="} {
		if strings.Contains(response.Body.String(), secret) {
			t.Errorf("drift report exposes a secret: %s", response.Body.String())
		}
	}
	zone := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys/drift", ""), http.StatusOK)
	wantZone := []string{"key secret_mismatch secret. ", "attachment missing_upstream secret. a.example.", "attachment unmanaged legacy. a.example."}
	if got := driftSummary(zone.Items); !slices.Equal(got, wantZone) {
		t.Errorf("zone drift = %v\nwant %v", got, wantZone)
	}
	if response := h.do(http.MethodGet, "/zones/missing.example./transfer-keys/drift", ""); response.Code != http.StatusNotFound {
		t.Errorf("drift of a missing zone = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("drift wrote upstream: %v", writes)
	}
}

func TestTSIGDriftReportsAttachmentOfZoneMissingUpstream(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.seedAttachment("gone.example.", "xfr-key")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	report := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/tsig-keys/drift", ""), http.StatusOK)
	if got := driftSummary(report.Items); !slices.Equal(got, []string{"attachment missing_upstream xfr-key. gone.example."}) {
		t.Errorf("drift = %v", got)
	}
}

func TestTSIGDriftReportsUnmanagedValuesOfEveryZone(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	h.pdns.addZone("b.example.", "Legacy.", "in-sync")
	h.pdns.addZone("c.example.")
	report := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/tsig-keys/drift", ""), http.StatusOK)
	want := []string{
		"key algorithm_mismatch algorithm. ",
		"key missing_upstream missing. ",
		"key secret_mismatch secret. ",
		"key unmanaged legacy. ",
		"attachment missing_upstream secret. a.example.",
		"attachment unmanaged legacy. a.example.",
		"attachment unmanaged legacy. b.example.",
		"attachment unmanaged in-sync. b.example.",
	}
	if got := driftSummary(report.Items); !slices.Equal(got, want) {
		t.Errorf("drift = %v\nwant %v", got, want)
	}
	// Resync never changes unmanaged values, so it does not read zones
	// without a recorded attachment.
	h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["b.example."] = http.StatusInternalServerError })
	if response := h.do(http.MethodGet, "/tsig-keys/drift", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("drift with an unreadable zone = %d", response.Code)
	}
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusOK)
	if len(result.Applied) == 0 || len(result.Failed) != 0 || !result.Error.IsNull() {
		t.Errorf("resync = %+v", result)
	}
	if got := h.pdns.transferValues("b.example."); !slices.Equal(got, []string{"Legacy.", "in-sync"}) {
		t.Errorf("b.example. metadata = %v", got)
	}
}

func TestTSIGDriftReportsUnmanagedValuesOfTheRootZone(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.zones = append(fake.zones, [2]string{"=2E", "."})
		fake.metadata["=2E"] = []string{"legacy"}
	})
	report := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/tsig-keys/drift", ""), http.StatusOK)
	var root []api.TSIGDriftItem
	for _, item := range report.Items {
		if item.Kind == api.Attachment {
			root = append(root, item)
		}
	}
	if len(root) != 1 || nullableValue[api.NullableString](t, root[0].ZoneId) != "=2E" ||
		nullableValue[api.NullableString](t, root[0].ZoneName) != "." || nullableValue[api.NullableString](t, root[0].Value) != "legacy" {
		t.Errorf("attachment items = %+v", root)
	}
}

func TestTSIGDriftFailsWhenAnyReadFails(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, path string
		apply      func(*fakePowerDNS)
	}{
		{"key read", "/tsig-keys/drift", func(fake *fakePowerDNS) { fake.keyReadStatus = http.StatusInternalServerError }},
		{"zone read", "/tsig-keys/drift", func(fake *fakePowerDNS) { fake.failMetadata["a.example."] = http.StatusInternalServerError }},
		{"zone list", "/tsig-keys/drift", func(fake *fakePowerDNS) { fake.rawZones = "null" }},
		{"key list", "/zones/a.example./transfer-keys/drift", func(fake *fakePowerDNS) { fake.rawKeys = "null" }},
		{"zone metadata", "/zones/a.example./transfer-keys/drift", func(fake *fakePowerDNS) { fake.failMetadata["a.example."] = http.StatusInternalServerError }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := driftHarness(t)
			h.pdns.set(tt.apply)
			response := h.do(http.MethodGet, tt.path, "")
			if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "items") {
				t.Errorf("status = %d; body=%s", response.Code, response.Body.String())
			}
		})
	}
}

func TestTSIGZoneResyncRestoresAttachmentAndKeepsUnmanagedValues(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/zones/a.example./transfer-keys/resync", ""), http.StatusOK)
	if got := driftSummary(result.Applied); !slices.Equal(got, []string{"key secret_mismatch secret. ", "attachment missing_upstream secret. a.example."}) || len(result.Failed) != 0 || !result.Error.IsNull() {
		t.Errorf("result = %v %+v", got, result)
	}
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"in-sync", "legacy", "secret"}) {
		t.Errorf("metadata = %v", got)
	}
	if h.pdns.secretOf("secret") != "c3RvcmVkLXNlY3JldA==" || h.pdns.secretOf("legacy") != "bGVnYWN5" || h.pdns.hasKey("missing") {
		t.Error("zone resync changed keys outside its scope or unmanaged keys")
	}
	intents, _, _ := h.store.snapshot()
	if len(intents) != 2 || intents[0].Action != "dans.tsig_key.resync" || intents[1].Action != "dans.zone_transfer_key.resync" {
		t.Errorf("intents = %+v", intents)
	}
	again := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/zones/a.example./transfer-keys/resync", ""), http.StatusOK)
	if len(again.Applied) != 0 || len(h.pdns.writes()) != 2 {
		t.Errorf("second resync applied %v, writes %v", again.Applied, h.pdns.writes())
	}
	assertNoSecretInTSIGAudit(t, h, "c3RvcmVkLXNlY3JldA==")
}

func TestTSIGKeyResyncRecreatesKeysWithStoredSecrets(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusOK)
	want := []string{
		"key algorithm_mismatch algorithm. ", "key missing_upstream missing. ", "key secret_mismatch secret. ",
		"attachment missing_upstream secret. a.example.",
	}
	if got := driftSummary(result.Applied); !slices.Equal(got, want) {
		t.Errorf("applied = %v", got)
	}
	if h.pdns.secretOf("missing") != "bWlzc2luZw==" || h.pdns.algorithmOf("algorithm") != "hmac-sha256" || h.pdns.secretOf("secret") != "c3RvcmVkLXNlY3JldA==" {
		t.Error("resync did not push the stored keys")
	}
	if h.pdns.secretOf("legacy") != "bGVnYWN5" || !slices.Equal(h.pdns.transferValues("a.example."), []string{"in-sync", "legacy", "secret"}) {
		t.Error("resync changed unmanaged state")
	}
	wantWrites := []string{"PUT /tsigkeys/algorithm.", "POST /tsigkeys", "PUT /tsigkeys/secret.", "PUT /zones/a.example./metadata/TSIG-ALLOW-AXFR"}
	if writes := h.pdns.writes(); !slices.Equal(writes, wantWrites) {
		t.Errorf("writes = %v", writes)
	}
	report := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/tsig-keys/drift", ""), http.StatusOK)
	if got := driftSummary(report.Items); !slices.Equal(got, []string{"key unmanaged legacy. ", "attachment unmanaged legacy. a.example."}) {
		t.Errorf("drift after resync = %v", got)
	}
}

func TestTSIGResyncStopsAtFirstFailure(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	h.pdns.set(func(fake *fakePowerDNS) { fake.writeStatus = http.StatusInternalServerError })
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusBadGateway)
	if len(result.Applied) != 3 || len(result.Failed) != 1 || result.Failed[0].Kind != api.Attachment || nullableValue[api.NullableString](t, result.Error) == "" {
		t.Errorf("result = %+v", result)
	}
	if writes := h.pdns.writes(); len(writes) != 4 {
		t.Errorf("writes = %v, want no retry", writes)
	}

	h = driftHarness(t)
	h.pdns.set(func(fake *fakePowerDNS) { fake.putStatus = http.StatusInternalServerError })
	result = decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusBadGateway)
	if len(result.Applied) != 0 || len(result.Failed) != 1 || result.Failed[0].Status != api.TSIGDriftItemStatusAlgorithmMismatch {
		t.Errorf("first push failure result = %+v", result)
	}
	if writes := h.pdns.writes(); len(writes) != 1 {
		t.Errorf("writes = %v, want one", writes)
	}
}

func TestTSIGResyncWithNothingToApply(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.seedAttachment("a.example.", "xfr-key")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addKey("legacy", "hmac-md5", "bGVnYWN5")
	h.pdns.addZone("a.example.", "xfr-key", "legacy")
	for _, path := range []string{"/tsig-keys/resync", "/zones/a.example./transfer-keys/resync"} {
		result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, path, ""), http.StatusOK)
		if len(result.Applied) != 0 || len(result.Failed) != 0 {
			t.Errorf("%s result = %+v", path, result)
		}
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 {
		t.Errorf("writes %v, intents %v", writes, intents)
	}
}

func TestTSIGChangesTakeKeyAndZoneLocks(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.")
	h.do(http.MethodPut, "/zones/a.example./transfer-keys/XFR-KEY", "")
	h.do(http.MethodDelete, "/zones/A.Example/transfer-keys/xfr-key.", "")
	h.do(http.MethodDelete, "/zones/=61.example./transfer-keys/xfr-key", "")
	h.do(http.MethodPost, "/tsig-keys/xfr-key/rotate", `{}`)
	h.do(http.MethodDelete, "/tsig-keys/Xfr-Key", "")
	h.do(http.MethodPost, "/tsig-keys", `{"name":"New-Key","description":"New"}`)
	h.do(http.MethodPut, "/tsig-keys/NEW-KEY/description", `{"description":"Edited"}`)
	h.do(http.MethodGet, "/zones/a.example./transfer-keys", "")
	h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", "")
	h.do(http.MethodGet, "/tsig-keys/new-key", "")
	h.do(http.MethodGet, "/tsig-keys/drift", "")

	key, zone := database.TSIGKeyLock("primary", "xfr-key."), database.TSIGZoneLock("primary", "a.example.")
	created := database.TSIGKeyLock("primary", "new-key.")
	// Attach, two detaches, rotate, delete, create, describe; reads take no
	// lock. The fake knows a.example. only by its exact ID, so both detaches
	// leave the key attached and the delete locks the zone its scan finds.
	want := [][]database.TSIGLock{{key, zone}, {key, zone}, {key, zone}, {key}, {key, zone}, {created}, {created}}
	if got := h.store.requestedLocks(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("locks = %v, want %v", got, want)
	}
	if database.TSIGKeyLock("primary", "a.example.") == zone || database.TSIGZoneLock("other", "a.example.") == zone {
		t.Error("key, zone, and upstream must not share locks")
	}
}

// A key delete locks every zone that records an attachment of the key, even
// one PowerDNS no longer lists it in, and refuses when a zone starts recording
// one before the locks are held.
func TestTSIGDeleteLocksZonesWithRecordedAttachments(t *testing.T) {
	t.Parallel()
	key, zone := database.TSIGKeyLock("primary", "xfr-key."), database.TSIGZoneLock("primary", "a.example.")
	t.Run("recorded only", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, time.Second)
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
		h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
		h.pdns.addZone("a.example.")
		h.store.seedAttachment("a.example.", "xfr-key")
		if response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""); response.Code != http.StatusOK {
			t.Fatalf("delete = %d %s", response.Code, response.Body.String())
		}
		if got, want := h.store.requestedLocks(), [][]database.TSIGLock{{key, zone}}; !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("locks = %v, want %v", got, want)
		}
		if attached := h.store.attached(); len(attached) != 0 {
			t.Errorf("attachments = %v, want none", attached)
		}
	})
	t.Run("recorded meanwhile", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, time.Second)
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
		h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
		h.pdns.addZone("a.example.")
		var once sync.Once
		h.store.onLock = func() { once.Do(func() { h.store.seedAttachment("a.example.", "xfr-key") }) }
		response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", "")
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "attached to another zone meanwhile") {
			t.Fatalf("delete = %d %s, want 409", response.Code, response.Body.String())
		}
		if writes := h.pdns.writes(); len(writes) != 0 || !h.pdns.hasKey("xfr-key") {
			t.Errorf("writes = %v, key present %v", writes, h.pdns.hasKey("xfr-key"))
		}
		if _, ok := h.store.key("xfr-key"); !ok {
			t.Error("the refused delete removed the managed key")
		}
	})
}

func TestTSIGResyncLocksRecordedKeysBeforeZones(t *testing.T) {
	t.Parallel()
	h := driftHarness(t)
	h.do(http.MethodPost, "/tsig-keys/resync", "")
	h.do(http.MethodPost, "/zones/a.example./transfer-keys/resync", "")
	lock, zone := func(name string) database.TSIGLock { return database.TSIGKeyLock("primary", name) }, database.TSIGZoneLock("primary", "a.example.")
	want := [][]database.TSIGLock{
		{lock("algorithm."), lock("in-sync."), lock("missing."), lock("secret."), zone},
		{lock("in-sync."), lock("secret."), zone},
	}
	if got := h.store.requestedLocks(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("locks = %v, want %v", got, want)
	}
}

func TestTSIGLockUnavailableFailsWithoutUpstreamWrites(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Kept")
	h.pdns.addZone("a.example.", "xfr-key")
	h.store.set(func(store *tsigStoreStub) {
		store.lockErr = fmt.Errorf("%w: lock timeout", database.ErrTSIGLockUnavailable)
	})
	for _, request := range [][3]string{
		{http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/tsig-keys/xfr-key", ""},
		{http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
		{http.MethodPut, "/tsig-keys/xfr-key/description", `{"description":"Edited"}`},
		{http.MethodPost, "/tsig-keys/xfr-key/rotate", `{}`},
		{http.MethodPost, "/tsig-keys/resync", ""},
		{http.MethodPost, "/zones/a.example./transfer-keys/resync", ""},
	} {
		response := h.do(request[0], request[1], request[2])
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "another TSIG change is in progress") {
			t.Errorf("%s %s = %d %s", request[0], request[1], response.Code, response.Body.String())
		}
	}
	intents, _, audits := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || len(audits) != 0 {
		t.Errorf("PowerDNS writes %v, intents %v, audits %v without a lock", writes, intents, audits)
	}
	if row, _ := h.store.key("xfr-key"); row.Description != "Kept" || row.Secret != "c2VjcmV0" {
		t.Errorf("managed key changed without a lock: %+v", row)
	}
	if _, created := h.store.key("new-key"); created {
		t.Error("key created without a lock")
	}
}

func TestTSIGConcurrentDetachesFromOneZoneBothApply(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addZone("a.example.", "first", "second")
	detach := func(key string) func() int {
		return func() int { return h.do(http.MethodDelete, "/zones/a.example./transfer-keys/"+key, "").Code }
	}
	first, second := overlapTSIGChanges(t, h.pdns, func() bool { return h.store.lockWaiters.Load() > 0 }, detach("first"), detach("second"))
	if first != http.StatusOK || second != http.StatusOK {
		t.Fatalf("detach statuses = %d, %d", first, second)
	}
	if got := h.pdns.transferValues("a.example."); got != nil {
		t.Errorf("TSIG-ALLOW-AXFR = %v, want both detachments applied", got)
	}
}

// The attach holds the key and zone locks while its write is paused; the
// delete scanned before the attach wrote, so it locked only the key, and its
// rescan under the lock finds a zone it does not hold.
func TestTSIGDeleteRacingAttachNeverLeavesADanglingReference(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addZone("a.example.")
	attach := func() int { return h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", "").Code }
	remove := func() int { return h.do(http.MethodDelete, "/tsig-keys/xfr-key", "").Code }
	// The attach records its attachment before its PowerDNS write, so the
	// delete locks the zone too, waits, and then detaches the key from it.
	attached, deleted := overlapTSIGChanges(t, h.pdns, func() bool { return h.store.lockWaiters.Load() > 0 }, attach, remove)
	if attached != http.StatusOK || deleted != http.StatusOK {
		t.Errorf("attach = %d, delete = %d, want 200 and 200", attached, deleted)
	}
	if h.pdns.hasKey("xfr-key") || len(h.pdns.transferValues("a.example.")) != 0 {
		t.Errorf("key present %v, TSIG-ALLOW-AXFR %v", h.pdns.hasKey("xfr-key"), h.pdns.transferValues("a.example."))
	}
}

func TestTSIGUsageReportsEveryReferencingZone(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("b.example.", "XFR-KEY.")
	h.pdns.addZone("a.example.", "other", "xfr-key")
	h.pdns.addZone("c.example.", "other")
	h.pdns.addZone("d.example.")

	usage := decodeTSIGResponse[api.TSIGKeyUsage](t, h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""), http.StatusOK)
	if usage.Id != "xfr-key." || usage.Name != "xfr-key" || len(usage.Zones) != 2 || usage.Zones[0].Id != "a.example." || usage.Zones[1].Id != "b.example." {
		t.Errorf("usage = %+v", usage)
	}
}

func TestTSIGUsageFailsClosedOnIncompleteScan(t *testing.T) {
	t.Parallel()
	t.Run("failed zone read", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, time.Second)
		h.pdns.addZone("a.example.")
		h.pdns.addZone("b.example.")
		h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["b.example."] = http.StatusInternalServerError })
		if response := h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""); response.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d; body=%s", response.Code, response.Body.String())
		}
	})
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		h := newTSIGHarness(t, 150*time.Millisecond)
		h.pdns.addZone("a.example.")
		h.pdns.set(func(fake *fakePowerDNS) { fake.metadataDelay = 3 * time.Second })
		started := time.Now()
		if response := h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""); response.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d; body=%s", response.Code, response.Body.String())
		}
		if elapsed := time.Since(started); elapsed > 2*time.Second {
			t.Errorf("scan ignored its deadline: %s", elapsed)
		}
	})
}

func TestTSIGReferenceScanBoundsConcurrentReads(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	for index := range 40 {
		h.pdns.addZone(fmt.Sprintf("z%02d.example.", index))
	}
	h.pdns.set(func(fake *fakePowerDNS) { fake.metadataDelay = 20 * time.Millisecond })
	usage := decodeTSIGResponse[api.TSIGKeyUsage](t, h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", ""), http.StatusOK)
	if len(usage.Zones) != 0 {
		t.Errorf("zones = %+v", usage.Zones)
	}
	if peak := h.pdns.peakInflight(); peak > tsigScanConcurrency || peak < 2 {
		t.Errorf("peak concurrent metadata reads = %d, want 2..%d", peak, tsigScanConcurrency)
	}
}

// assertNoSecretInTSIGAudit checks the audit intents, outcomes, and events;
// managed key rows hold the secret by design.
func assertNoSecretInTSIGAudit(t *testing.T, h *tsigHarness, secret string) {
	t.Helper()
	intents, outcomes, audits := h.store.snapshot()
	for name, value := range map[string]any{"intents": intents, "outcomes": outcomes, "audits": audits} {
		encoded, _ := json.Marshal(value)
		if strings.Contains(fmt.Sprintf("%#v", value), secret) || strings.Contains(string(encoded), secret) {
			t.Errorf("%s contain the TSIG secret", name)
		}
	}
}

func TestTSIGTransferChangeSendsNoUpstreamReadAfterItsWrite(t *testing.T) {
	t.Parallel()
	for _, attach := range []bool{true, false} {
		t.Run(fmt.Sprintf("attach=%v", attach), func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("legacy", "hmac-sha256", "bGVnYWN5")
			h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
			h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
			method, want := http.MethodPut, []string{"legacy", "xfr-key"}
			if attach {
				h.pdns.addZone("a.example.", "legacy")
			} else {
				method, want = http.MethodDelete, []string{"legacy"}
				h.pdns.addZone("a.example.", "legacy", "xfr-key")
				h.store.seedAttachment("a.example.", "xfr-key")
			}
			// Any key list read after the write would fail.
			h.pdns.set(func(fake *fakePowerDNS) {
				fake.afterServe = func(method, _ string) {
					if method != http.MethodGet {
						fake.set(func(fake *fakePowerDNS) { fake.rawKeys = "null" })
					}
				}
			})
			list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(method, "/zones/a.example./transfer-keys/xfr-key", ""), http.StatusOK)
			if got := h.pdns.transferValues("a.example."); !slices.Equal(got, want) {
				t.Errorf("metadata = %v, want %v", got, want)
			}
			if len(list.Items) != len(want) || list.Items[0].Status != "unmanaged" || nullableValue[api.NullableString](t, list.Items[0].KeyId) != "legacy." {
				t.Errorf("list = %+v", list.Items)
			}
			if attach && list.Items[1].Status != "managed" {
				t.Errorf("attached item = %+v", list.Items[1])
			}
			seen := h.pdns.seen()
			if last := seen[len(seen)-1]; strings.HasPrefix(last, http.MethodGet+" ") {
				t.Errorf("upstream requests = %v, want the write last", seen)
			}
		})
	}
}

func TestTSIGDeleteSkipsZoneDeletedAfterTheScan(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Retiring")
	h.store.seedAttachment("a.example.", "xfr-key")
	h.store.seedAttachment("b.example.", "xfr-key")
	h.pdns.addZone("a.example.", "xfr-key")
	h.pdns.addZone("b.example.", "xfr-key")
	var reads atomic.Int32
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.afterServe = func(method, path string) {
			// Both reference scans have read the zone; it is deleted before
			// the detach reads it again.
			if method == http.MethodGet && path == "/zones/a.example./metadata/TSIG-ALLOW-AXFR" && reads.Add(1) == 2 {
				fake.set(func(fake *fakePowerDNS) {
					fake.zones = slices.DeleteFunc(fake.zones, func(zone [2]string) bool { return zone[0] == "a.example." })
					delete(fake.metadata, "a.example.")
				})
			}
		}
	})
	deleted := decodeTSIGResponse[api.TSIGKeyDeleted](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), http.StatusOK)
	if len(deleted.Detached) != 1 || deleted.Detached[0].Id != "b.example." {
		t.Errorf("deleted = %+v", deleted)
	}
	if h.pdns.hasKey("xfr-key") || h.pdns.transferValues("b.example.") != nil {
		t.Error("key or its last zone value survived")
	}
	if _, kept := h.store.key("xfr-key"); kept || len(h.store.attached()) != 0 {
		t.Errorf("records survived: key %v, attachments %v", kept, h.store.attached())
	}
	if writes := h.pdns.writes(); !slices.Equal(writes, []string{"DELETE /zones/b.example./metadata/TSIG-ALLOW-AXFR", "DELETE /tsigkeys/xfr-key."}) {
		t.Errorf("writes = %v", writes)
	}
}

func TestTSIGKeyResyncStopsAtAttachmentOfZoneMissingUpstream(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.seedAttachment("gone.example.", "xfr-key")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	response := h.do(http.MethodPost, "/tsig-keys/resync", "")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "zone gone.example. no longer exists in PowerDNS") {
		t.Errorf("resync = %d %s, want 409 naming the missing zone", response.Code, response.Body.String())
	}

	h = newTSIGHarness(t, time.Second)
	h.store.seedKey("missing", "hmac-sha256", "bWlzc2luZw==", "Gone")
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.store.seedAttachment("gone.example.", "xfr-key")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	// The refusal comes after a push was applied, so the progress body is
	// returned, but nothing reached PowerDNS for the failed item: not 502.
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/tsig-keys/resync", ""), http.StatusConflict)
	if got := driftSummary(result.Applied); !slices.Equal(got, []string{"key missing_upstream missing. "}) {
		t.Errorf("applied = %v", got)
	}
	if got := driftSummary(result.Failed); !slices.Equal(got, []string{"attachment missing_upstream xfr-key. gone.example."}) ||
		!strings.Contains(nullableValue[api.NullableString](t, result.Error), "no longer exists in PowerDNS") {
		t.Errorf("failed = %v, error %+v", got, result.Error)
	}
	if writes := h.pdns.writes(); !slices.Equal(writes, []string{"POST /tsigkeys"}) {
		t.Errorf("writes = %v", writes)
	}
}

func TestTSIGRootZoneTakesManagedTransferKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seedKey("xfr-key", "hmac-sha256", "c2VjcmV0", "Managed")
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.zones = append(fake.zones, [2]string{"=2E", "."})
		fake.metadata["=2E"] = []string{"legacy"}
	})

	attached := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/=2E/transfer-keys/xfr-key", ""), http.StatusOK)
	if len(attached.Items) != 2 || attached.Items[1].Value != "xfr-key" || attached.Items[1].Status != "managed" {
		t.Errorf("attach list = %+v", attached.Items)
	}
	if got := h.pdns.transferValues("=2E"); !slices.Equal(got, []string{"legacy", "xfr-key"}) {
		t.Errorf("root zone metadata = %v", got)
	}
	report := decodeTSIGResponse[api.TSIGDriftReport](t, h.do(http.MethodGet, "/zones/=2E/transfer-keys/drift", ""), http.StatusOK)
	if got := driftSummary(report.Items); !slices.Equal(got, []string{"attachment unmanaged legacy. =2E"}) {
		t.Errorf("root zone drift = %v, want only the unmanaged value", got)
	}

	h.pdns.set(func(fake *fakePowerDNS) { fake.metadata["=2E"] = []string{"legacy"} })
	result := decodeTSIGResponse[api.TSIGResyncResult](t, h.do(http.MethodPost, "/zones/=2E/transfer-keys/resync", ""), http.StatusOK)
	if got := driftSummary(result.Applied); !slices.Equal(got, []string{"attachment missing_upstream xfr-key. =2E"}) || len(result.Failed) != 0 ||
		nullableValue[api.NullableString](t, result.Applied[0].ZoneName) != "." {
		t.Errorf("root zone resync = %v %+v", got, result)
	}
	if got := h.pdns.transferValues("=2E"); !slices.Equal(got, []string{"legacy", "xfr-key"}) {
		t.Errorf("root zone metadata after resync = %v", got)
	}

	detached := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/=2E/transfer-keys/xfr-key", ""), http.StatusOK)
	if len(detached.Items) != 1 || detached.Items[0].Value != "legacy" {
		t.Errorf("detach list = %+v", detached.Items)
	}
	if got := h.pdns.transferValues("=2E"); !slices.Equal(got, []string{"legacy"}) {
		t.Errorf("root zone metadata after detach = %v", got)
	}
}
