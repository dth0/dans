package httpserver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/page"
	"github.com/ncode/dans/internal/tsigkey"
	"github.com/ncode/dans/internal/upstream"
)

const (
	transferKeyMetadataKind = "TSIG-ALLOW-AXFR"
	// Key and zone lists are read whole; 400 zones fit well within this bound.
	maxTSIGListBytes    = 8 << 20
	tsigScanConcurrency = 8
	powerDNSServerID    = api.ServerId("localhost")
)

var (
	errTSIGModeDisabled = httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "managed TSIG mode is disabled")
	errTSIGEpochChanged = httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "managed TSIG mode was switched during the request; retry")
)

// TSIGStore persists the TSIG mode, managed keys and attachments, and the
// audit records of TSIG operations.
type TSIGStore interface {
	GetTSIGMode(context.Context) (database.TSIGMode, error)
	SwitchTSIGMode(context.Context, database.Actor, bool) (database.TSIGMode, bool, error)
	ListTSIGManagedKeys(context.Context, database.Actor, string, int64) ([]database.TsigManagedKey, error)
	GetTSIGManagedKey(context.Context, database.Actor, string, int64, string) (database.TsigManagedKey, error)
	ListTSIGManagedAttachments(context.Context, database.Actor, string, int64, string) ([]database.ListTSIGManagedAttachmentsRow, error)
	CreateTSIGManagedKey(context.Context, database.Actor, database.TSIGManagedKeyInput, database.DNSIntentInput) (database.TsigManagedKey, database.DNSIntent, *database.TSIGUndo, error)
	RotateTSIGManagedKey(context.Context, database.Actor, database.TsigManagedKey, string, database.DNSIntentInput) (database.TsigManagedKey, database.DNSIntent, *database.TSIGUndo, error)
	DescribeTSIGManagedKey(context.Context, database.Actor, database.TsigManagedKey, string) (database.TsigManagedKey, error)
	DeleteTSIGManagedKey(context.Context, database.Actor, database.TsigManagedKey, database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error)
	AttachTSIGManagedKey(context.Context, database.Actor, database.TsigManagedKey, string, database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error)
	DetachTSIGManagedKey(context.Context, database.Actor, database.TsigManagedKey, string, database.DNSIntentInput) (database.DNSIntent, *database.TSIGUndo, error)
	RecordTSIGManagedAttachment(context.Context, database.Actor, database.TsigManagedKey, string) error
	ForgetTSIGManagedAttachment(context.Context, database.Actor, database.TsigManagedKey, string) error
	RecordTSIGChangeOutcome(context.Context, database.DNSOutcomeInput, *database.TSIGUndo) (database.DNSOutcome, error)
	RecordTSIGKeyReveal(context.Context, database.Actor, string, int64, string) error
	CreateDNSIntent(context.Context, database.Actor, database.DNSIntentInput) (database.DNSIntent, error)
	RecordDNSOutcome(context.Context, database.DNSOutcomeInput) (database.DNSOutcome, error)
	// WithTSIGLocks runs fn while holding the shared mode lock and then locks,
	// in order, across every API instance. fn makes all of its store calls
	// through the store it receives.
	WithTSIGLocks(context.Context, []database.TSIGLock, func(TSIGStore) error) error
	// WithTSIGModeSwitchLock runs fn while holding the mode lock exclusively.
	WithTSIGModeSwitchLock(context.Context, func(TSIGStore) error) error
}

// databaseTSIGStore runs each locked change on the connection holding its
// locks.
type databaseTSIGStore struct{ *database.Store }

func (store databaseTSIGStore) WithTSIGLocks(ctx context.Context, locks []database.TSIGLock, fn func(TSIGStore) error) error {
	return store.Store.WithTSIGLocks(ctx, locks, func(locked *database.Store) error { return fn(databaseTSIGStore{locked}) })
}

func (store databaseTSIGStore) WithTSIGModeSwitchLock(ctx context.Context, fn func(TSIGStore) error) error {
	return store.Store.WithTSIGModeSwitchLock(ctx, func(locked *database.Store) error { return fn(databaseTSIGStore{locked}) })
}

