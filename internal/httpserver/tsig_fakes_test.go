package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

// eventLog orders store and upstream events across goroutines.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (log *eventLog) add(event string) {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.events = append(log.events, event)
}

func (log *eventLog) snapshot() []string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return slices.Clone(log.events)
}

type fakeTSIGKey struct{ Name, Algorithm, Key, ListedID string }

// fakePowerDNSKeyID mirrors PowerDNS apiNameToId: every byte other than an
// ASCII letter, digit, '.', or '-' becomes =XX with uppercase hex.
func fakePowerDNSKeyID(name string) string {
	if !strings.HasSuffix(name, ".") {
		name += "."
	}
	var id strings.Builder
	for _, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' {
			id.WriteByte(c)
			continue
		}
		fmt.Fprintf(&id, "=%02X", c)
	}
	return id.String()
}

// fakePowerDNSKeyName mirrors PowerDNS apiZoneIdToName: =XX accepts only
// uppercase hex, and every other byte passes through unchanged.
func fakePowerDNSKeyName(id string) (string, bool) {
	upperHex := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'A' && c <= 'F' }
	var name strings.Builder
	for i := 0; i < len(id); i++ {
		if id[i] != '=' {
			name.WriteByte(id[i])
			continue
		}
		if i+2 >= len(id) || !upperHex(id[i+1]) || !upperHex(id[i+2]) {
			return "", false
		}
		value, _ := strconv.ParseUint(id[i+1:i+3], 16, 8)
		name.WriteByte(byte(value))
		i += 2
	}
	return fakeKeyLookup(name.String()), true
}

// fakeKeyLookup models PowerDNS's case-insensitive key name comparison.
func fakeKeyLookup(name string) string {
	name = strings.ToLower(name)
	if !strings.HasSuffix(name, ".") {
		name += "."
	}
	return name
}

// fakePowerDNS models the TSIG key and TSIG-ALLOW-AXFR behavior observed in
// the PowerDNS 5.1 spike, including case-insensitive key names and the
// =XX escaping of key IDs.
type fakePowerDNS struct {
	mu            sync.Mutex
	keys          map[string]fakeTSIGKey
	zones         [][2]string
	metadata      map[string][]string
	requests      []string
	bodies        []string
	createStatus  int
	deleteStatus  int
	writeStatus   int
	abortCreate   bool
	abortDelete   bool
	failMetadata  map[string]int
	metadataDelay time.Duration
	// Raw bodies replace the modeled 200 responses of the key list, the
	// zone list, and per-zone metadata reads.
	rawKeys     string
	rawZones    string
	rawMetadata map[string]string
	// gate, when set, runs before each request is served; afterServe runs
	// once a request has changed the modeled state, before its response is
	// sent.
	gate        func(method, path string)
	afterServe  func(method, path string)
	inflight    int
	maxInflight int
	generated   int
	events      *eventLog
	server      *httptest.Server
}

func newFakePowerDNS(t *testing.T, events *eventLog) *fakePowerDNS {
	t.Helper()
	fake := &fakePowerDNS{keys: map[string]fakeTSIGKey{}, metadata: map[string][]string{}, failMetadata: map[string]int{}, rawMetadata: map[string]string{}, events: events}
	fake.server = httptest.NewServer(fake)
	t.Cleanup(fake.server.Close)
	return fake
}

func (fake *fakePowerDNS) addKey(name, algorithm, secret string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.keys[fakeKeyLookup(name)] = fakeTSIGKey{Name: strings.TrimSuffix(strings.ToLower(name), "."), Algorithm: algorithm, Key: secret}
}

// addKeyListedAs stores a key whose listed ID is the given raw value, as a
// misbehaving upstream or an unknown encoding would return it.
func (fake *fakePowerDNS) addKeyListedAs(name, listedID, algorithm, secret string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.keys[fakeKeyLookup(name)] = fakeTSIGKey{Name: name, Algorithm: algorithm, Key: secret, ListedID: listedID}
}

func (fake *fakePowerDNS) removeKey(name string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	delete(fake.keys, fakeKeyLookup(name))
}

func (fake *fakePowerDNS) hasKey(name string) bool {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	_, ok := fake.keys[fakeKeyLookup(name)]
	return ok
}

func (fake *fakePowerDNS) secretOf(name string) string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.keys[fakeKeyLookup(name)].Key
}

