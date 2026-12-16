package httpserver

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
)

const otherIdentityID = "00000000-0000-4000-8000-000000000099"

func nullableValue[T any](t *testing.T, value interface{ Get() (T, error) }) T {
	t.Helper()
	got, err := value.Get()
	if err != nil {
		t.Fatalf("nullable value is null: %v", err)
	}
	return got
}

func TestTSIGListMergesDescribedUndescribedAndOrphanedKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("alpha", "hmac-sha256", "YWxwaGE=")
	h.pdns.addKey("Bravo", "hmac-sha512", "YnJhdm8=")
	h.store.seed("alpha.", "alpha", "Secondary A", testIdentityID)
	h.store.seed("charlie.", "charlie", "Deleted outside DANS", otherIdentityID)

	page := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys", ""), http.StatusOK)
	if len(page.Items) != 3 || page.NextCursor.IsSpecified() && !page.NextCursor.IsNull() {
		t.Fatalf("page = %+v", page)
	}
	for index, want := range []struct{ id, status string }{{"alpha.", "described"}, {"bravo.", "undescribed"}, {"charlie.", "orphaned"}} {
		item := page.Items[index]
		if item.Id != want.id || string(item.Status) != want.status {
			t.Errorf("item %d = %s %s, want %s %s", index, item.Id, item.Status, want.id, want.status)
		}
	}
	if got := nullableValue[api.NullableString](t, page.Items[0].Description); got != "Secondary A" {
		t.Errorf("description = %q", got)
	}
	if got := nullableValue[api.NullableResourceID](t, page.Items[0].DescriptionCreatedBy); got.String() != testIdentityID {
		t.Errorf("created by = %s", got)
	}
	if !page.Items[1].Description.IsNull() || nullableValue[api.NullableString](t, page.Items[1].Algorithm) != "hmac-sha512" {
		t.Errorf("undescribed item = %+v", page.Items[1])
	}
	if !page.Items[2].Algorithm.IsNull() {
		t.Errorf("orphan algorithm = %+v", page.Items[2].Algorithm)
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
	h.pdns.addKey("zeta", "hmac-sha256", "emV0YQ==")

	filtered := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys?limit=2&name_prefix=ZE", ""), http.StatusOK)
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
		page := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, path, ""), http.StatusOK)
		for _, item := range page.Items {
			seen = append(seen, item.Id)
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
	want := []string{"k00.", "k01.", "k02.", "k03.", "k04.", "k05."}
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
	seen := 0
	cursor := ""
	for range len(names) + 1 {
		path := tsigBase + "/tsig-keys?limit=1"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		response := httptest.NewRecorder()
		validated.ServeHTTP(response, operatorRequest(http.MethodGet, path, nil))
		page := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, response, http.StatusOK)
		seen += len(page.Items)
		for _, item := range page.Items {
			// Browsers percent-encode '=' in path segments; Go clients do not.
			for _, escaped := range []string{url.PathEscape(item.Id), strings.ReplaceAll(url.PathEscape(item.Id), "=", "%3D")} {
				lookup := httptest.NewRecorder()
				validated.ServeHTTP(lookup, operatorRequest(http.MethodGet, tsigBase+"/tsig-keys/"+escaped, nil))
				if lookup.Code != http.StatusOK {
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
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodGet, "/tsig-keys", ""},
		{http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
		{http.MethodGet, "/tsig-keys/xfr-key", ""},
		{http.MethodDelete, "/tsig-keys/xfr-key", ""},
		{http.MethodPut, "/tsig-keys/xfr-key/description", `{"description":"x"}`},
		{http.MethodDelete, "/tsig-keys/xfr-key/description", ""},
		{http.MethodPost, "/tsig-keys/xfr-key/reveal", ""},
		{http.MethodGet, "/tsig-keys/xfr-key/usage", ""},
		{http.MethodGet, "/zones/a.example./transfer-keys", ""},
		{http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""},
	} {
		response := h.doAsNonOperator(tt.method, tt.path, tt.body)
		if response.Code != http.StatusForbidden {
			t.Errorf("%s %s = %d, want 403", tt.method, tt.path, response.Code)
		}
		if strings.Contains(response.Body.String(), "xfr-key") || strings.Contains(response.Body.String(), "c2VjcmV0") {
			t.Errorf("%s %s leaked data: %s", tt.method, tt.path, response.Body.String())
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
	for _, tt := range []struct{ method, path, body string }{
		{http.MethodGet, "/tsig-keys", ""},
		{http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
		{http.MethodGet, "/tsig-keys/xfr-key", ""},
		{http.MethodDelete, "/tsig-keys/xfr-key", ""},
		{http.MethodPut, "/tsig-keys/xfr-key/description", `{"description":"x"}`},
		{http.MethodDelete, "/tsig-keys/xfr-key/description", ""},
		{http.MethodPost, "/tsig-keys/xfr-key/reveal", ""},
		{http.MethodGet, "/tsig-keys/xfr-key/usage", ""},
		{http.MethodGet, "/zones/a.example./transfer-keys", ""},
		{http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""},
	} {
		if response := h.send(operatorRequest(tt.method, otherBase+tt.path, requestBody(tt.body))); response.Code != http.StatusUnprocessableEntity {
			t.Errorf("operator %s %s = %d, want 422", tt.method, tt.path, response.Code)
		}
		if response := h.send(actorRequest(tt.method, otherBase+tt.path, requestBody(tt.body))); response.Code != http.StatusForbidden {
			t.Errorf("non-operator %s %s = %d, want 403", tt.method, tt.path, response.Code)
		}
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("unknown-server requests reached PowerDNS: %v", seen)
	}
}
func TestTSIGDescribeKeyCreatedOutsideDANS(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("ext-key", "hmac-sha384", "ZXh0")

	item := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodPut, "/tsig-keys/EXT-KEY/description", `{"description":"Made with pdnsutil"}`), http.StatusOK)
	if item.Id != "ext-key." || item.Status != "described" || nullableValue[api.NullableString](t, item.Description) != "Made with pdnsutil" {
		t.Fatalf("item = %+v", item)
	}
	row, ok := h.store.row("ext-key.")
	if !ok || row.CreatedByIdentityID != testIdentityID || row.UpdatedByIdentityID != testIdentityID || row.Name != "ext-key" {
		t.Errorf("row = %+v, %t", row, ok)
	}
	listed := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys", ""), http.StatusOK)
	if len(listed.Items) != 1 || listed.Items[0].Status != "described" {
		t.Errorf("listed = %+v", listed.Items)
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Action != "dans.tsig_key_description.update" || audits[0].Target != "primary:ext-key." {
		t.Errorf("audits = %+v", audits)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("describe wrote upstream: %v", writes)
	}
}

func TestTSIGDescribeMissingKeyCreatesNoRecord(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	if response := h.do(http.MethodPut, "/tsig-keys/missing/description", `{"description":"Nothing"}`); response.Code != http.StatusNotFound {
		t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
	}
	if _, ok := h.store.row("missing."); ok {
		t.Error("description created for a missing key")
	}
	if response := h.do(http.MethodPut, "/tsig-keys/missing/description", `{"description":""}`); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty description status = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("describe wrote upstream: %v", writes)
	}
}

func TestTSIGDescriptionRemovalIsLimitedToOrphans(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("live", "hmac-sha256", "bGl2ZQ==")
	h.store.seed("live.", "live", "Live key", testIdentityID)
	h.store.seed("gone.", "gone", "Deleted key", testIdentityID)

	orphan := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodGet, "/tsig-keys/gone", ""), http.StatusOK)
	if orphan.Status != "orphaned" {
		t.Errorf("orphan status = %s", orphan.Status)
	}
	if response := h.do(http.MethodDelete, "/tsig-keys/gone/description", ""); response.Code != http.StatusNoContent {
		t.Fatalf("orphan removal = %d; body=%s", response.Code, response.Body.String())
	}
	if _, ok := h.store.row("gone."); ok {
		t.Error("orphan description remains")
	}
	if response := h.do(http.MethodDelete, "/tsig-keys/live/description", ""); response.Code != http.StatusConflict {
		t.Errorf("current key removal = %d, want 409", response.Code)
	}
	if _, ok := h.store.row("live."); !ok {
		t.Error("current key description removed")
	}
	if response := h.do(http.MethodGet, "/tsig-keys/gone", ""); response.Code != http.StatusNotFound {
		t.Errorf("removed orphan lookup = %d, want 404", response.Code)
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Action != "dans.tsig_key_description.delete" || audits[0].Target != "primary:gone." {
		t.Errorf("audits = %+v", audits)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("description removal wrote upstream: %v", writes)
	}
}

func TestTSIGCreateReturnsGeneratedSecretOnce(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", `{"name":"xfr-key","description":"Secondary transfers"}`), http.StatusCreated)
	secret := h.pdns.secretOf("xfr-key")
	if secret == "" || created.Secret != secret || created.Id != "xfr-key." || created.Algorithm != "hmac-sha256" || !created.DescriptionRecorded {
		t.Fatalf("created = %+v, upstream secret %q", created, secret)
	}
	if bodies := h.pdns.sentBodies(); strings.Contains(bodies[0], `"key"`) || !strings.Contains(bodies[0], `"algorithm":"hmac-sha256"`) {
		t.Errorf("upstream create body = %s", bodies[0])
	}
	row, ok := h.store.row("xfr-key.")
	if !ok || row.Description != "Secondary transfers" || row.CreatedByIdentityID != testIdentityID {
		t.Errorf("row = %+v, %t", row, ok)
	}
	intents, outcomes, _ := h.store.snapshot()
	if len(intents) != 1 || intents[0].Action != "dans.tsig_key.create" || intents[0].TargetKind != "tsig_key" || intents[0].TargetID != "primary:xfr-key." {
		t.Errorf("intents = %+v", intents)
	}
	if len(outcomes) != 1 || outcomes[0].Result != "succeeded" || len(outcomes[0].ResponseDigest) != 0 {
		t.Errorf("outcomes = %+v", outcomes)
	}
	item := decodeTSIGResponse[api.DescribedTSIGKey](t, h.do(http.MethodGet, "/tsig-keys/xfr-key", ""), http.StatusOK)
	if raw, _ := json.Marshal(item); strings.Contains(string(raw), secret) {
		t.Errorf("metadata view exposes the secret: %s", raw)
	}
	assertNoSecretInTSIGStore(t, h, secret)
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
		intents, _, _ := h.store.snapshot()
		digests = append(digests, intents[0].RequestDigest)
		assertNoSecretInTSIGStore(t, h, secret)
	}
	if !slices.Equal(digests[0], digests[1]) {
		t.Error("request digest depends on the supplied secret")
	}
}

func TestTSIGRejectsNULDescriptionWithoutUpstreamRequest(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("ext-key", "hmac-sha256", "ZXh0")
	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"a\u0000b"}`); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("create with NUL description = %d, want 422; body=%s", response.Code, response.Body.String())
	}
	if response := h.do(http.MethodPut, "/tsig-keys/ext-key./description", `{"description":"a\u0000b"}`); response.Code != http.StatusUnprocessableEntity {
		t.Errorf("put description with NUL = %d, want 422; body=%s", response.Code, response.Body.String())
	}
	intents, _, audits := h.store.snapshot()
	if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 || len(audits) != 0 {
		t.Errorf("NUL descriptions reached PowerDNS %v, intents %v, or audit %v", seen, intents, audits)
	}
	if _, ok := h.store.row("ext-key."); ok {
		t.Error("NUL description was recorded")
	}
}

func TestTSIGCreateRejectsAlgorithmsOutsideAllowlistWithoutUpstreamRequest(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	for _, body := range []string{
		`{"name":"k","algorithm":"hmac-md5","description":"d"}`,
		`{"name":"k","algorithm":"hmac-sha1","description":"d"}`,
		`{"name":"k","algorithm":"hmac-sha224","description":"d"}`,
		`{"name":"k","algorithm":"unknown","description":"d"}`,
		`{"name":"bad name","description":"d"}`,
		`{"name":"k","description":""}`,
		`{"name":"k","description":"d","secret":"not base64!"}`,
	} {
		if response := h.do(http.MethodPost, "/tsig-keys", body); response.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422", body, response.Code)
		}
	}
	intents, _, _ := h.store.snapshot()
	if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 {
		t.Errorf("rejected creations reached PowerDNS %v or audit %v", seen, intents)
	}
}

func TestTSIGCreateConflictKeepsExistingDescription(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("taken", "hmac-sha256", "dGFrZW4=")
	h.store.seed("taken.", "taken", "Original", otherIdentityID)

	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"taken","description":"Replacement"}`); response.Code != http.StatusConflict {
		t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
	}
	if row, _ := h.store.row("taken."); row.Description != "Original" || row.CreatedByIdentityID != otherIdentityID {
		t.Errorf("row changed: %+v", row)
	}
	_, outcomes, _ := h.store.snapshot()
	if len(outcomes) != 1 || outcomes[0].Result != "failed" || *outcomes[0].ResponseCode != http.StatusConflict {
		t.Errorf("outcomes = %+v", outcomes)
	}
	if writes := h.pdns.writes(); len(writes) != 1 {
		t.Errorf("create was retried: %v", writes)
	}
}

