//go:build integration

package httpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/benchtest"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

func queryCount(t *testing.T, conn *pgx.Conn, query string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

type syncLogBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (log *syncLogBuffer) Write(p []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.Write(p)
}

func (log *syncLogBuffer) String() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.String()
}

func fakeUpstream(t *testing.T, fake *fakePowerDNS) *upstream.Client {
	t.Helper()
	client, err := upstream.New(upstream.TransportConfig{URL: fake.server.URL, Timeout: 5 * time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// newTSIGApplication serves one DANS instance backed by its own pool.
func newTSIGApplication(t *testing.T, pool *pgxpool.Pool, client *upstream.Client, logs io.Writer) *httptest.Server {
	t.Helper()
	store := database.NewStore(pool)
	operations, err := NewDANSOperations(GeneratedConfig{Store: store, Upstream: client, UpstreamID: "default", MutationTimeout: 5 * time.Second, AuditFailures: &recordingAuditFailureReporter{}})
	if err != nil {
		t.Fatal(err)
	}
	health, err := NewHealth(passingDependencies(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewApplicationHandler(ApplicationConfig{
		Boundary: BoundaryConfig{MaxBodyBytes: 1 << 20, RequestTimeout: 10 * time.Second, MaxConcurrent: 32},
		Logger:   NewJSONLogger(logs, slog.LevelDebug), Authenticator: store, Schema: func(context.Context) error { return nil },
		PowerDNSReady: func() bool { return true }, Health: health, Upstream: client, DANS: operations,
		Mutations: store, Lifecycle: store, Denials: store, AuditFailures: &recordingAuditFailureReporter{},
		LifecycleFailures: &recordingAuditFailureReporter{}, UpstreamID: "default", MutationTimeout: 5 * time.Second,
		BrowserSessions: &BrowserSessions{Store: store, DevelopmentHTTP: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app)
	t.Cleanup(server.Close)
	return server
}

// operatorCall sends one authenticated request and returns its status and
// body; it does not fail the test, so goroutines can use it.
func operatorCall(server *httptest.Server, method, path, payload string) (int, string) {
	request, err := http.NewRequest(method, server.URL+path, strings.NewReader(payload))
	if err != nil {
		return 0, err.Error()
	}
	request.Header.Set("X-API-Key", benchtest.Token)
	if payload != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := server.Client().Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(body)
}

func TestTSIGChangesSerializeAcrossInstances(t *testing.T) {
	t.Parallel()
	conn, dsn := benchtest.NewPostgres(t)
	if err := database.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	benchtest.Seed(t, conn)
	benchtest.Exec(t, conn, "UPDATE identities SET is_operator=true WHERE id=$1", benchtest.IdentityID)
	fake := newFakePowerDNS(t, nil)
	client := fakeUpstream(t, fake)
	var instances [2]*httptest.Server
	for index := range instances {
		config, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		// The runtime default of database_lock_timeout.
		config.ConnConfig.RuntimeParams["lock_timeout"] = "2s"
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		instances[index] = newTSIGApplication(t, pool, client, io.Discard)
	}
	const base = "/api/v1/dans/servers/localhost"
	send := func(instance int, method, path string, body ...string) func() int {
		return func() int {
			status, _ := operatorCall(instances[instance], method, base+path, strings.Join(body, ""))
			return status
		}
	}
	waiting := func() bool {
		return queryCount(t, conn, "SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted") > 0
	}

	fake.addZone("a.example.", "first", "second")
	first, second := overlapTSIGChanges(t, fake, waiting,
		send(0, http.MethodDelete, "/zones/a.example./transfer-keys/first"),
		send(1, http.MethodDelete, "/zones/a.example./transfer-keys/second"))
	if first != http.StatusOK || second != http.StatusOK {
		t.Errorf("detach statuses = %d, %d", first, second)
	}
	if got := fake.transferValues("a.example."); got != nil {
		t.Errorf("a.example. TSIG-ALLOW-AXFR = %v, want both detachments applied", got)
	}

	fake.addKey("xfr-key", "hmac-sha256", "c2VjcmV0")
	fake.addZone("b.example.")
	attached, deleted := overlapTSIGChanges(t, fake, waiting,
		send(0, http.MethodPut, "/zones/b.example./transfer-keys/xfr-key"),
		send(1, http.MethodDelete, "/tsig-keys/xfr-key"))
	if attached != http.StatusOK || deleted != http.StatusConflict {
		t.Errorf("attach = %d, delete = %d, want 200 and 409", attached, deleted)
	}
	if !fake.hasKey("xfr-key") || !slices.Equal(fake.transferValues("b.example."), []string{"xfr-key"}) {
		t.Errorf("key present %v, b.example. TSIG-ALLOW-AXFR %v", fake.hasKey("xfr-key"), fake.transferValues("b.example."))
	}

	// The deletion pauses after PowerDNS removes the key and before its
	// outcome removes the description by name.
	fake.addKey("old-key", "hmac-sha256", "b2xk")
	if status, body := operatorCall(instances[0], http.MethodPut, base+"/tsig-keys/old-key/description", `{"description":"Retiring"}`); status != http.StatusOK {
		t.Fatalf("describe old-key = %d %s", status, body)
	}
	hold := func() (<-chan struct{}, func()) { return fake.holdFirstResponse(isPowerDNSWrite) }
	deleted, created := overlapHeldTSIGChanges(t, hold, waiting,
		send(0, http.MethodDelete, "/tsig-keys/old-key"),
		send(1, http.MethodPost, "/tsig-keys", `{"name":"old-key","description":"Replacement"}`))
	if deleted != http.StatusNoContent || created != http.StatusCreated {
		t.Errorf("delete = %d, recreate = %d, want 204 and 201", deleted, created)
	}
	if status, body := operatorCall(instances[0], http.MethodGet, base+"/tsig-keys/old-key", ""); status != http.StatusOK || !strings.Contains(body, `"description":"Replacement"`) {
		t.Errorf("recreated key = %d %s, want the replacement description", status, body)
	}

	lock := int64(database.TSIGZoneLock("default", "b.example."))
	benchtest.Exec(t, conn, "SELECT pg_advisory_lock($1)", lock)
	writes := len(fake.writes())
	status, body := operatorCall(instances[1], http.MethodDelete, base+"/zones/B.Example/transfer-keys/xfr-key", "")
	benchtest.Exec(t, conn, "SELECT pg_advisory_unlock($1)", lock)
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "another TSIG change is in progress") || len(fake.writes()) != writes {
		t.Errorf("detach while the zone is locked = %d %s, writes %v", status, body, fake.writes()[writes:])
	}
}

func TestTSIGApplicationKeepsSecretsOutOfDatabaseLogsAndAudit(t *testing.T) {
	t.Parallel()
	conn, dsn := benchtest.NewPostgres(t)
	if err := database.Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	benchtest.Seed(t, conn)
	benchtest.Exec(t, conn, "UPDATE identities SET is_operator=true WHERE id=$1", benchtest.IdentityID)
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	fake := newFakePowerDNS(t, nil)
	fake.addZone("example.org.")
	logs := &syncLogBuffer{}
	server := newTSIGApplication(t, pool, fakeUpstream(t, fake), logs)

	plaintexts := []string{"dans-known-tsig-secret-material", "compat-known-tsig-secret-material"}
	secret := base64.StdEncoding.EncodeToString([]byte(plaintexts[0]))
	compatSecret := base64.StdEncoding.EncodeToString([]byte(plaintexts[1]))
	call := func(method, path, body string, want int) *http.Response {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-API-Key", benchtest.Token)
		if body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != want {
			t.Fatalf("%s %s: status %d want %d body %s", method, path, response.StatusCode, want, data)
		}
		response.Body = io.NopCloser(bytes.NewReader(data))
		return response
	}
	decode := func(response *http.Response, value any) {
		t.Helper()
		if err := json.NewDecoder(response.Body).Decode(value); err != nil {
			t.Fatal(err)
		}
	}
	const base = "/api/v1/dans/servers/localhost"

	createdResponse := call(http.MethodPost, base+"/tsig-keys", `{"name":"xfr-app","algorithm":"hmac-sha256","description":"site A","secret":"`+secret+`"}`, http.StatusCreated)
	var created api.TSIGKeyCreated
	decode(createdResponse, &created)
	if created.Secret != secret || created.Id != "xfr-app." || !created.DescriptionRecorded || createdResponse.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("created = %+v, Cache-Control %q", created, createdResponse.Header.Get("Cache-Control"))
	}
	revealedResponse := call(http.MethodPost, base+"/tsig-keys/xfr-app./reveal", "", http.StatusOK)
	var revealed api.TSIGKeySecret
	decode(revealedResponse, &revealed)
	if revealed.Secret != secret || revealedResponse.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("revealed = %+v, Cache-Control %q", revealed, revealedResponse.Header.Get("Cache-Control"))
	}
	call(http.MethodPut, base+"/zones/example.org./transfer-keys/xfr-app.", "", http.StatusOK)
	call(http.MethodDelete, base+"/tsig-keys/xfr-app.", "", http.StatusConflict)
	call(http.MethodDelete, base+"/zones/example.org./transfer-keys/xfr-app.", "", http.StatusOK)
	call(http.MethodDelete, base+"/tsig-keys/xfr-app.", "", http.StatusNoContent)
	call(http.MethodPost, "/api/v1/servers/localhost/tsigkeys", `{"name":"compat-app","algorithm":"hmac-sha256","key":"`+compatSecret+`"}`, http.StatusCreated)
	call(http.MethodPut, base+"/tsig-keys/compat-app./description", `{"description":"created through PowerDNS"}`, http.StatusOK)
	if count := queryCount(t, conn, "SELECT count(*) FROM tsig_key_descriptions"); count != 1 {
		t.Fatalf("description rows = %d, want the described compatibility key", count)
	}

	var leaks []string
	needles := []string{secret, compatSecret}
	for _, plaintext := range plaintexts {
		needles = append(needles, plaintext, hex.EncodeToString([]byte(plaintext)))
	}
	check := func(source, value string) {
		for _, needle := range needles {
			if strings.Contains(value, needle) {
				leaks = append(leaks, source)
			}
		}
	}

	tables, err := conn.Query(t.Context(), `SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(tables, pgx.RowTo[string])
	if err != nil || len(names) == 0 {
		t.Fatalf("list tables = %v, %v", names, err)
	}
	var auditRows int
	for _, name := range names {
		rows, err := conn.Query(t.Context(), "SELECT row_to_json(t)::text FROM "+pgx.Identifier{name}.Sanitize()+" t")
		if err != nil {
			t.Fatal(err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		if name == "audit_events" {
			auditRows = len(values)
		}
		for _, value := range values {
			check("table "+name, value)
		}
	}
	if auditRows == 0 {
		t.Fatal("no audit rows were written")
	}

	export := call(http.MethodGet, "/api/v1/dans/audit-events/export", "", http.StatusOK)
	exported, err := io.ReadAll(export.Body)
	if err != nil {
		t.Fatal(err)
	}
	check("audit export", string(exported))
	for _, action := range []string{"dans.tsig_key.create", "dans.tsig_key.reveal", "dans.zone_transfer_key.attach", "dans.zone_transfer_key.detach", "dans.tsig_key.delete", "powerdns.tsig_key.create"} {
		if !strings.Contains(string(exported), `"`+action+`"`) {
			t.Errorf("audit export lacks %s", action)
		}
	}

	logged := logs.String()
	if strings.Count(logged, "\n") < 7 {
		t.Fatalf("access log has too few lines to be meaningful:\n%s", logged)
	}
	check("access log", logged)
	if len(leaks) != 0 {
		t.Fatalf("TSIG secret material found in: %v", leaks)
	}
}