func (fake *fakePowerDNS) addZone(id string, values ...string) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.zones = append(fake.zones, [2]string{id, id})
	if len(values) != 0 {
		fake.metadata[id] = values
	}
}

func (fake *fakePowerDNS) transferValues(zone string) []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return slices.Clone(fake.metadata[zone])
}

func (fake *fakePowerDNS) set(apply func(*fakePowerDNS)) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	apply(fake)
}

func (fake *fakePowerDNS) seen() []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return slices.Clone(fake.requests)
}

func (fake *fakePowerDNS) sentBodies() []string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return slices.Clone(fake.bodies)
}

func (fake *fakePowerDNS) writes() []string {
	var writes []string
	for _, request := range fake.seen() {
		if !strings.HasPrefix(request, http.MethodGet+" ") {
			writes = append(writes, request)
		}
	}
	return writes
}

func (fake *fakePowerDNS) peakInflight() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.maxInflight
}

func (fake *fakePowerDNS) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	path := strings.TrimPrefix(request.URL.Path, "/api/v1/servers/localhost")
	body, _ := io.ReadAll(request.Body)
	fake.mu.Lock()
	fake.requests = append(fake.requests, request.Method+" "+path)
	fake.bodies = append(fake.bodies, string(body))
	if fake.events != nil {
		fake.events.add("upstream " + request.Method + " " + path)
	}
	gate, afterServe := fake.gate, fake.afterServe
	fake.mu.Unlock()
	if gate != nil {
		gate(request.Method, path)
	}
	if afterServe == nil {
		fake.serve(w, request, path, body)
		return
	}
	// The response is buffered so afterServe never runs under fake.mu.
	recorded := httptest.NewRecorder()
	fake.serve(recorded, request, path, body)
	afterServe(request.Method, path)
	for name, values := range recorded.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(recorded.Code)
	_, _ = w.Write(recorded.Body.Bytes())
}

func (fake *fakePowerDNS) serve(w http.ResponseWriter, request *http.Request, path string, body []byte) {
	const metadataSuffix = "/metadata/" + transferKeyMetadataKind
	switch {
	case path == "/tsigkeys" && request.Method == http.MethodGet && fake.raw(w, func() string { return fake.rawKeys }):
	case path == "/tsigkeys" && request.Method == http.MethodGet:
		fake.mu.Lock()
		listed := []map[string]string{}
		for _, key := range fake.keys {
			id := key.ListedID
			if id == "" {
				id = fakePowerDNSKeyID(key.Name)
			}
			listed = append(listed, map[string]string{"id": id, "name": key.Name, "algorithm": key.Algorithm, "key": "", "type": "TSIGKey"})
		}
		fake.mu.Unlock()
		writeFakeJSON(w, http.StatusOK, listed)
	case path == "/tsigkeys" && request.Method == http.MethodPost:
		fake.serveCreate(w, body)
	case strings.HasPrefix(path, "/tsigkeys/"):
		fake.serveKey(w, request, strings.TrimPrefix(path, "/tsigkeys/"))
	case path == "/zones" && request.Method == http.MethodGet && fake.raw(w, func() string { return fake.rawZones }):
	case path == "/zones" && request.Method == http.MethodGet:
		fake.mu.Lock()
		zones := []map[string]string{}
		for _, zone := range fake.zones {
			zones = append(zones, map[string]string{"id": zone[0], "name": zone[1], "kind": "Native"})
		}
		fake.mu.Unlock()
		writeFakeJSON(w, http.StatusOK, zones)
	case strings.HasPrefix(path, "/zones/") && strings.HasSuffix(path, metadataSuffix):
		zone := strings.TrimSuffix(strings.TrimPrefix(path, "/zones/"), metadataSuffix)
		fake.serveMetadata(w, request, zone, body)
	default:
		writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "no route"})
	}
}