func TestTSIGCreateFailuresWriteNoDescriptionAndAreNotReplayed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		apply  func(*fakePowerDNS)
		result string
	}{
		{"definite", func(fake *fakePowerDNS) { fake.createStatus = http.StatusInternalServerError }, "failed"},
		{"unknown", func(fake *fakePowerDNS) { fake.abortCreate = true }, "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.set(tt.apply)
			if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"fails","description":"Never recorded"}`); response.Code != http.StatusBadGateway {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if _, ok := h.store.row("fails."); ok {
				t.Error("description recorded after a failed creation")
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

func TestTSIGCreateReplacesOrphanedDescription(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.seed("reused.", "reused", "Old lifetime", otherIdentityID)
	decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", `{"name":"Reused","description":"New lifetime"}`), http.StatusCreated)
	row, ok := h.store.row("reused.")
	if !ok || row.Description != "New lifetime" || row.CreatedByIdentityID != testIdentityID {
		t.Errorf("row = %+v, %t", row, ok)
	}
}

func TestTSIGCreateFailsClosedWhenIntentCannotBeRetained(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
	if response := h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"d"}`); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", response.Code)
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("upstream requests = %v", seen)
	}
}

func TestTSIGCreateReturnsSecretWhenOutcomeTransactionFails(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.store.set(func(store *tsigStoreStub) { store.outcomeErr = database.ErrAuditUnavailable })
	created := decodeTSIGResponse[api.TSIGKeyCreated](t, h.do(http.MethodPost, "/tsig-keys", `{"name":"k","description":"d"}`), http.StatusCreated)
	if created.Secret == "" || created.DescriptionRecorded || !created.Description.IsNull() {
		t.Errorf("created = %+v", created)
	}
	if h.failures.count() != 1 {
		t.Errorf("audit failure reports = %d", h.failures.count())
	}
	if _, ok := h.store.row("k."); ok {
		t.Error("description recorded without its outcome")
	}
}

