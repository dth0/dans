package httpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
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
	putStatus     int
	deleteStatus  int
	writeStatus   int
	keyReadStatus int
	abortCreate   bool
	abortPut      bool
	abortDelete   bool
	failMetadata  map[string]int
	// failWrites fails metadata writes to the given zones.
	failWrites    map[string]int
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
	fake := &fakePowerDNS{keys: map[string]fakeTSIGKey{}, metadata: map[string][]string{}, failMetadata: map[string]int{}, failWrites: map[string]int{}, rawMetadata: map[string]string{}, events: events}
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

func (fake *fakePowerDNS) algorithmOf(name string) string {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.keys[fakeKeyLookup(name)].Algorithm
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

// removeZone deletes a zone with its metadata, as PowerDNS does.
func (fake *fakePowerDNS) removeZone(id string) bool {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	index := slices.IndexFunc(fake.zones, func(zone [2]string) bool { return zone[0] == id })
	if index < 0 {
		return false
	}
	fake.zones = slices.Delete(fake.zones, index, index+1)
	delete(fake.metadata, id)
	return true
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
	kind := transferKeyMetadataKind
	if strings.HasSuffix(path, "/metadata/"+axfrMetadataKind) {
		kind = axfrMetadataKind
	}
	metadataSuffix := "/metadata/" + kind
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
		fake.serveKey(w, request, strings.TrimPrefix(path, "/tsigkeys/"), body)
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
		fake.serveMetadata(w, request, zone, kind, body)
	case path == "/zones" && request.Method == http.MethodPost:
		var zone struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &zone); err != nil || zone.Name == "" {
			writeFakeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": "invalid zone"})
			return
		}
		fake.mu.Lock()
		fake.zones = append(fake.zones, [2]string{zone.Name, zone.Name})
		fake.mu.Unlock()
		writeFakeJSON(w, http.StatusCreated, map[string]string{"id": zone.Name, "name": zone.Name, "kind": "Native"})
	case strings.HasPrefix(path, "/zones/") && request.Method == http.MethodDelete && !strings.Contains(strings.TrimPrefix(path, "/zones/"), "/"):
		if !fake.removeZone(strings.TrimPrefix(path, "/zones/")) {
			writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "Could not find domain"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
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

func (fake *fakePowerDNS) serveKey(w http.ResponseWriter, request *http.Request, rawID string, body []byte) {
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
		if fake.keyReadStatus != 0 {
			writeFakeJSON(w, fake.keyReadStatus, map[string]string{"error": "failed"})
			return
		}
		if !exists {
			writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeFakeJSON(w, http.StatusOK, map[string]string{"id": fakePowerDNSKeyID(strings.TrimSuffix(id, ".")), "name": key.Name, "algorithm": key.Algorithm, "key": key.Key, "type": "TSIGKey"})
	case http.MethodPut:
		if fake.abortPut {
			panic(http.ErrAbortHandler)
		}
		if fake.putStatus != 0 {
			writeFakeJSON(w, fake.putStatus, map[string]string{"error": "rejected"})
			return
		}
		var replaced api.TSIGKey
		if err := json.Unmarshal(body, &replaced); err != nil {
			writeFakeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
			return
		}
		if !exists {
			writeFakeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if replaced.Algorithm != nil {
			key.Algorithm = *replaced.Algorithm
		}
		if replaced.Key != nil {
			key.Key = *replaced.Key
		}
		fake.keys[id] = key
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

func (fake *fakePowerDNS) serveMetadata(w http.ResponseWriter, request *http.Request, zone, kind string, body []byte) {
	fake.mu.Lock()
	known := slices.ContainsFunc(fake.zones, func(candidate [2]string) bool { return candidate[0] == zone })
	failure, delay, writeStatus := fake.failMetadata[zone], fake.metadataDelay, fake.writeStatus
	if status := fake.failWrites[zone]; status != 0 {
		writeStatus = status
	}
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
		writeFakeJSON(w, http.StatusOK, map[string]any{"kind": kind, "metadata": values, "type": "Metadata"})
	case request.Method == http.MethodPut:
		var metadata api.Metadata
		if err := json.Unmarshal(body, &metadata); err != nil || metadata.Metadata == nil {
			writeFakeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad body"})
			return
		}
		fake.mu.Lock()
		fake.metadata[zone] = *metadata.Metadata
		fake.mu.Unlock()
		writeFakeJSON(w, http.StatusOK, map[string]any{"kind": kind, "metadata": *metadata.Metadata, "type": "Metadata"})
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
// each record change commits with its intent, a definite upstream failure
// applies the change's undo with the outcome, and switching the mode on
// starts a new epoch that drops earlier records.
type tsigStoreStub struct {
	mu          sync.Mutex
	mode        database.TSIGMode
	keys        map[string]database.TsigManagedKey
	attachments []database.ListTSIGManagedAttachmentsRow
	undos       map[*database.TSIGUndo]func()
	intents     []database.DNSIntentInput
	outcomes    []database.DNSOutcomeInput
	audits      []tsigAuditRecord
	intentErr   error
	outcomeErr  error
	revealErr   error
	listErr     error
	lockErr     error
	switchErr   error
	// Locks are real so overlapping requests serialize as they would in
	// PostgreSQL; lockRequests records each request's locks in order.
	modeLock     sync.RWMutex
	locks        map[database.TSIGLock]*sync.Mutex
	lockRequests [][]database.TSIGLock
	lockWaiters  atomic.Int32
	// onLock, when set, runs as each locked change starts, before it waits.
	onLock   func()
	sequence int
	events   *eventLog
}

func newTSIGStoreStub(events *eventLog) *tsigStoreStub {
	return &tsigStoreStub{
		mode: database.TSIGMode{On: true, Epoch: 1}, keys: map[string]database.TsigManagedKey{},
		undos: map[*database.TSIGUndo]func(){}, locks: map[database.TSIGLock]*sync.Mutex{}, events: events,
	}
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
	onLock := store.onLock
	store.mu.Unlock()
	if err != nil {
		return err
	}
	if onLock != nil {
		onLock()
	}
	if !store.modeLock.TryRLock() {
		store.lockWaiters.Add(1)
		store.modeLock.RLock()
		store.lockWaiters.Add(-1)
	}
	defer store.modeLock.RUnlock()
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

func (store *tsigStoreStub) WithTSIGModeSwitchLock(_ context.Context, fn func(TSIGStore) error) error {
	store.mu.Lock()
	err := store.switchErr
	store.mu.Unlock()
	if err != nil {
		return err
	}
	if !store.modeLock.TryLock() {
		store.lockWaiters.Add(1)
		store.modeLock.Lock()
		store.lockWaiters.Add(-1)
	}
	defer store.modeLock.Unlock()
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

func (store *tsigStoreStub) currentMode() database.TSIGMode {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.mode
}

// seedKey records a managed key in the current epoch.
func (store *tsigStoreStub) seedKey(name, algorithm, secret, description string) database.TsigManagedKey {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := tsigTime(time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC))
	row := database.TsigManagedKey{
		ID: store.nextIDLocked(), Epoch: store.mode.Epoch, Upstream: "primary", Name: fakeKeyLookup(name), Algorithm: algorithm,
		Secret: secret, Description: description, CreatedByIdentityID: testIdentityID, UpdatedByIdentityID: testIdentityID,
		CreatedAt: now, UpdatedAt: now,
	}
	store.keys[row.Name] = row
	return row
}

// seedAttachment records an attachment of a managed key in the current epoch.
func (store *tsigStoreStub) seedAttachment(zone, key string) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row := store.keys[fakeKeyLookup(key)]
	store.attachments = append(store.attachments, database.ListTSIGManagedAttachmentsRow{
		Epoch: row.Epoch, Upstream: "primary", ZoneName: zone, KeyID: row.ID, KeyName: row.Name, CreatedByIdentityID: testIdentityID,
	})
}

func (store *tsigStoreStub) key(name string) (database.TsigManagedKey, bool) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row, ok := store.keys[fakeKeyLookup(name)]
	return row, ok
}

// attached lists the recorded attachments as zone/key pairs.
func (store *tsigStoreStub) attached() []string {
	store.mu.Lock()
	defer store.mu.Unlock()
	pairs := make([]string, 0, len(store.attachments))
	for _, attachment := range store.attachments {
		pairs = append(pairs, attachment.ZoneName+"/"+attachment.KeyName)
	}
	slices.Sort(pairs)
	return pairs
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

func (store *tsigStoreStub) GetTSIGMode(context.Context) (database.TSIGMode, error) {
	return store.currentMode(), nil
}

func (store *tsigStoreStub) SwitchTSIGMode(_ context.Context, actor database.Actor, on bool) (database.TSIGMode, bool, error) {
	if !actor.Operator {
		return database.TSIGMode{}, false, database.ErrForbidden
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.mode.On == on {
		return store.mode, false, nil
	}
	action := "dans.tsig_mode.disable"
	if on {
		action = "dans.tsig_mode.enable"
		store.mode.Epoch++
		maps.DeleteFunc(store.keys, func(_ string, row database.TsigManagedKey) bool { return row.Epoch < store.mode.Epoch })
		store.attachments = slices.DeleteFunc(store.attachments, func(row database.ListTSIGManagedAttachmentsRow) bool { return row.Epoch < store.mode.Epoch })
	}
	changedBy, changedAt := actor.IdentityID, time.Now()
	store.mode.On, store.mode.ChangedBy, store.mode.ChangedAt = on, &changedBy, &changedAt
	store.audits = append(store.audits, tsigAuditRecord{action, "tsig_mode", map[string]any{"epoch": store.mode.Epoch}})
	return store.mode, true, nil
}

func (store *tsigStoreStub) ListTSIGManagedKeys(_ context.Context, actor database.Actor, upstreamID string, epoch int64) ([]database.TsigManagedKey, error) {
	if !actor.Operator {
		return nil, database.ErrForbidden
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.listErr != nil {
		return nil, store.listErr
	}
	rows := []database.TsigManagedKey{}
	for _, row := range store.keys {
		if row.Upstream == upstreamID && row.Epoch == epoch {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b database.TsigManagedKey) int { return strings.Compare(a.Name, b.Name) })
	return rows, nil
}

func (store *tsigStoreStub) GetTSIGManagedKey(_ context.Context, _ database.Actor, upstreamID string, epoch int64, name string) (database.TsigManagedKey, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.events != nil {
		store.events.add("store read " + name)
	}
	row, ok := store.keys[name]
	if !ok || row.Upstream != upstreamID || row.Epoch != epoch {
		return database.TsigManagedKey{}, database.ErrNotFound
	}
	return row, nil
}

func (store *tsigStoreStub) ListTSIGManagedAttachments(_ context.Context, actor database.Actor, upstreamID string, epoch int64, zoneName string) ([]database.ListTSIGManagedAttachmentsRow, error) {
	if !actor.Operator {
		return nil, database.ErrForbidden
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.listErr != nil {
		return nil, store.listErr
	}
	var rows []database.ListTSIGManagedAttachmentsRow
	for _, row := range store.attachments {
		if row.Upstream == upstreamID && row.Epoch == epoch && (zoneName == "" || row.ZoneName == zoneName) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

// changeLocked commits a record change with its intent, or neither.
func (store *tsigStoreStub) changeLocked(input database.DNSIntentInput, change func() func()) (database.DNSIntent, *database.TSIGUndo, error) {
	if store.intentErr != nil {
		return database.DNSIntent{}, nil, store.intentErr
	}
	store.intents = append(store.intents, input)
	intent := database.DNSIntent{EventID: store.nextIDLocked(), OperationID: store.nextIDLocked(), Deadline: input.Deadline}
	revert := change()
	if revert == nil {
		return intent, nil, nil
	}
	undo := &database.TSIGUndo{}
	store.undos[undo] = revert
	return intent, undo, nil
}

func (store *tsigStoreStub) CreateTSIGManagedKey(_ context.Context, actor database.Actor, input database.TSIGManagedKeyInput, intentInput database.DNSIntentInput) (database.TsigManagedKey, database.DNSIntent, *database.TSIGUndo, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	now := tsigTime(time.Now())
	row := database.TsigManagedKey{
		ID: store.nextIDLocked(), Epoch: input.Epoch, Upstream: input.Upstream, Name: input.Name, Algorithm: input.Algorithm,
		Secret: input.Secret, Description: input.Description, CreatedByIdentityID: actor.IdentityID, UpdatedByIdentityID: actor.IdentityID,
		CreatedAt: now, UpdatedAt: now,
	}
	intent, undo, err := store.changeLocked(intentInput, func() func() {
		store.keys[row.Name] = row
		return func() { delete(store.keys, row.Name) }
	})
	return row, intent, undo, err
}

func (store *tsigStoreStub) RotateTSIGManagedKey(_ context.Context, actor database.Actor, previous database.TsigManagedKey, secret string, intentInput database.DNSIntentInput) (database.TsigManagedKey, database.DNSIntent, *database.TSIGUndo, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	row := previous
	row.Secret, row.UpdatedByIdentityID, row.UpdatedAt = secret, actor.IdentityID, tsigTime(time.Now())
	intent, undo, err := store.changeLocked(intentInput, func() func() {
		store.keys[row.Name] = row
		return func() { store.keys[row.Name] = previous }
	})
	return row, intent, undo, err
}

func (store *tsigStoreStub) DescribeTSIGManagedKey(_ context.Context, actor database.Actor, key database.TsigManagedKey, description string) (database.TsigManagedKey, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	key.Description, key.UpdatedByIdentityID, key.UpdatedAt = description, actor.IdentityID, tsigTime(time.Now())
	store.keys[key.Name] = key
	store.audits = append(store.audits, tsigAuditRecord{"dans.tsig_key_description.update", key.Upstream + ":" + key.Name, map[string]any{"name": key.Name}})
	return key, nil
}

func (store *tsigStoreStub) DeleteTSIGManagedKey(_ context.Context, _ database.Actor, key database.TsigManagedKey, intentInput database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.changeLocked(intentInput, func() func() {
		removed := slices.Clone(store.attachments)
		delete(store.keys, key.Name)
		store.attachments = slices.DeleteFunc(store.attachments, func(row database.ListTSIGManagedAttachmentsRow) bool { return row.KeyID == key.ID })
		return func() { store.keys[key.Name], store.attachments = key, removed }
	})
}

func (store *tsigStoreStub) attachmentIndexLocked(key database.TsigManagedKey, zoneName string) int {
	return slices.IndexFunc(store.attachments, func(row database.ListTSIGManagedAttachmentsRow) bool {
		return row.KeyID == key.ID && row.ZoneName == zoneName && row.Epoch == key.Epoch
	})
}

func (store *tsigStoreStub) insertAttachmentLocked(actor database.Actor, key database.TsigManagedKey, zoneName string) {
	store.attachments = append(store.attachments, database.ListTSIGManagedAttachmentsRow{
		Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID, KeyName: key.Name, CreatedByIdentityID: actor.IdentityID,
	})
}

func (store *tsigStoreStub) removeAttachmentLocked(key database.TsigManagedKey, zoneName string) bool {
	index := store.attachmentIndexLocked(key, zoneName)
	if index < 0 {
		return false
	}
	store.attachments = slices.Delete(store.attachments, index, index+1)
	return true
}

func (store *tsigStoreStub) AttachTSIGManagedKey(_ context.Context, actor database.Actor, key database.TsigManagedKey, zoneName string, intentInput database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.changeLocked(intentInput, func() func() {
		if store.attachmentIndexLocked(key, zoneName) >= 0 {
			return nil
		}
		store.insertAttachmentLocked(actor, key, zoneName)
		return func() { store.removeAttachmentLocked(key, zoneName) }
	})
}

func (store *tsigStoreStub) DetachTSIGManagedKey(_ context.Context, actor database.Actor, key database.TsigManagedKey, zoneName string, intentInput database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.changeLocked(intentInput, func() func() {
		if !store.removeAttachmentLocked(key, zoneName) {
			return nil
		}
		return func() { store.insertAttachmentLocked(actor, key, zoneName) }
	})
}

func (store *tsigStoreStub) RecordTSIGManagedAttachment(_ context.Context, actor database.Actor, key database.TsigManagedKey, zoneName string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.attachmentIndexLocked(key, zoneName) >= 0 {
		return nil
	}
	store.insertAttachmentLocked(actor, key, zoneName)
	store.audits = append(store.audits, tsigAuditRecord{"dans.zone_transfer_key.record", key.Upstream + ":" + zoneName, map[string]any{"tsig_key_id": key.Name}})
	return nil
}

func (store *tsigStoreStub) ForgetTSIGManagedAttachment(_ context.Context, _ database.Actor, key database.TsigManagedKey, zoneName string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.removeAttachmentLocked(key, zoneName) {
		store.audits = append(store.audits, tsigAuditRecord{"dans.zone_transfer_key.forget", key.Upstream + ":" + zoneName, map[string]any{"tsig_key_id": key.Name}})
	}
	return nil
}

func (store *tsigStoreStub) RecordTSIGChangeOutcome(_ context.Context, input database.DNSOutcomeInput, undo *database.TSIGUndo) (database.DNSOutcome, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.outcomeErr != nil {
		return database.DNSOutcome{}, store.outcomeErr
	}
	store.outcomes = append(store.outcomes, input)
	if revert := store.undos[undo]; input.Result == "failed" && revert != nil {
		revert()
	}
	delete(store.undos, undo)
	return database.DNSOutcome{}, nil
}

func (store *tsigStoreStub) RecordTSIGKeyReveal(_ context.Context, _ database.Actor, upstreamID string, epoch int64, name string) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.revealErr != nil {
		return store.revealErr
	}
	if row, ok := store.keys[name]; !ok || row.Upstream != upstreamID || row.Epoch != epoch {
		return database.ErrNotFound
	}
	store.audits = append(store.audits, tsigAuditRecord{"dans.tsig_key.reveal", upstreamID + ":" + name, map[string]any{}})
	if store.events != nil {
		store.events.add("audit dans.tsig_key.reveal committed")
	}
	return nil
}

func (store *tsigStoreStub) CreateDNSIntent(_ context.Context, _ database.Actor, input database.DNSIntentInput) (database.DNSIntent, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	intent, _, err := store.changeLocked(input, func() func() { return nil })
	return intent, err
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
	return newTSIGHarnessWithGate(t, timeout, true)
}

// newTSIGHarnessWithGate starts with the mode on in epoch 1;
// featureModeAllowed is the instance's feature_mode_allowed setting.
func newTSIGHarnessWithGate(t *testing.T, timeout time.Duration, featureModeAllowed bool) *tsigHarness {
	t.Helper()
	events := &eventLog{}
	harness := &tsigHarness{t: t, events: events, pdns: newFakePowerDNS(t, events), store: newTSIGStoreStub(events), failures: &recordingAuditFailureReporter{}}
	client, err := upstream.New(upstream.TransportConfig{URL: harness.pdns.server.URL, Timeout: 5 * time.Second}, httpapi.NewSecret("upstream-key"))
	if err != nil {
		t.Fatalf("construct upstream client: %v", err)
	}
	strict, err := NewTSIGHandler(harness.store, client, "primary", timeout, harness.failures, featureModeAllowed, &strictFallback{})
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

// send serves request with the mode its authorization snapshot reads now.
func (harness *tsigHarness) send(request *http.Request) *httptest.ResponseRecorder {
	mode := harness.store.currentMode()
	return harness.sendWithSnapshot(request, mode.On, mode.Epoch)
}

// sendWithSnapshot serves request as if its authorization snapshot read the
// given mode, whatever the store holds now.
func (harness *tsigHarness) sendWithSnapshot(request *http.Request, on bool, epoch int64) *httptest.ResponseRecorder {
	actor, _ := ActorFromContext(request.Context())
	actor.TSIGManaged, actor.TSIGEpoch = on, epoch
	request = request.WithContext(context.WithValue(request.Context(), actorKey, actor))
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