func (fake *fakePowerDNS) serveCreate(w http.ResponseWriter, body []byte) {
	fake.mu.Lock()
	status, abort := fake.createStatus, fake.abortCreate
	fake.mu.Unlock()
	if abort {
		panic(http.ErrAbortHandler)
	}
	if status != 0 {
		writeFakeJSON(w, status, map[string]string{"error": "rejected"})
		return
	}
	var created api.TSIGKey
	if err := json.Unmarshal(body, &created); err != nil || created.Name == nil {
		writeFakeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
		return
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	id := fakeKeyLookup(*created.Name)
	if _, exists := fake.keys[id]; exists {
		writeFakeJSON(w, http.StatusConflict, map[string]string{"error": "A TSIG key with the name '" + *created.Name + "' already exists"})
		return
	}
	secret := ""
	if created.Key != nil {
		secret = *created.Key
	} else {
		fake.generated++
		secret = fmt.Sprintf("Z2VuZXJhdGVkLXNlY3JldC0%d", fake.generated)
	}
	algorithm := "hmac-md5"
	if created.Algorithm != nil {
		algorithm = *created.Algorithm
	}
	fake.keys[id] = fakeTSIGKey{Name: *created.Name, Algorithm: algorithm, Key: secret}
	writeFakeJSON(w, http.StatusCreated, map[string]string{"id": fakePowerDNSKeyID(*created.Name), "name": *created.Name, "algorithm": algorithm, "key": secret, "type": "TSIGKey"})
}

func (fake *fakePowerDNS) serveKey(w http.ResponseWriter, request *http.Request, rawID string) {
	id, ok := fakePowerDNSKeyName(rawID)
	if !ok {
		writeFakeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid key ID"})
		return
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	key, exists := fake.keys[id]
	switch request.Method {
	case http.MethodGet:
		if !exists {
			writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeFakeJSON(w, http.StatusOK, map[string]string{"id": fakePowerDNSKeyID(strings.TrimSuffix(id, ".")), "name": key.Name, "algorithm": key.Algorithm, "key": key.Key, "type": "TSIGKey"})
	case http.MethodDelete:
		if fake.abortDelete {
			panic(http.ErrAbortHandler)
		}
		if fake.deleteStatus != 0 {
			writeFakeJSON(w, fake.deleteStatus, map[string]string{"error": "rejected"})
			return
		}
		if !exists {
			writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		delete(fake.keys, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeFakeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method"})
	}
}

func (fake *fakePowerDNS) serveMetadata(w http.ResponseWriter, request *http.Request, zone string, body []byte) {
	fake.mu.Lock()
	known := slices.ContainsFunc(fake.zones, func(candidate [2]string) bool { return candidate[0] == zone })
	failure, delay, writeStatus := fake.failMetadata[zone], fake.metadataDelay, fake.writeStatus
	if request.Method == http.MethodGet {
		fake.inflight++
		fake.maxInflight = max(fake.maxInflight, fake.inflight)
	}
	fake.mu.Unlock()
	if request.Method == http.MethodGet {
		defer func() {
			fake.mu.Lock()
			fake.inflight--
			fake.mu.Unlock()
		}()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-request.Context().Done():
				return
			}
		}
	}
	switch {
	case !known:
		writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "Could not find domain"})
	case request.Method == http.MethodGet && failure != 0:
		writeFakeJSON(w, failure, map[string]string{"error": "failed"})
	case request.Method == http.MethodGet && fake.raw(w, func() string { return fake.rawMetadata[zone] }):
	case request.Method != http.MethodGet && writeStatus != 0:
		writeFakeJSON(w, writeStatus, map[string]string{"error": "rejected"})
	case request.Method == http.MethodGet:
		fake.mu.Lock()
		values := slices.Clone(fake.metadata[zone])
		fake.mu.Unlock()
		if values == nil {
			values = []string{}
		}
		writeFakeJSON(w, http.StatusOK, map[string]any{"kind": transferKeyMetadataKind, "metadata": values, "type": "Metadata"})
	case request.Method == http.MethodPut:
		var metadata api.Metadata
		if err := json.Unmarshal(body, &metadata); err != nil || metadata.Metadata == nil {
			writeFakeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
			return
		}
		fake.mu.Lock()
		fake.metadata[zone] = *metadata.Metadata
		fake.mu.Unlock()
		writeFakeJSON(w, http.StatusOK, map[string]any{"kind": transferKeyMetadataKind, "metadata": *metadata.Metadata, "type": "Metadata"})
	case request.Method == http.MethodDelete:
		fake.mu.Lock()
		delete(fake.metadata, zone)
		fake.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}
}

// holdFirstWrite holds the next PowerDNS write until release is called;
// arrived closes when that write reaches PowerDNS.
func (fake *fakePowerDNS) holdFirstWrite() (arrived <-chan struct{}, release func()) {
	reached, released := make(chan struct{}), make(chan struct{})
	var hold, open sync.Once
	fake.set(func(fake *fakePowerDNS) {
		fake.gate = func(method, _ string) {
			if method == http.MethodGet {
				return
			}
			held := false
			hold.Do(func() { held = true; close(reached) })
			if held {
				<-released
			}
		}
	})
	return reached, func() { open.Do(func() { close(released) }) }
}

// holdFirstResponse holds the response to the next request that match
// accepts, after PowerDNS has applied it, until release is called; arrived
// closes when that request has been served.
func (fake *fakePowerDNS) holdFirstResponse(match func(method, path string) bool) (arrived <-chan struct{}, release func()) {
	reached, released := make(chan struct{}), make(chan struct{})
	var hold, open sync.Once
	fake.set(func(fake *fakePowerDNS) {
		fake.afterServe = func(method, path string) {
			if !match(method, path) {
				return
			}
			held := false
			hold.Do(func() { held = true; close(reached) })
			if held {
				<-released
			}
		}
	})
	return reached, func() { open.Do(func() { close(released) }) }
}

func isPowerDNSWrite(method, _ string) bool { return method != http.MethodGet }

// overlapTSIGChanges starts first, holds its PowerDNS write, then starts
// second and releases the write once second waits for a lock or finishes.
// Without serialization, second reads the state first is about to replace.
func overlapTSIGChanges(t *testing.T, fake *fakePowerDNS, waiting func() bool, first, second func() int) (int, int) {
	t.Helper()
	return overlapHeldTSIGChanges(t, fake.holdFirstWrite, waiting, first, second)
}

// overlapHeldTSIGChanges is overlapTSIGChanges with first paused wherever
// hold pauses it.
func overlapHeldTSIGChanges(t *testing.T, hold func() (<-chan struct{}, func()), waiting func() bool, first, second func() int) (int, int) {
	t.Helper()
	arrived, release := hold()
	defer release()
	firstDone, secondDone := make(chan int, 1), make(chan int, 1)
	go func() { firstDone <- first() }()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("the first change never reached its hold")
	}
	go func() { secondDone <- second() }()
	secondStatus, finished := 0, false
	for deadline := time.Now().Add(5 * time.Second); !finished && !waiting() && time.Now().Before(deadline); {
		select {
		case secondStatus = <-secondDone:
			finished = true
		case <-time.After(10 * time.Millisecond):
		}
	}
	release()
	firstStatus := <-firstDone
	if !finished {
		secondStatus = <-secondDone
	}
	return firstStatus, secondStatus
}