func TestTSIGRevealCommitsAuditBeforeReadingSecret(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "cmV2ZWFsZWQtc2VjcmV0")
	secret := decodeTSIGResponse[api.TSIGKeySecret](t, h.do(http.MethodPost, "/tsig-keys/XFR-KEY/reveal", ""), http.StatusOK)
	if secret.Secret != "cmV2ZWFsZWQtc2VjcmV0" || secret.Id != "xfr-key." || secret.Name != "xfr-key" || secret.Algorithm != "hmac-sha256" {
		t.Fatalf("secret = %+v", secret)
	}
	events := h.events.snapshot()
	audit := slices.Index(events, "audit dans.tsig_key.reveal committed")
	read := slices.Index(events, "upstream GET /tsigkeys/xfr-key.")
	if audit < 0 || read < 0 || audit > read {
		t.Errorf("event order = %v", events)
	}
	_, _, audits := h.store.snapshot()
	if len(audits) != 1 || audits[0].Target != "primary:xfr-key." {
		t.Errorf("audits = %+v", audits)
	}
	assertNoSecretInTSIGStore(t, h, secret.Secret)
}

func TestTSIGRevealFailsClosedWhenAuditIsUnavailable(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.set(func(store *tsigStoreStub) { store.revealErr = database.ErrAuditUnavailable })
	response := h.do(http.MethodPost, "/tsig-keys/xfr-key/reveal", "")
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), "c2VjcmV0") {
		t.Fatalf("response = %d %s", response.Code, response.Body.String())
	}
	if seen := h.pdns.seen(); len(seen) != 0 {
		t.Errorf("secret read without audit: %v", seen)
	}
}