// TSIGHandler implements the TSIG mode and the managed TSIG key and
// transfer-key operations. While the mode is on, the database holds managed
// keys, secrets, and attachments, and every change is pushed to PowerDNS once.
type TSIGHandler struct {
	api.StrictServerInterface
	store         TSIGStore
	upstream      *upstream.Client
	upstreamID    string
	timeout       time.Duration
	auditFailures AuditFailureReporter
	// featureModeAllowed is the instance's feature_mode_allowed setting,
	// which lets it turn the mode on.
	featureModeAllowed bool
}

func NewTSIGHandler(store TSIGStore, client *upstream.Client, upstreamID string, timeout time.Duration, auditFailures AuditFailureReporter, featureModeAllowed bool, next api.StrictServerInterface) (*TSIGHandler, error) {
	if store == nil || client == nil || upstreamID == "" || timeout <= 0 || auditFailures == nil || next == nil {
		return nil, errors.New("TSIG HTTP handler: missing dependency")
	}
	return &TSIGHandler{StrictServerInterface: next, store: store, upstream: client, upstreamID: upstreamID, timeout: timeout, auditFailures: auditFailures, featureModeAllowed: featureModeAllowed}, nil
}

type upstreamTSIGKey struct {
	// Canonical is the canonical key name, the key's identity inside DANS.
	Canonical string
	Name      string
	Algorithm string
}

func (h *TSIGHandler) GetTSIGMode(ctx context.Context, _ api.GetTSIGModeRequestObject) (api.GetTSIGModeResponseObject, error) {
	mode, err := h.readMode(ctx)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetTSIGModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetTSIGMode200JSONResponse(mode), nil
}

func (h *TSIGHandler) readMode(ctx context.Context) (api.TSIGMode, error) {
	if _, err := serverOperator(ctx, string(powerDNSServerID)); err != nil {
		return api.TSIGMode{}, err
	}
	mode, err := h.store.GetTSIGMode(ctx)
	if err != nil {
		return api.TSIGMode{}, err
	}
	return h.tsigMode(mode), nil
}