// raw writes a configured raw 200 body and reports whether it did.
func (fake *fakePowerDNS) raw(w http.ResponseWriter, body func() string) bool {
	fake.mu.Lock()
	value := body()
	fake.mu.Unlock()
	if value == "" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, value)
	return true
}

func writeFakeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type tsigAuditRecord struct {
	Action, Target string
	Details        map[string]any
}

// tsigStoreStub mirrors the transactional contract of the database store:
// a failed outcome transaction leaves description rows unchanged.
type tsigStoreStub struct {
	mu         sync.Mutex
	rows       map[string]database.TsigKeyDescription
	intents    []database.DNSIntentInput
	outcomes   []database.DNSOutcomeInput
	audits     []tsigAuditRecord
	intentErr  error
	outcomeErr error
	revealErr  error
	lockErr    error
	// Locks are real so overlapping requests serialize as they would in
	// PostgreSQL; lockRequests records each request's locks in order.
	locks        map[database.TSIGLock]*sync.Mutex
	lockRequests [][]database.TSIGLock
	lockWaiters  atomic.Int32
	sequence     int
	events       *eventLog
}

func newTSIGStoreStub(events *eventLog) *tsigStoreStub {
	return &tsigStoreStub{rows: map[string]database.TsigKeyDescription{}, locks: map[database.TSIGLock]*sync.Mutex{}, events: events}
}

func (store *tsigStoreStub) WithTSIGLocks(_ context.Context, locks []database.TSIGLock, fn func(TSIGStore) error) error {
	store.mu.Lock()
	store.lockRequests = append(store.lockRequests, slices.Clone(locks))
	err := store.lockErr
	mutexes := make([]*sync.Mutex, len(locks))
	for index, lock := range locks {
		if store.locks[lock] == nil {
			store.locks[lock] = &sync.Mutex{}
		}
		mutexes[index] = store.locks[lock]
	}
	store.mu.Unlock()
	if err != nil {
		return err
	}
	for _, mutex := range mutexes {
		if !mutex.TryLock() {
			store.lockWaiters.Add(1)
			mutex.Lock()
			store.lockWaiters.Add(-1)
		}
		defer mutex.Unlock()
	}
	return fn(store)
}