func TestTSIGTransferKeysResolveLiveMetadata(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.store.seed("xfr-key.", "xfr-key", "Secondary", testIdentityID)
	h.pdns.addZone("a.example.")
	// Written as the PowerDNS-compatible metadata route would.
	h.pdns.set(func(fake *fakePowerDNS) { fake.metadata["a.example."] = []string{"XFR-KEY", "Ghost-Key."} })

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodGet, "/zones/a.example./transfer-keys", ""), http.StatusOK)
	if list.ZoneId != "a.example." || len(list.Items) != 2 {
		t.Fatalf("list = %+v", list)
	}
	resolved, unresolved := list.Items[0], list.Items[1]
	if resolved.Value != "XFR-KEY" || resolved.Status != "resolved" || nullableValue[api.NullableString](t, resolved.KeyId) != "xfr-key." ||
		nullableValue[api.NullableString](t, resolved.Description) != "Secondary" {
		t.Errorf("resolved = %+v", resolved)
	}
	if unresolved.Value != "Ghost-Key." || unresolved.Status != "unresolved" || !unresolved.KeyId.IsNull() || !unresolved.Name.IsNull() {
		t.Errorf("unresolved = %+v", unresolved)
	}
	if response := h.do(http.MethodGet, "/zones/missing.example./transfer-keys", ""); response.Code != http.StatusNotFound {
		t.Errorf("missing zone = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("listing wrote upstream: %v", writes)
	}
}