func (h *TSIGHandler) EnableTSIGMode(ctx context.Context, _ api.EnableTSIGModeRequestObject) (api.EnableTSIGModeResponseObject, error) {
	result, err := h.switchMode(ctx, true)
	if err != nil {
		body, status := strictAPIError(err)
		return api.EnableTSIGModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.EnableTSIGMode200JSONResponse(result), nil
}

func (h *TSIGHandler) DisableTSIGMode(ctx context.Context, _ api.DisableTSIGModeRequestObject) (api.DisableTSIGModeResponseObject, error) {
	result, err := h.switchMode(ctx, false)
	if err != nil {
		body, status := strictAPIError(err)
		return api.DisableTSIGModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DisableTSIGMode200JSONResponse(result), nil
}

// switchMode holds the mode lock exclusively, so the switch waits for managed
// changes in progress and blocks new ones until it commits.
func (h *TSIGHandler) switchMode(ctx context.Context, on bool) (api.TSIGModeSwitch, error) {
	actor, err := serverOperator(ctx, string(powerDNSServerID))
	if err != nil {
		return api.TSIGModeSwitch{}, err
	}
	if on && !h.featureModeAllowed {
		return api.TSIGModeSwitch{}, httpapi.NewDetailedError(httpapi.KindForbidden, database.ErrForbidden,
			"this instance's configuration does not allow enabling feature modes (feature_mode_allowed)")
	}
	var mode database.TSIGMode
	var changed bool
	err = h.store.WithTSIGModeSwitchLock(ctx, func(store TSIGStore) error {
		var err error
		mode, changed, err = store.SwitchTSIGMode(ctx, actor, on)
		return err
	})
	if errors.Is(err, database.ErrTSIGLockUnavailable) {
		return api.TSIGModeSwitch{}, httpapi.NewDetailedError(httpapi.KindUnavailable, err, "a TSIG change is in progress; retry later")
	}
	if err != nil {
		return api.TSIGModeSwitch{}, err
	}
	AccessMetadataFromContext(ctx).SetResourceID("tsig_mode")
	current := h.tsigMode(mode)
	return api.TSIGModeSwitch{
		Mode: api.TSIGModeSwitchMode(current.Mode), Epoch: current.Epoch, EnableAllowed: current.EnableAllowed,
		ChangedBy: current.ChangedBy, ChangedAt: current.ChangedAt, Changed: changed,
	}, nil
}

func (h *TSIGHandler) tsigMode(mode database.TSIGMode) api.TSIGMode {
	result := api.TSIGMode{
		Mode: "off", Epoch: mode.Epoch, EnableAllowed: h.featureModeAllowed,
		ChangedBy: nullable.NewNullNullable[api.NullableResourceID](), ChangedAt: nullable.NewNullNullable[api.NullableTimestamp](),
	}
	if mode.On {
		result.Mode = "on"
	}
	if mode.ChangedBy != nil {
		result.ChangedBy = tsigActorID(*mode.ChangedBy)
	}
	if mode.ChangedAt != nil {
		result.ChangedAt = nullableTimestamp(true, *mode.ChangedAt)
	}
	return result
}

func (h *TSIGHandler) ListTSIGKeyDescriptions(ctx context.Context, request api.ListTSIGKeyDescriptionsRequestObject) (api.ListTSIGKeyDescriptionsResponseObject, error) {
	result, err := h.listKeys(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.ListTSIGKeyDescriptionsdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.ListTSIGKeyDescriptions200JSONResponse(result), nil
}

func (h *TSIGHandler) listKeys(ctx context.Context, request api.ListTSIGKeyDescriptionsRequestObject) (api.ManagedTSIGKeyPage, error) {
	actor, err := h.managed(ctx, request.ServerId)
	if err != nil {
		return api.ManagedTSIGKeyPage{}, err
	}
	limit, err := page.NormalizeLimit(intValue(request.Params.Limit))
	if err != nil {
		return api.ManagedTSIGKeyPage{}, database.ErrInvalid
	}
	prefix := ""
	if request.Params.NamePrefix != nil {
		prefix = *request.Params.NamePrefix
	}
	after, err := decodeTSIGCursor(request.Params.Cursor, prefix)
	if err != nil {
		return api.ManagedTSIGKeyPage{}, err
	}
	rows, err := h.store.ListTSIGManagedKeys(ctx, actor, h.upstreamID, actor.TSIGEpoch)
	if err != nil {
		return api.ManagedTSIGKeyPage{}, err
	}
	keys, err := h.listUpstreamKeys(ctx)
	if err != nil {
		return api.ManagedTSIGKeyPage{}, err
	}
	merged := mergeTSIGKeys(keys, rows)
	lowered := strings.ToLower(prefix)
	items := make([]api.ManagedTSIGKey, 0, min(limit, len(merged)))
	next := nullable.NewNullNullable[api.NullableString]()
	for _, item := range merged {
		if after != "" && item.Id <= after || !strings.HasPrefix(strings.ToLower(item.Name), lowered) {
			continue
		}
		if len(items) == limit {
			cursor, err := encodeTSIGCursor(prefix, items[len(items)-1].Id)
			if err != nil {
				return api.ManagedTSIGKeyPage{}, err
			}
			next = nullable.NewNullableWithValue(api.NullableString(cursor))
			break
		}
		items = append(items, item)
	}
	return api.ManagedTSIGKeyPage{Items: items, NextCursor: next}, nil
}

func (h *TSIGHandler) GetDescribedTSIGKey(ctx context.Context, request api.GetDescribedTSIGKeyRequestObject) (api.GetDescribedTSIGKeyResponseObject, error) {
	item, err := h.getKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetDescribedTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetDescribedTSIGKey200JSONResponse(item), nil
}

func (h *TSIGHandler) getKey(ctx context.Context, serverID, rawID string) (api.ManagedTSIGKey, error) {
	actor, name, err := h.managedKey(ctx, serverID, rawID)
	if err != nil {
		return api.ManagedTSIGKey{}, err
	}
	row, err := h.store.GetTSIGManagedKey(ctx, actor, h.upstreamID, actor.TSIGEpoch, name)
	switch {
	case err == nil:
		AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
		return managedTSIGKey(row), nil
	case !errors.Is(err, database.ErrNotFound):
		return api.ManagedTSIGKey{}, err
	}
	keys, err := h.listUpstreamKeys(ctx)
	if err != nil {
		return api.ManagedTSIGKey{}, err
	}
	key, found := findTSIGKey(keys, name)
	if !found {
		return api.ManagedTSIGKey{}, database.ErrNotFound
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	return unmanagedTSIGKey(key), nil
}

func (h *TSIGHandler) PutTSIGKeyDescription(ctx context.Context, request api.PutTSIGKeyDescriptionRequestObject) (api.PutTSIGKeyDescriptionResponseObject, error) {
	item, err := h.putDescription(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.PutTSIGKeyDescriptiondefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.PutTSIGKeyDescription200JSONResponse(item), nil
}

func (h *TSIGHandler) putDescription(ctx context.Context, request api.PutTSIGKeyDescriptionRequestObject) (api.ManagedTSIGKey, error) {
	actor, name, err := h.managedKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		return api.ManagedTSIGKey{}, err
	}
	if request.Body == nil || !database.ValidTSIGKeyDescription(request.Body.Description) {
		return api.ManagedTSIGKey{}, database.ErrInvalid
	}
	var item api.ManagedTSIGKey
	err = h.withManagedLocks(ctx, actor, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, func(store TSIGStore, epoch int64) error {
		row, err := store.GetTSIGManagedKey(ctx, actor, h.upstreamID, epoch, name)
		if err != nil {
			return err
		}
		row, err = store.DescribeTSIGManagedKey(ctx, actor, row, request.Body.Description)
		if err != nil {
			return err
		}
		item = managedTSIGKey(row)
		return nil
	})
	if err != nil {
		return api.ManagedTSIGKey{}, err
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	return item, nil
}

func (h *TSIGHandler) CreateDescribedTSIGKey(ctx context.Context, request api.CreateDescribedTSIGKeyRequestObject) (api.CreateDescribedTSIGKeyResponseObject, error) {
	created, err := h.createKey(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.CreateDescribedTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.CreateDescribedTSIGKey201JSONResponse(created), nil
}

func (h *TSIGHandler) createKey(ctx context.Context, request api.CreateDescribedTSIGKeyRequestObject) (api.TSIGKeyCreated, error) {
	actor, err := h.managed(ctx, request.ServerId)
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	if request.Body == nil || !tsigkey.ValidName(request.Body.Name) || !database.ValidTSIGKeyDescription(request.Body.Description) {
		return api.TSIGKeyCreated{}, database.ErrInvalid
	}
	algorithm, err := tsigAlgorithm(request.Body.Algorithm)
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	secretSupplied := request.Body.Secret != nil
	secret, err := tsigSecret(request.Body.Secret, algorithm)
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	canonical, err := tsigKeyName(request.Body.Name)
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	description := request.Body.Description
	var created api.TSIGKeyCreated
	err = h.withManagedLocks(ctx, actor, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, canonical)}, func(store TSIGStore, epoch int64) error {
		if _, err := store.GetTSIGManagedKey(ctx, actor, h.upstreamID, epoch, canonical); err == nil {
			return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "a managed TSIG key with this name exists")
		} else if !errors.Is(err, database.ErrNotFound) {
			return err
		}
		keys, err := h.listUpstreamKeys(ctx)
		if err != nil {
			return err
		}
		if _, found := findTSIGKey(keys, canonical); found {
			return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "an unmanaged TSIG key with this name exists in PowerDNS")
		}
		row, intent, undo, err := store.CreateTSIGManagedKey(ctx, actor, database.TSIGManagedKeyInput{
			Epoch: epoch, Upstream: h.upstreamID, Name: canonical, Algorithm: algorithm, Secret: secret, Description: description,
		}, database.DNSIntentInput{
			Action: "dans.tsig_key.create", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, canonical),
			RequestDigest: tsigCreateDigest(request.Body.Name, algorithm, description, secretSupplied),
			Deadline:      mutationDeadline(ctx, h.timeout),
		})
		if err != nil {
			return err
		}
		payload := upstreamTSIGPayload(row)
		if _, err := h.push(ctx, store, intent, undo, tsigKeyID(canonical), false, func(client api.ClientInterface) (*http.Response, error) {
			return client.CreateTSIGKey(ctx, powerDNSServerID, payload)
		}); err != nil {
			return err
		}
		created = api.TSIGKeyCreated{Id: tsigKeyID(canonical), Name: tsigDisplayName(canonical), Algorithm: algorithm, Secret: secret, Description: description}
		return nil
	})
	return created, err
}

func (h *TSIGHandler) RotateTSIGKey(ctx context.Context, request api.RotateTSIGKeyRequestObject) (api.RotateTSIGKeyResponseObject, error) {
	rotated, err := h.rotate(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.RotateTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.RotateTSIGKey200JSONResponse(rotated), nil
}

func (h *TSIGHandler) rotate(ctx context.Context, request api.RotateTSIGKeyRequestObject) (api.TSIGKeySecret, error) {
	actor, name, err := h.managedKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		return api.TSIGKeySecret{}, err
	}
	var supplied *string
	if request.Body != nil {
		supplied = request.Body.Secret
	}
	var rotated api.TSIGKeySecret
	err = h.withManagedLocks(ctx, actor, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, func(store TSIGStore, epoch int64) error {
		previous, err := store.GetTSIGManagedKey(ctx, actor, h.upstreamID, epoch, name)
		if err != nil {
			return err
		}
		secret, err := tsigSecret(supplied, previous.Algorithm)
		if err != nil {
			return err
		}
		row, intent, undo, err := store.RotateTSIGManagedKey(ctx, actor, previous, secret, database.DNSIntentInput{
			Action: "dans.tsig_key.rotate", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, name),
			RequestDigest: tsigCreateDigest(tsigDisplayName(name), previous.Algorithm, previous.Description, supplied != nil),
			Deadline:      mutationDeadline(ctx, h.timeout),
		})
		if err != nil {
			return err
		}
		payload := upstreamTSIGPayload(row)
		if _, err := h.push(ctx, store, intent, undo, tsigKeyID(name), false, func(client api.ClientInterface) (*http.Response, error) {
			return client.PutTSIGKey(ctx, powerDNSServerID, tsigKeyID(name), payload)
		}); err != nil {
			return err
		}
		rotated = api.TSIGKeySecret{Id: tsigKeyID(name), Name: tsigDisplayName(name), Algorithm: row.Algorithm, Secret: secret}
		return nil
	})
	return rotated, err
}