func (store *tsigStoreStub) requestedLocks() [][]database.TSIGLock {
	store.mu.Lock()
	defer store.mu.Unlock()
	return slices.Clone(store.lockRequests)
}

func tsigTime(value time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: value.UTC(), Valid: true}
}

func (store *tsigStoreStub) seed(id, name, description, creator string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	store.rows[id] = database.TsigKeyDescription{
		ID: store.nextIDLocked(), Upstream: "primary", PowerDNSKeyID: id, Name: name, Description: description,
		CreatedByIdentityID: creator, UpdatedByIdentityID: creator, CreatedAt: tsigTime(now), UpdatedAt: tsigTime(now),
	}
}

func (store *tsigStoreStub) row(id string) (database.TsigKeyDescription, bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row, ok := store.rows[id]
	return row, ok
}

func (store *tsigStoreStub) set(apply func(*tsigStoreStub)) {
	store.mu.Lock()
	defer store.mu.Unlock()
	apply(store)
}

func (store *tsigStoreStub) snapshot() ([]database.DNSIntentInput, []database.DNSOutcomeInput, []tsigAuditRecord) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return slices.Clone(store.intents), slices.Clone(store.outcomes), slices.Clone(store.audits)
}

func (store *tsigStoreStub) nextIDLocked() string {
	store.sequence++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", 500+store.sequence)
}