func TestTSIGAttachMergesWithExistingValuesInOneAuditedWrite(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.pdns.addKey("second", "hmac-sha256", "c2Vjb25k")
	h.pdns.addZone("a.example.", "first")

	list := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/SECOND", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"first", "second"}) {
		t.Errorf("metadata = %v", got)
	}
	if len(list.Items) != 2 || list.Items[1].Status != "resolved" {
		t.Errorf("list = %+v", list.Items)
	}
	if writes := h.pdns.writes(); !slices.Equal(writes, []string{"PUT /zones/a.example./metadata/TSIG-ALLOW-AXFR"}) {
		t.Errorf("writes = %v", writes)
	}
	intents, outcomes, _ := h.store.snapshot()
	if len(intents) != 1 || intents[0].Action != "dans.zone_transfer_key.attach" || intents[0].TargetKind != "powerdns_zone" ||
		intents[0].TargetID != "primary:a.example." || intents[0].Details["tsig_key_id"] != "second." {
		t.Errorf("intents = %+v", intents)
	}
	if len(outcomes) != 1 || outcomes[0].Result != "succeeded" || *outcomes[0].ResponseCode != http.StatusOK {
		t.Errorf("outcomes = %+v", outcomes)
	}
}

func TestTSIGAttachRefusesMissingKeyAndSkipsUnchangedLists(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.pdns.addZone("a.example.", "FIRST.")

	if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/missing", ""); response.Code != http.StatusConflict {
		t.Errorf("missing key attach = %d, want 409", response.Code)
	}
	repeated := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodPut, "/zones/a.example./transfer-keys/first", ""), http.StatusOK)
	if len(repeated.Items) != 1 || repeated.Items[0].Value != "FIRST." {
		t.Errorf("repeated attach list = %+v", repeated.Items)
	}
	if response := h.do(http.MethodDelete, "/zones/a.example./transfer-keys/never-attached", ""); response.Code != http.StatusOK {
		t.Errorf("no-op detach = %d", response.Code)
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 {
		t.Errorf("unchanged lists wrote %v with intents %v", writes, intents)
	}
}

func TestTSIGDetachPreservesOtherValuesAndAllowsDeletedKeys(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.pdns.addKey("second", "hmac-sha256", "c2Vjb25k")
	h.pdns.addZone("a.example.", "first", "ghost", "Second.")

	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/first", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"ghost", "Second."}) {
		t.Errorf("after detaching a live key = %v", got)
	}
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/GHOST.", ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"Second."}) {
		t.Errorf("after detaching a deleted key = %v", got)
	}
	emptied := decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/second", ""), http.StatusOK)
	if len(emptied.Items) != 0 || h.pdns.transferValues("a.example.") != nil {
		t.Errorf("emptied list = %+v, metadata %v", emptied.Items, h.pdns.transferValues("a.example."))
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

func TestTSIGDetachIDTargetsTheLiteralUnresolvedValue(t *testing.T) {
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
	if live.Status != "resolved" || nullableValue[api.NullableString](t, live.KeyId) != "my=5Fkey." || nullableValue[api.NullableString](t, live.DetachId) != "my=5Fkey." {
		t.Errorf("live = %+v", live)
	}
	if literal.Status != "unresolved" || !literal.KeyId.IsNull() || nullableValue[api.NullableString](t, literal.DetachId) != "my=3D5fkey." {
		t.Errorf("literal = %+v", literal)
	}
	if invalid.Status != "unresolved" || !invalid.DetachId.IsNull() {
		t.Errorf("invalid = %+v", invalid)
	}

	detachID := string(nullableValue[api.NullableString](t, literal.DetachId))
	decodeTSIGResponse[api.ZoneTransferKeyList](t, h.do(http.MethodDelete, "/zones/a.example./transfer-keys/"+url.PathEscape(detachID), ""), http.StatusOK)
	if got := h.pdns.transferValues("a.example."); !slices.Equal(got, []string{"my_key", "bad..value"}) {
		t.Errorf("after detaching the literal value = %v, want the live key kept", got)
	}
}

func TestTSIGTransferWritesFailClosedAndAreNotRetried(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("first", "hmac-sha256", "Zmlyc3Q=")
	h.pdns.addZone("a.example.")
	h.store.set(func(store *tsigStoreStub) { store.intentErr = database.ErrAuditUnavailable })
	if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/first", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("attach without intent = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("write without intent: %v", writes)
	}

	h.store.set(func(store *tsigStoreStub) { store.intentErr = nil })
	h.pdns.set(func(fake *fakePowerDNS) { fake.writeStatus = http.StatusInternalServerError })
	if response := h.do(http.MethodPut, "/zones/a.example./transfer-keys/first", ""); response.Code != http.StatusBadGateway {
		t.Errorf("rejected attach = %d", response.Code)
	}
	_, outcomes, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 1 || len(outcomes) != 1 || outcomes[0].Result != "failed" {
		t.Errorf("writes = %v, outcomes = %+v", writes, outcomes)
	}
}