func (h *TSIGHandler) RevealTSIGKeySecret(ctx context.Context, request api.RevealTSIGKeySecretRequestObject) (api.RevealTSIGKeySecretResponseObject, error) {
	secret, err := h.reveal(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.RevealTSIGKeySecretdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.RevealTSIGKeySecret200JSONResponse(secret), nil
}

// reveal commits its audit event before reading the stored secret; keys
// that are not managed are refused without an event.
func (h *TSIGHandler) reveal(ctx context.Context, serverID, rawID string) (api.TSIGKeySecret, error) {
	actor, name, err := h.managedKey(ctx, serverID, rawID)
	if err != nil {
		return api.TSIGKeySecret{}, err
	}
	if err := h.store.RecordTSIGKeyReveal(ctx, actor, h.upstreamID, actor.TSIGEpoch, name); err != nil {
		if errors.Is(err, database.ErrForbidden) || errors.Is(err, database.ErrInvalid) || errors.Is(err, database.ErrNotFound) {
			return api.TSIGKeySecret{}, err
		}
		return api.TSIGKeySecret{}, httpapi.NewError(httpapi.KindUnavailable, err)
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	row, err := h.store.GetTSIGManagedKey(ctx, actor, h.upstreamID, actor.TSIGEpoch, name)
	if err != nil {
		return api.TSIGKeySecret{}, err
	}
	return api.TSIGKeySecret{Id: tsigKeyID(name), Name: tsigDisplayName(name), Algorithm: row.Algorithm, Secret: row.Secret}, nil
}

// push sends one upstream mutation whose intent is already recorded and
// records its outcome, applying undo after a definite failure. unknown
// reports a transport failure, after which the recorded change is kept; it is
// reported as a gateway timeout, so 502 always means PowerDNS answered with a
// failure. A definite failure whose undo could not be stored leaves DANS's
// records out of step with PowerDNS, so it is also reported as unknown.
// notFoundDone treats 404 as success, for deletions.
func (h *TSIGHandler) push(ctx context.Context, store TSIGStore, intent database.DNSIntent, undo *database.TSIGUndo, resourceID string, notFoundDone bool, operation upstream.Operation) (unknown bool, err error) {
	metadata := AccessMetadataFromContext(ctx)
	metadata.SetOperationID(intent.OperationID)
	metadata.SetResourceID(resourceID)
	response, err := h.upstream.Forward(operation)
	if err != nil {
		metadata.SetUpstreamOutcome("transport_error")
		_ = h.recordOutcome(ctx, store, intent, undo, database.DNSOutcomeInput{Result: "unknown", ResponseClass: "transport_error"})
		if httpapi.StatusCode(err) != http.StatusGatewayTimeout {
			err = httpapi.NewError(httpapi.KindGatewayTimeout, err)
		}
		return true, tsigPushError{cause: err}
	}
	metadata.SetUpstreamOutcome("response")
	_, _ = readBounded(response, upstream.MaxProbeBytes)
	status := response.StatusCode
	result, responseClass := classifyMutationResponse(status)
	if notFoundDone && status == http.StatusNotFound {
		result = "succeeded"
	}
	outcomeErr := h.recordOutcome(ctx, store, intent, undo, database.DNSOutcomeInput{Result: result, ResponseClass: responseClass, ResponseCode: &status})
	if result != "succeeded" {
		if outcomeErr != nil && undo != nil {
			return true, tsigPushError{cause: httpapi.NewDetailedError(httpapi.KindGatewayTimeout, outcomeErr,
				"PowerDNS rejected the change, but DANS could not undo its stored change; inspect drift before another change")}
		}
		return false, tsigPushError{cause: upstreamFailure(status)}
	}
	return false, nil
}

// tsigPushError is an upstream mutation that failed or whose outcome is
// unknown, as opposed to an error raised before anything was sent.
type tsigPushError struct{ cause error }

func (e tsigPushError) Error() string { return e.cause.Error() }
func (e tsigPushError) Unwrap() error { return e.cause }

func isTSIGPushError(err error) bool {
	_, ok := errors.AsType[tsigPushError](err)
	return ok
}

func (h *TSIGHandler) recordOutcome(ctx context.Context, store TSIGStore, intent database.DNSIntent, undo *database.TSIGUndo, input database.DNSOutcomeInput) error {
	outcomeCtx, cancel := outcomeContext(ctx, h.timeout)
	defer cancel()
	input.IntentEventID = intent.EventID
	input.OperationID = intent.OperationID
	_, err := store.RecordTSIGChangeOutcome(outcomeCtx, input, undo)
	if err != nil {
		h.auditFailures.ReportAuditFailure()
	}
	return err
}

// withLocks runs fn under locks and reports a lock another change holds past
// the wait limit as a retryable unavailability.
func (h *TSIGHandler) withLocks(ctx context.Context, locks []database.TSIGLock, fn func(TSIGStore) error) error {
	err := h.store.WithTSIGLocks(ctx, locks, fn)
	if errors.Is(err, database.ErrTSIGLockUnavailable) {
		return httpapi.NewDetailedError(httpapi.KindUnavailable, err, "another TSIG change is in progress; retry later")
	}
	return err
}

// withManagedLocks runs a managed change under the shared mode lock and locks.
// The mode is re-read under the lock, so the change uses the epoch that holds
// until it finishes. It is refused if the mode was turned off after the
// request's authorization snapshot, or turned off and on again: reads made
// before locking belong to the snapshot's epoch, and a key of the same name
// in the new epoch is a different key.
func (h *TSIGHandler) withManagedLocks(ctx context.Context, actor database.Actor, locks []database.TSIGLock, fn func(TSIGStore, int64) error) error {
	return h.withLocks(ctx, locks, func(store TSIGStore) error {
		mode, err := store.GetTSIGMode(ctx)
		if err != nil {
			return err
		}
		if !mode.On {
			return errTSIGModeDisabled
		}
		if mode.Epoch != actor.TSIGEpoch {
			return errTSIGEpochChanged
		}
		return fn(store, mode.Epoch)
	})
}

func (h *TSIGHandler) listUpstreamKeys(ctx context.Context) ([]upstreamTSIGKey, error) {
	status, body, err := h.fetch(ctx, maxTSIGListBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.ListTSIGKeys(ctx, powerDNSServerID)
	})
	if err != nil {
		return nil, err
	}
	var listed []api.TSIGKey
	if status != http.StatusOK || json.Unmarshal(body, &listed) != nil || listed == nil {
		return nil, httpapi.NewError(httpapi.KindBadGateway, fmt.Errorf("PowerDNS TSIG key list status %d", status))
	}
	keys := make([]upstreamTSIGKey, 0, len(listed))
	for _, item := range listed {
		key := upstreamTSIGKey{}
		var decodeErr error
		switch {
		case item.Id != nil && *item.Id != "":
			key.Canonical, decodeErr = tsigkey.DecodeID(*item.Id)
		case item.Name != nil && *item.Name != "":
			key.Canonical, decodeErr = tsigkey.Canonical(*item.Name)
		default:
			return nil, httpapi.NewError(httpapi.KindBadGateway, errors.New("PowerDNS TSIG key without ID"))
		}
		if decodeErr != nil {
			return nil, httpapi.NewError(httpapi.KindBadGateway, errors.New("PowerDNS TSIG key ID cannot be decoded"))
		}
		key.Name = tsigDisplayName(key.Canonical)
		if item.Name != nil && *item.Name != "" {
			key.Name = *item.Name
		}
		if item.Algorithm != nil {
			key.Algorithm = *item.Algorithm
		}
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b upstreamTSIGKey) int { return strings.Compare(a.Canonical, b.Canonical) })
	return keys, nil
}