func (store *tsigStoreStub) ListTSIGKeyDescriptions(_ context.Context, actor database.Actor, upstreamID string) ([]database.TsigKeyDescription, error) {
	if !actor.Operator {
		return nil, database.ErrForbidden
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	rows := make([]database.TsigKeyDescription, 0, len(store.rows))
	for _, row := range store.rows {
		if row.Upstream == upstreamID {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b database.TsigKeyDescription) int { return strings.Compare(a.PowerDNSKeyID, b.PowerDNSKeyID) })
	return rows, nil
}

func (store *tsigStoreStub) GetTSIGKeyDescription(_ context.Context, _ database.Actor, _, id string) (database.TsigKeyDescription, error) {
	row, ok := store.row(id)
	if !ok {
		return database.TsigKeyDescription{}, database.ErrNotFound
	}
	return row, nil
}

func (store *tsigStoreStub) PutTSIGKeyDescription(_ context.Context, actor database.Actor, input database.TSIGKeyDescriptionInput) (database.TsigKeyDescription, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row, exists := store.rows[input.PowerDNSKeyID]
	if !exists {
		row = database.TsigKeyDescription{ID: store.nextIDLocked(), Upstream: input.Upstream, PowerDNSKeyID: input.PowerDNSKeyID, CreatedByIdentityID: actor.IdentityID, CreatedAt: tsigTime(time.Now())}
	}
	row.Name, row.Description, row.UpdatedByIdentityID, row.UpdatedAt = input.Name, input.Description, actor.IdentityID, tsigTime(time.Now())
	store.rows[input.PowerDNSKeyID] = row
	store.audits = append(store.audits, tsigAuditRecord{"dans.tsig_key_description.update", input.Upstream + ":" + input.PowerDNSKeyID, map[string]any{"name": input.Name, "created": !exists}})
	return row, nil
}

func (store *tsigStoreStub) DeleteTSIGKeyDescription(_ context.Context, _ database.Actor, upstreamID, id string) (database.TsigKeyDescription, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row, exists := store.rows[id]
	if !exists {
		return database.TsigKeyDescription{}, database.ErrNotFound
	}
	delete(store.rows, id)
	store.audits = append(store.audits, tsigAuditRecord{"dans.tsig_key_description.delete", upstreamID + ":" + id, map[string]any{"name": row.Name}})
	return row, nil
}

func (store *tsigStoreStub) RecordTSIGKeyReveal(_ context.Context, _ database.Actor, upstreamID, id string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.revealErr != nil {
		return store.revealErr
	}
	store.audits = append(store.audits, tsigAuditRecord{"dans.tsig_key.reveal", upstreamID + ":" + id, map[string]any{}})
	if store.events != nil {
		store.events.add("audit dans.tsig_key.reveal committed")
	}
	return nil
}

func (store *tsigStoreStub) CreateDNSIntent(_ context.Context, _ database.Actor, input database.DNSIntentInput) (database.DNSIntent, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.intentErr != nil {
		return database.DNSIntent{}, store.intentErr
	}
	store.intents = append(store.intents, input)
	return database.DNSIntent{EventID: store.nextIDLocked(), OperationID: store.nextIDLocked(), Deadline: input.Deadline}, nil
}

func (store *tsigStoreStub) RecordDNSOutcome(_ context.Context, input database.DNSOutcomeInput) (database.DNSOutcome, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.outcomeErr != nil {
		return database.DNSOutcome{}, store.outcomeErr
	}
	store.outcomes = append(store.outcomes, input)
	return database.DNSOutcome{}, nil
}

func (store *tsigStoreStub) RecordTSIGKeyCreateOutcome(_ context.Context, actor database.Actor, input database.DNSOutcomeInput, description database.TSIGKeyDescriptionInput) (database.DNSOutcome, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.outcomeErr != nil {
		return database.DNSOutcome{}, store.outcomeErr
	}
	store.outcomes = append(store.outcomes, input)
	now := tsigTime(time.Now())
	store.rows[description.PowerDNSKeyID] = database.TsigKeyDescription{
		ID: store.nextIDLocked(), Upstream: description.Upstream, PowerDNSKeyID: description.PowerDNSKeyID,
		Name: description.Name, Description: description.Description,
		CreatedByIdentityID: actor.IdentityID, UpdatedByIdentityID: actor.IdentityID, CreatedAt: now, UpdatedAt: now,
	}
	return database.DNSOutcome{}, nil
}

func (store *tsigStoreStub) RecordTSIGKeyDeleteOutcome(_ context.Context, input database.DNSOutcomeInput, _, id string, removed bool) (database.DNSOutcome, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.outcomeErr != nil {
		return database.DNSOutcome{}, store.outcomeErr
	}
	store.outcomes = append(store.outcomes, input)
	if removed {
		delete(store.rows, id)
	}
	return database.DNSOutcome{}, nil
}

type tsigHarness struct {
	t        *testing.T
	events   *eventLog
	pdns     *fakePowerDNS
	store    *tsigStoreStub
	failures *recordingAuditFailureReporter
	handler  http.Handler
}

func newTSIGHarness(t *testing.T, timeout time.Duration) *tsigHarness {
	t.Helper()
	events := &eventLog{}
	harness := &tsigHarness{t: t, events: events, pdns: newFakePowerDNS(t, events), store: newTSIGStoreStub(events), failures: &recordingAuditFailureReporter{}}
	client, err := upstream.New(upstream.TransportConfig{URL: harness.pdns.server.URL, Timeout: 5 * time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatalf("construct upstream client: %v", err)
	}
	strict, err := NewTSIGHandler(harness.store, client, "primary", timeout, harness.failures, &strictFallback{})
	if err != nil {
		t.Fatalf("NewTSIGHandler: %v", err)
	}
	harness.handler = api.HandlerWithOptions(NewGeneratedServer(strict), api.StdHTTPServerOptions{BaseURL: "/api/v1"})
	return harness
}

const tsigBase = "/api/v1/dans/servers/localhost"

func (harness *tsigHarness) do(method, path, body string) *httptest.ResponseRecorder {
	return harness.send(operatorRequest(method, tsigBase+path, requestBody(body)))
}

func (harness *tsigHarness) doAsNonOperator(method, path, body string) *httptest.ResponseRecorder {
	return harness.send(actorRequest(method, tsigBase+path, requestBody(body)))
}

func (harness *tsigHarness) send(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	harness.handler.ServeHTTP(response, request)
	return response
}

func requestBody(body string) []byte {
	if body == "" {
		return nil
	}
	return []byte(body)
}

func operatorRequest(method, target string, body []byte) *http.Request {
	request := actorRequest(method, target, body)
	actor, _ := ActorFromContext(request.Context())
	actor.Operator = true
	return request.WithContext(context.WithValue(request.Context(), actorKey, actor))
}

func decodeTSIGResponse[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	if response.Code != status {
		t.Fatalf("status = %d, want %d; body=%s", response.Code, status, response.Body.String())
	}
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %T: %v; body=%s", value, err, response.Body.String())
	}
	return value
}