func TestTSIGChangesTakeKeyAndZoneLocks(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.")
	h.do(http.MethodPut, "/zones/a.example./transfer-keys/XFR-KEY", "")
	h.do(http.MethodDelete, "/zones/A.Example/transfer-keys/xfr-key.", "")
	h.do(http.MethodDelete, "/zones/=61.example./transfer-keys/xfr-key", "")
	h.do(http.MethodDelete, "/tsig-keys/Xfr-Key", "")
	h.do(http.MethodPost, "/tsig-keys", `{"name":"New-Key","description":"New"}`)
	h.do(http.MethodPut, "/tsig-keys/NEW-KEY/description", `{"description":"Edited"}`)
	h.do(http.MethodDelete, "/tsig-keys/xfr-key/description", "")
	h.do(http.MethodGet, "/zones/a.example./transfer-keys", "")
	h.do(http.MethodGet, "/tsig-keys/xfr-key/usage", "")
	h.do(http.MethodGet, "/tsig-keys/new-key", "")

	key, zone := database.TSIGKeyLock("primary", "xfr-key."), database.TSIGZoneLock("primary", "a.example.")
	created := database.TSIGKeyLock("primary", "new-key.")
	// Attach, two detaches, delete, create, describe, orphan removal; reads
	// take no lock.
	want := [][]database.TSIGLock{{key, zone}, {zone}, {zone}, {key}, {created}, {created}, {key}}
	if got := h.store.requestedLocks(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("locks = %v, want %v", got, want)
	}
	if database.TSIGKeyLock("primary", "a.example.") == zone || database.TSIGZoneLock("other", "a.example.") == zone {
		t.Error("key, zone, and upstream must not share locks")
	}
}