func (h *TSIGHandler) fetch(ctx context.Context, limit int64, operation upstream.Operation) (int, []byte, error) {
	return fetchTransfer(ctx, h.upstream, limit, operation)
}

func fetchTransfer(ctx context.Context, client *upstream.Client, limit int64, operation upstream.Operation) (int, []byte, error) {
	response, err := client.Forward(operation)
	if err != nil {
		return 0, nil, err
	}
	body, err := readBounded(response, limit)
	if err != nil {
		return response.StatusCode, nil, httpapi.NewError(httpapi.KindBadGateway, err)
	}
	if err := ctx.Err(); err != nil {
		return response.StatusCode, nil, httpapi.NewError(httpapi.KindGatewayTimeout, err)
	}
	return response.StatusCode, body, nil
}

func readBounded(response *http.Response, limit int64) ([]byte, error) {
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("PowerDNS response exceeds the size limit")
	}
	return body, nil
}

func serverOperator(ctx context.Context, serverID string) (database.Actor, error) {
	actor, err := requestActor(ctx)
	if err != nil {
		return database.Actor{}, err
	}
	if !actor.Operator {
		return database.Actor{}, database.ErrForbidden
	}
	if serverID != string(powerDNSServerID) {
		return database.Actor{}, database.ErrInvalid
	}
	return actor, nil
}

// managed admits an operator while the mode in the request's authorization
// snapshot is on.
func (h *TSIGHandler) managed(ctx context.Context, serverID string) (database.Actor, error) {
	actor, err := serverOperator(ctx, serverID)
	if err != nil {
		return database.Actor{}, err
	}
	if !actor.TSIGManaged {
		return database.Actor{}, errTSIGModeDisabled
	}
	return actor, nil
}

func (h *TSIGHandler) managedKey(ctx context.Context, serverID, rawID string) (database.Actor, string, error) {
	actor, err := h.managed(ctx, serverID)
	if err != nil {
		return database.Actor{}, "", err
	}
	name, err := tsigKeyName(rawID)
	if err != nil {
		return database.Actor{}, "", err
	}
	return actor, name, nil
}

// upstreamFailure reports a definite PowerDNS rejection without relaying its
// body, which may echo request content.
func upstreamFailure(status int) error {
	detail := fmt.Sprintf("PowerDNS returned status %d", status)
	kind := httpapi.KindBadGateway
	switch status {
	case http.StatusNotFound:
		kind = httpapi.KindNotFound
	case http.StatusConflict:
		kind = httpapi.KindConflict
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		kind = httpapi.KindInvalidRequest
	}
	return httpapi.NewDetailedError(kind, errors.New(detail), detail)
}