func TestTSIGLockUnavailableFailsWithoutUpstreamWrites(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.", "xfr-key")
	h.store.seed("xfr-key.", "xfr-key", "Kept", testIdentityID)
	h.store.seed("gone-key.", "gone-key", "Orphaned", testIdentityID)
	h.store.set(func(store *tsigStoreStub) {
		store.lockErr = fmt.Errorf("%w: lock timeout", database.ErrTSIGLockUnavailable)
	})
	for _, request := range [][3]string{
		{http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/zones/a.example./transfer-keys/xfr-key", ""},
		{http.MethodDelete, "/tsig-keys/xfr-key", ""},
		{http.MethodPost, "/tsig-keys", `{"name":"new-key","description":"New"}`},
		{http.MethodPut, "/tsig-keys/xfr-key/description", `{"description":"Edited"}`},
		{http.MethodDelete, "/tsig-keys/gone-key/description", ""},
	} {
		response := h.do(request[0], request[1], request[2])
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "another TSIG change is in progress") {
			t.Errorf("%s %s = %d %s", request[0], request[1], response.Code, response.Body.String())
		}
	}
	intents, _, audits := h.store.snapshot()
	if seen := h.pdns.seen(); len(seen) != 0 || len(intents) != 0 || len(audits) != 0 {
		t.Errorf("PowerDNS requests %v, intents %v, audits %v without a lock", seen, intents, audits)
	}
	kept, _ := h.store.row("xfr-key.")
	_, orphaned := h.store.row("gone-key.")
	if _, created := h.store.row("new-key."); kept.Description != "Kept" || !orphaned || created {
		t.Errorf("descriptions changed without a lock: xfr-key %q, gone-key kept %v, new-key created %v", kept.Description, orphaned, created)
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

func TestTSIGDeleteRacingAttachNeverRemovesAReferencedKey(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.")
	attach := func() int { return h.do(http.MethodPut, "/zones/a.example./transfer-keys/xfr-key", "").Code }
	remove := func() int { return h.do(http.MethodDelete, "/tsig-keys/xfr-key", "").Code }
	attached, deleted := overlapTSIGChanges(t, h.pdns, func() bool { return h.store.lockWaiters.Load() > 0 }, attach, remove)
	if attached != http.StatusOK || deleted != http.StatusConflict {
		t.Errorf("attach = %d, delete = %d, want 200 and 409", attached, deleted)
	}
	if !h.pdns.hasKey("xfr-key") || !slices.Equal(h.pdns.transferValues("a.example."), []string{"xfr-key"}) {
		t.Errorf("key present %v, TSIG-ALLOW-AXFR %v", h.pdns.hasKey("xfr-key"), h.pdns.transferValues("a.example."))
	}
}

// The deletion is paused after PowerDNS removes the key and before DANS
// records the outcome, which removes the description by key name.
func TestTSIGDeleteRacingRecreationKeepsTheReplacementDescription(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addKey("old-key", "hmac-sha256", "b2xk")
	h.pdns.addZone("a.example.")
	h.store.seed("old-key.", "old-key", "Retiring", testIdentityID)
	remove := func() int { return h.do(http.MethodDelete, "/tsig-keys/old-key", "").Code }
	recreate := func() int {
		return h.do(http.MethodPost, "/tsig-keys", `{"name":"old-key","description":"Replacement"}`).Code
	}
	hold := func() (<-chan struct{}, func()) { return h.pdns.holdFirstResponse(isPowerDNSWrite) }
	deleted, created := overlapHeldTSIGChanges(t, hold, func() bool { return h.store.lockWaiters.Load() > 0 }, remove, recreate)
	if deleted != http.StatusNoContent || created != http.StatusCreated {
		t.Fatalf("delete = %d, create = %d, want 204 and 201", deleted, created)
	}
	if row, ok := h.store.row("old-key."); !ok || row.Description != "Replacement" || !h.pdns.hasKey("old-key") {
		t.Errorf("replacement key present %v, description %+v (present %v)", h.pdns.hasKey("old-key"), row, ok)
	}
}

// The description edit is paused after it reads the live key and before it
// writes the row, while a deletion of the key runs to completion.
func TestTSIGDescribeRacingDeleteLeavesNoOrphanedDescription(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addKey("old-key", "hmac-sha256", "b2xk")
	h.pdns.addZone("a.example.")
	describe := func() int {
		return h.do(http.MethodPut, "/tsig-keys/old-key/description", `{"description":"Edited"}`).Code
	}
	remove := func() int { return h.do(http.MethodDelete, "/tsig-keys/old-key", "").Code }
	hold := func() (<-chan struct{}, func()) {
		return h.pdns.holdFirstResponse(func(method, path string) bool { return method == http.MethodGet && path == "/tsigkeys" })
	}
	described, deleted := overlapHeldTSIGChanges(t, hold, func() bool { return h.store.lockWaiters.Load() > 0 }, describe, remove)
	if described != http.StatusOK || deleted != http.StatusNoContent {
		t.Fatalf("describe = %d, delete = %d, want 200 and 204", described, deleted)
	}
	if row, ok := h.store.row("old-key."); ok || h.pdns.hasKey("old-key") {
		t.Errorf("key present %v, description of the deleted key %+v", h.pdns.hasKey("old-key"), row)
	}
}

// The orphan removal is paused after it reads that the key is absent and
// before it deletes the row, while the key is recreated with a description.
func TestTSIGOrphanRemovalRacingRecreationKeepsTheNewDescription(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, 5*time.Second)
	h.pdns.addZone("a.example.")
	h.store.seed("old-key.", "old-key", "Orphaned", testIdentityID)
	removeOrphan := func() int { return h.do(http.MethodDelete, "/tsig-keys/old-key/description", "").Code }
	recreate := func() int {
		return h.do(http.MethodPost, "/tsig-keys", `{"name":"old-key","description":"Replacement"}`).Code
	}
	hold := func() (<-chan struct{}, func()) {
		return h.pdns.holdFirstResponse(func(method, path string) bool { return method == http.MethodGet && path == "/tsigkeys" })
	}
	removed, created := overlapHeldTSIGChanges(t, hold, func() bool { return h.store.lockWaiters.Load() > 0 }, removeOrphan, recreate)
	if removed != http.StatusNoContent || created != http.StatusCreated {
		t.Fatalf("orphan removal = %d, create = %d, want 204 and 201", removed, created)
	}
	if row, ok := h.store.row("old-key."); !ok || row.Description != "Replacement" {
		t.Errorf("recreated key description = %+v (present %v), want Replacement", row, ok)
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

func TestTSIGDeleteRefusesReferencedKey(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.", "xfr-key")
	h.pdns.addZone("b.example.", "XFR-KEY.")
	refusal := decodeTSIGResponse[api.TSIGKeyInUse](t, h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""), http.StatusConflict)
	if len(refusal.Zones) != 2 || refusal.Zones[0].Name != "a.example." || refusal.Zones[1].Name != "b.example." {
		t.Errorf("refusal = %+v", refusal)
	}
	intents, _, _ := h.store.snapshot()
	if writes := h.pdns.writes(); len(writes) != 0 || len(intents) != 0 || !h.pdns.hasKey("xfr-key") {
		t.Errorf("referenced key deleted: writes %v intents %v", writes, intents)
	}

	h.pdns.set(func(fake *fakePowerDNS) { fake.failMetadata["a.example."] = http.StatusInternalServerError })
	if response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""); response.Code != http.StatusServiceUnavailable {
		t.Errorf("incomplete scan delete = %d", response.Code)
	}
	if writes := h.pdns.writes(); len(writes) != 0 {
		t.Errorf("delete after incomplete scan: %v", writes)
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

// An explicitly empty list is a valid reading: the key is unreferenced.
func TestTSIGDeleteAcceptsAnEmptyTransferKeyList(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	h.pdns.addZone("a.example.")
	h.pdns.set(func(fake *fakePowerDNS) {
		fake.rawMetadata["a.example."] = `{"kind":"TSIG-ALLOW-AXFR","metadata":[],"type":"Metadata"}`
	})
	if response := h.do(http.MethodDelete, "/tsig-keys/xfr-key", ""); response.Code != http.StatusNoContent {
		t.Errorf("delete = %d, want 204; body=%s", response.Code, response.Body.String())
	}
	if h.pdns.hasKey("xfr-key") {
		t.Error("unreferenced key was not deleted")
	}
}

func TestTSIGTransferKeysRejectMalformedMetadata(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"{}", `{"kind":"TSIG-ALLOW-AXFR","metadata":["other",null],"type":"Metadata"}`} {
		h := newTSIGHarness(t, time.Second)
		h.pdns.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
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
		if writes := h.pdns.writes(); len(writes) != 0 {
			t.Errorf("malformed metadata %s led to writes: %v", body, writes)
		}
	}
}

func TestTSIGDeleteRemovesDescriptionOnCompletedDeletion(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		exists bool
		code   int
	}{{"deleted", true, http.StatusNoContent}, {"already absent", false, http.StatusNotFound}} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			if tt.exists {
				h.pdns.addKey("old-key", "hmac-sha256", "b2xk")
			}
			h.pdns.addZone("a.example.", "other")
			h.store.seed("old-key.", "old-key", "Retiring", testIdentityID)
			if response := h.do(http.MethodDelete, "/tsig-keys/old-key", ""); response.Code != http.StatusNoContent {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if _, ok := h.store.row("old-key."); ok {
				t.Error("description survived a completed deletion")
			}
			intents, outcomes, _ := h.store.snapshot()
			if len(intents) != 1 || intents[0].Action != "dans.tsig_key.delete" || intents[0].TargetID != "primary:old-key." {
				t.Errorf("intents = %+v", intents)
			}
			if len(outcomes) != 1 || outcomes[0].Result != "succeeded" || *outcomes[0].ResponseCode != tt.code {
				t.Errorf("outcomes = %+v", outcomes)
			}
			if writes := h.pdns.writes(); !slices.Equal(writes, []string{"DELETE /tsigkeys/old-key."}) {
				t.Errorf("writes = %v", writes)
			}
		})
	}
}