func findTSIGKey(keys []upstreamTSIGKey, name string) (upstreamTSIGKey, bool) {
	index, found := slices.BinarySearchFunc(keys, name, func(key upstreamTSIGKey, target string) int { return strings.Compare(key.Canonical, target) })
	if !found {
		return upstreamTSIGKey{}, false
	}
	return keys[index], true
}

// mergeTSIGKeys lists every managed key, present upstream or not, and every
// upstream key DANS does not manage, ordered by reported key ID.
func mergeTSIGKeys(keys []upstreamTSIGKey, rows []database.TsigManagedKey) []api.ManagedTSIGKey {
	managed := make(map[string]bool, len(rows))
	merged := make([]api.ManagedTSIGKey, 0, len(keys)+len(rows))
	for _, row := range rows {
		managed[row.Name] = true
		merged = append(merged, managedTSIGKey(row))
	}
	for _, key := range keys {
		if !managed[key.Canonical] {
			merged = append(merged, unmanagedTSIGKey(key))
		}
	}
	slices.SortFunc(merged, func(a, b api.ManagedTSIGKey) int { return strings.Compare(a.Id, b.Id) })
	return merged
}

func managedTSIGKey(row database.TsigManagedKey) api.ManagedTSIGKey {
	return api.ManagedTSIGKey{
		Id: tsigKeyID(row.Name), Name: tsigDisplayName(row.Name), Algorithm: row.Algorithm, Status: api.ManagedTSIGKeyStatusManaged,
		Description: nullableText(row.Description),
		CreatedBy:   tsigActorID(row.CreatedByIdentityID), CreatedAt: nullableTimestamp(row.CreatedAt.Valid, row.CreatedAt.Time),
		UpdatedBy: tsigActorID(row.UpdatedByIdentityID), UpdatedAt: nullableTimestamp(row.UpdatedAt.Valid, row.UpdatedAt.Time),
	}
}

func unmanagedTSIGKey(key upstreamTSIGKey) api.ManagedTSIGKey {
	return api.ManagedTSIGKey{
		Id: tsigKeyID(key.Canonical), Name: key.Name, Algorithm: key.Algorithm, Status: api.ManagedTSIGKeyStatusUnmanaged,
		Description: nullable.NewNullNullable[api.NullableString](),
		CreatedBy:   nullable.NewNullNullable[api.NullableResourceID](), CreatedAt: nullable.NewNullNullable[api.NullableTimestamp](),
		UpdatedBy: nullable.NewNullNullable[api.NullableResourceID](), UpdatedAt: nullable.NewNullNullable[api.NullableTimestamp](),
	}
}

func upstreamTSIGPayload(row database.TsigManagedKey) api.TSIGKey {
	name, algorithm, secret := tsigDisplayName(row.Name), row.Algorithm, row.Secret
	return api.TSIGKey{Name: &name, Algorithm: &algorithm, Key: &secret}
}

func tsigActorID(value string) nullable.Nullable[api.NullableResourceID] {
	id, err := uuid.Parse(value)
	if err != nil {
		return nullable.NewNullNullable[api.NullableResourceID]()
	}
	return nullable.NewNullableWithValue(api.NullableResourceID(id))
}

// tsigSecretOctets is the generated secret length per algorithm: the HMAC
// output size, as RFC 8945 recommends for key material.
var tsigSecretOctets = map[string]int{"hmac-sha256": 32, "hmac-sha384": 48, "hmac-sha512": 64}

// tsigSecret validates a supplied secret or generates one for algorithm.
func tsigSecret(supplied *string, algorithm string) (string, error) {
	if supplied != nil {
		if !tsigkey.ValidSecret(*supplied) {
			return "", database.ErrInvalid
		}
		return *supplied, nil
	}
	octets, ok := tsigSecretOctets[algorithm]
	if !ok {
		return "", database.ErrInvalid
	}
	raw := make([]byte, octets)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate TSIG secret: %w", err)
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}