func TestTSIGDeleteFailuresKeepDescriptionAndAreNotRetried(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		apply  func(*fakePowerDNS)
		result string
	}{
		{"definite", func(fake *fakePowerDNS) { fake.deleteStatus = http.StatusInternalServerError }, "failed"},
		{"unknown", func(fake *fakePowerDNS) { fake.abortDelete = true }, "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newTSIGHarness(t, time.Second)
			h.pdns.addKey("kept", "hmac-sha256", "a2VwdA==")
			h.store.seed("kept.", "kept", "Still here", testIdentityID)
			h.pdns.set(tt.apply)
			if response := h.do(http.MethodDelete, "/tsig-keys/kept", ""); response.Code != http.StatusBadGateway {
				t.Fatalf("status = %d; body=%s", response.Code, response.Body.String())
			}
			if _, ok := h.store.row("kept."); !ok {
				t.Error("description removed after an uncompleted deletion")
			}
			_, outcomes, _ := h.store.snapshot()
			if len(outcomes) != 1 || outcomes[0].Result != tt.result {
				t.Errorf("outcomes = %+v", outcomes)
			}
			if writes := h.pdns.writes(); len(writes) != 1 {
				t.Errorf("writes = %v, want exactly one", writes)
			}
		})
	}
}

func TestTSIGKeyDeletedThroughPowerDNSListsAsOrphaned(t *testing.T) {
	t.Parallel()
	h := newTSIGHarness(t, time.Second)
	h.pdns.addKey("direct", "hmac-sha256", "ZGlyZWN0")
	h.store.seed("direct.", "direct", "Deleted directly", testIdentityID)
	h.pdns.removeKey("direct")
	page := decodeTSIGResponse[api.DescribedTSIGKeyPage](t, h.do(http.MethodGet, "/tsig-keys", ""), http.StatusOK)
	if len(page.Items) != 1 || page.Items[0].Status != "orphaned" {
		t.Errorf("items = %+v", page.Items)
	}
}

func assertNoSecretInTSIGStore(t *testing.T, h *tsigHarness, secret string) {
	t.Helper()
	intents, outcomes, audits := h.store.snapshot()
	h.store.mu.Lock()
	rows := fmt.Sprintf("%#v", h.store.rows)
	h.store.mu.Unlock()
	for name, value := range map[string]string{
		"intents": fmt.Sprintf("%#v", intents), "outcomes": fmt.Sprintf("%#v", outcomes),
		"audits": fmt.Sprintf("%#v", audits), "rows": rows,
	} {
		if strings.Contains(value, secret) {
			t.Errorf("%s contain the TSIG secret", name)
		}
	}
}
