package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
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
	"golang.org/x/sync/errgroup"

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

// TSIGStore persists key descriptions and the audit records of TSIG
// operations. It never receives secret material.
type TSIGStore interface {
	ListTSIGKeyDescriptions(context.Context, database.Actor, string) ([]database.TsigKeyDescription, error)
	GetTSIGKeyDescription(context.Context, database.Actor, string, string) (database.TsigKeyDescription, error)
	PutTSIGKeyDescription(context.Context, database.Actor, database.TSIGKeyDescriptionInput) (database.TsigKeyDescription, error)
	DeleteTSIGKeyDescription(context.Context, database.Actor, string, string) (database.TsigKeyDescription, error)
	RecordTSIGKeyReveal(context.Context, database.Actor, string, string) error
	CreateDNSIntent(context.Context, database.Actor, database.DNSIntentInput) (database.DNSIntent, error)
	RecordDNSOutcome(context.Context, database.DNSOutcomeInput) (database.DNSOutcome, error)
	RecordTSIGKeyCreateOutcome(context.Context, database.Actor, database.DNSOutcomeInput, database.TSIGKeyDescriptionInput) (database.DNSOutcome, error)
	RecordTSIGKeyDeleteOutcome(context.Context, database.DNSOutcomeInput, string, string, bool) (database.DNSOutcome, error)
	// WithTSIGLocks runs fn while holding locks, in order, across every API
	// instance. fn makes all of its store calls through the store it receives.
	WithTSIGLocks(context.Context, []database.TSIGLock, func(TSIGStore) error) error
}

// databaseTSIGStore runs each locked change on the connection holding its
// locks.
type databaseTSIGStore struct{ *database.Store }

func (store databaseTSIGStore) WithTSIGLocks(ctx context.Context, locks []database.TSIGLock, fn func(TSIGStore) error) error {
	return store.Store.WithTSIGLocks(ctx, locks, func(locked *database.Store) error { return fn(databaseTSIGStore{locked}) })
}

// TSIGHandler implements the DANS TSIG key and transfer-key operations. Keys,
// secrets, and attachments are always read live from PowerDNS.
type TSIGHandler struct {
	api.StrictServerInterface
	store         TSIGStore
	upstream      *upstream.Client
	upstreamID    string
	timeout       time.Duration
	auditFailures AuditFailureReporter
}

func NewTSIGHandler(store TSIGStore, client *upstream.Client, upstreamID string, timeout time.Duration, auditFailures AuditFailureReporter, next api.StrictServerInterface) (*TSIGHandler, error) {
	if store == nil || client == nil || upstreamID == "" || timeout <= 0 || auditFailures == nil || next == nil {
		return nil, errors.New("TSIG HTTP handler: missing dependency")
	}
	return &TSIGHandler{StrictServerInterface: next, store: store, upstream: client, upstreamID: upstreamID, timeout: timeout, auditFailures: auditFailures}, nil
}

type upstreamTSIGKey struct {
	// Canonical is the canonical key name, the key's identity inside DANS.
	Canonical string
	Name      string
	Algorithm string
}

func (h *TSIGHandler) ListTSIGKeyDescriptions(ctx context.Context, request api.ListTSIGKeyDescriptionsRequestObject) (api.ListTSIGKeyDescriptionsResponseObject, error) {
	result, err := h.listKeys(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.ListTSIGKeyDescriptionsdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.ListTSIGKeyDescriptions200JSONResponse(result), nil
}

func (h *TSIGHandler) listKeys(ctx context.Context, request api.ListTSIGKeyDescriptionsRequestObject) (api.DescribedTSIGKeyPage, error) {
	actor, err := h.operator(ctx, request.ServerId)
	if err != nil {
		return api.DescribedTSIGKeyPage{}, err
	}
	limit, err := page.NormalizeLimit(intValue(request.Params.Limit))
	if err != nil {
		return api.DescribedTSIGKeyPage{}, database.ErrInvalid
	}
	prefix := ""
	if request.Params.NamePrefix != nil {
		prefix = *request.Params.NamePrefix
	}
	after, err := decodeTSIGCursor(request.Params.Cursor, prefix)
	if err != nil {
		return api.DescribedTSIGKeyPage{}, err
	}
	keys, rows, err := h.keysAndDescriptions(ctx, h.store, actor)
	if err != nil {
		return api.DescribedTSIGKeyPage{}, err
	}
	merged := mergeTSIGKeys(keys, rows)
	lowered := strings.ToLower(prefix)
	items := make([]api.DescribedTSIGKey, 0, min(limit, len(merged)))
	next := nullable.NewNullNullable[api.NullableString]()
	for _, item := range merged {
		if after != "" && item.Id <= after || !strings.HasPrefix(strings.ToLower(item.Name), lowered) {
			continue
		}
		if len(items) == limit {
			cursor, err := encodeTSIGCursor(prefix, items[len(items)-1].Id)
			if err != nil {
				return api.DescribedTSIGKeyPage{}, err
			}
			next = nullable.NewNullableWithValue(api.NullableString(cursor))
			break
		}
		items = append(items, item)
	}
	return api.DescribedTSIGKeyPage{Items: items, NextCursor: next}, nil
}

func (h *TSIGHandler) GetDescribedTSIGKey(ctx context.Context, request api.GetDescribedTSIGKeyRequestObject) (api.GetDescribedTSIGKeyResponseObject, error) {
	item, err := h.getKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetDescribedTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetDescribedTSIGKey200JSONResponse(item), nil
}

func (h *TSIGHandler) getKey(ctx context.Context, serverID, rawID string) (api.DescribedTSIGKey, error) {
	actor, name, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return api.DescribedTSIGKey{}, err
	}
	keys, err := h.listUpstreamKeys(ctx)
	if err != nil {
		return api.DescribedTSIGKey{}, err
	}
	var row *database.TsigKeyDescription
	found, err := h.store.GetTSIGKeyDescription(ctx, actor, h.upstreamID, name)
	switch {
	case err == nil:
		row = &found
	case !errors.Is(err, database.ErrNotFound):
		return api.DescribedTSIGKey{}, err
	}
	key, current := findTSIGKey(keys, name)
	if !current && row == nil {
		return api.DescribedTSIGKey{}, database.ErrNotFound
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	if current {
		return describedTSIGKey(&key, row), nil
	}
	return describedTSIGKey(nil, row), nil
}

func (h *TSIGHandler) PutTSIGKeyDescription(ctx context.Context, request api.PutTSIGKeyDescriptionRequestObject) (api.PutTSIGKeyDescriptionResponseObject, error) {
	item, err := h.putDescription(ctx, request)
	if err != nil {
		body, status := strictAPIError(err)
		return api.PutTSIGKeyDescriptiondefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.PutTSIGKeyDescription200JSONResponse(item), nil
}

func (h *TSIGHandler) putDescription(ctx context.Context, request api.PutTSIGKeyDescriptionRequestObject) (api.DescribedTSIGKey, error) {
	actor, name, err := h.operatorKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		return api.DescribedTSIGKey{}, err
	}
	if request.Body == nil || !database.ValidTSIGKeyDescription(request.Body.Description) {
		return api.DescribedTSIGKey{}, database.ErrInvalid
	}
	// The key's lock keeps a deletion of the key from completing between
	// the check that the key exists and the write of its description.
	var item api.DescribedTSIGKey
	err = h.withLocks(ctx, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, func(store TSIGStore) error {
		keys, err := h.listUpstreamKeys(ctx)
		if err != nil {
			return err
		}
		key, current := findTSIGKey(keys, name)
		if !current {
			return database.ErrNotFound
		}
		row, err := store.PutTSIGKeyDescription(ctx, actor, database.TSIGKeyDescriptionInput{
			Upstream: h.upstreamID, PowerDNSKeyID: name, Name: key.Name, Description: request.Body.Description,
		})
		if err != nil {
			return err
		}
		item = describedTSIGKey(&key, &row)
		return nil
	})
	if err != nil {
		return api.DescribedTSIGKey{}, err
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	return item, nil
}

func (h *TSIGHandler) DeleteTSIGKeyDescription(ctx context.Context, request api.DeleteTSIGKeyDescriptionRequestObject) (api.DeleteTSIGKeyDescriptionResponseObject, error) {
	if err := h.deleteDescription(ctx, request.ServerId, request.TsigKeyId); err != nil {
		body, status := strictAPIError(err)
		return api.DeleteTSIGKeyDescriptiondefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DeleteTSIGKeyDescription204Response{}, nil
}

// deleteDescription removes only orphaned descriptions; a current key's
// description can change but not disappear, so the list never loses it. The
// key's lock keeps a recreation of the key, and its new description, from
// landing between the check that the key is absent and the removal.
func (h *TSIGHandler) deleteDescription(ctx context.Context, serverID, rawID string) error {
	actor, name, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return err
	}
	err = h.withLocks(ctx, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, func(store TSIGStore) error {
		keys, err := h.listUpstreamKeys(ctx)
		if err != nil {
			return err
		}
		if _, current := findTSIGKey(keys, name); current {
			return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "the TSIG key still exists; only orphaned descriptions can be removed")
		}
		_, err = store.DeleteTSIGKeyDescription(ctx, actor, h.upstreamID, name)
		return err
	})
	if err != nil {
		return err
	}
	AccessMetadataFromContext(ctx).SetResourceID(tsigKeyID(name))
	return nil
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
	actor, err := h.operator(ctx, request.ServerId)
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
	if secretSupplied && !tsigkey.ValidSecret(*request.Body.Secret) {
		return api.TSIGKeyCreated{}, database.ErrInvalid
	}
	// The request name, not the response ID, fixes the key's identity so the
	// intent target, the description row, and the reported ID always agree.
	canonical, err := tsigKeyName(request.Body.Name)
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	// The key's lock orders the creation, its description included, after
	// any deletion of the same name, whose outcome removes the description
	// by name.
	var created api.TSIGKeyCreated
	err = h.withLocks(ctx, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, canonical)}, func(store TSIGStore) error {
		var err error
		created, err = h.createLockedKey(ctx, store, actor, *request.Body, canonical, algorithm)
		return err
	})
	return created, err
}

func (h *TSIGHandler) createLockedKey(ctx context.Context, store TSIGStore, actor database.Actor, body api.CreateDescribedTSIGKeyJSONRequestBody, canonical, algorithm string) (api.TSIGKeyCreated, error) {
	name, description := body.Name, body.Description
	secretSupplied := body.Secret != nil
	intent, err := store.CreateDNSIntent(ctx, actor, database.DNSIntentInput{
		Action: "dans.tsig_key.create", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, canonical),
		RequestDigest: tsigCreateDigest(name, algorithm, description, secretSupplied),
		Deadline:      mutationDeadline(ctx, h.timeout),
	})
	if err != nil {
		return api.TSIGKeyCreated{}, err
	}
	metadata := AccessMetadataFromContext(ctx)
	metadata.SetOperationID(intent.OperationID)
	metadata.SetResourceID(tsigKeyID(canonical))
	payload := api.TSIGKey{Name: &name, Algorithm: &algorithm, Key: body.Secret}
	response, err := h.upstream.Forward(func(client api.ClientInterface) (*http.Response, error) {
		return client.CreateTSIGKey(ctx, powerDNSServerID, payload)
	})
	if err != nil {
		metadata.SetUpstreamOutcome("transport_error")
		recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: "unknown", ResponseClass: "transport_error"})
		return api.TSIGKeyCreated{}, err
	}
	metadata.SetUpstreamOutcome("response")
	responseBody, readErr := readBounded(response, upstream.MaxProbeBytes)
	status := response.StatusCode
	result, responseClass := classifyMutationResponse(status)
	if result != "succeeded" {
		recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: result, ResponseClass: responseClass, ResponseCode: &status})
		return api.TSIGKeyCreated{}, upstreamFailure(status)
	}
	var key api.TSIGKey
	if readErr != nil || json.Unmarshal(responseBody, &key) != nil || key.Name == nil || key.Key == nil || *key.Name == "" {
		metadata.SetUpstreamOutcome("response_read_error")
		recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: "unknown", ResponseClass: "response_read_error", ResponseCode: &status})
		return api.TSIGKeyCreated{}, httpapi.NewDetailedError(httpapi.KindBadGateway, errors.New("unreadable PowerDNS creation response"),
			"PowerDNS accepted the request but its response could not be read; list keys before retrying")
	}
	createdAlgorithm := algorithm
	if key.Algorithm != nil && *key.Algorithm != "" {
		createdAlgorithm = *key.Algorithm
	}
	outcomeCtx, cancel := outcomeContext(ctx, h.timeout)
	defer cancel()
	_, outcomeErr := store.RecordTSIGKeyCreateOutcome(outcomeCtx, actor, database.DNSOutcomeInput{
		IntentEventID: intent.EventID, OperationID: intent.OperationID,
		Result: result, ResponseClass: responseClass, ResponseCode: &status,
	}, database.TSIGKeyDescriptionInput{Upstream: h.upstreamID, PowerDNSKeyID: canonical, Name: *key.Name, Description: description})
	created := api.TSIGKeyCreated{
		Id: tsigKeyID(canonical), Name: *key.Name, Algorithm: createdAlgorithm, Secret: *key.Key,
		Description: nullable.NewNullableWithValue(api.NullableString(description)), DescriptionRecorded: true,
	}
	if outcomeErr != nil {
		// The key exists and is unusable without its secret, so the secret is
		// still returned; the instance reports the unpersisted outcome.
		h.auditFailures.ReportAuditFailure()
		created.Description = nullable.NewNullNullable[api.NullableString]()
		created.DescriptionRecorded = false
	}
	return created, nil
}

func (h *TSIGHandler) RevealTSIGKeySecret(ctx context.Context, request api.RevealTSIGKeySecretRequestObject) (api.RevealTSIGKeySecretResponseObject, error) {
	secret, err := h.reveal(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.RevealTSIGKeySecretdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.RevealTSIGKeySecret200JSONResponse(secret), nil
}

func (h *TSIGHandler) reveal(ctx context.Context, serverID, rawID string) (api.TSIGKeySecret, error) {
	actor, name, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return api.TSIGKeySecret{}, err
	}
	id := tsigKeyID(name)
	if err := h.store.RecordTSIGKeyReveal(ctx, actor, h.upstreamID, name); err != nil {
		if errors.Is(err, database.ErrForbidden) || errors.Is(err, database.ErrInvalid) {
			return api.TSIGKeySecret{}, err
		}
		return api.TSIGKeySecret{}, httpapi.NewError(httpapi.KindUnavailable, err)
	}
	AccessMetadataFromContext(ctx).SetResourceID(id)
	status, body, err := h.fetch(ctx, upstream.MaxProbeBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.GetTSIGKey(ctx, powerDNSServerID, id)
	})
	if err != nil {
		return api.TSIGKeySecret{}, err
	}
	if status == http.StatusNotFound {
		return api.TSIGKeySecret{}, database.ErrNotFound
	}
	var key api.TSIGKey
	if status != http.StatusOK || json.Unmarshal(body, &key) != nil || key.Name == nil || key.Key == nil {
		return api.TSIGKeySecret{}, httpapi.NewError(httpapi.KindBadGateway, fmt.Errorf("PowerDNS TSIG key read status %d", status))
	}
	algorithm := ""
	if key.Algorithm != nil {
		algorithm = *key.Algorithm
	}
	return api.TSIGKeySecret{Id: id, Name: *key.Name, Algorithm: algorithm, Secret: *key.Key}, nil
}

func (h *TSIGHandler) GetTSIGKeyUsage(ctx context.Context, request api.GetTSIGKeyUsageRequestObject) (api.GetTSIGKeyUsageResponseObject, error) {
	usage, err := h.usage(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetTSIGKeyUsagedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetTSIGKeyUsage200JSONResponse(usage), nil
}

func (h *TSIGHandler) usage(ctx context.Context, serverID, rawID string) (api.TSIGKeyUsage, error) {
	actor, canonical, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return api.TSIGKeyUsage{}, err
	}
	rows, err := h.store.ListTSIGKeyDescriptions(ctx, actor, h.upstreamID)
	if err != nil {
		return api.TSIGKeyUsage{}, err
	}
	zones, keys, err := h.scanReferences(ctx, canonical)
	if err != nil {
		return api.TSIGKeyUsage{}, err
	}
	name := strings.TrimSuffix(canonical, ".")
	if key, ok := findTSIGKey(keys, canonical); ok {
		name = key.Name
	} else if index := slices.IndexFunc(rows, func(row database.TsigKeyDescription) bool { return row.PowerDNSKeyID == canonical }); index >= 0 {
		name = rows[index].Name
	}
	id := tsigKeyID(canonical)
	AccessMetadataFromContext(ctx).SetResourceID(id)
	return api.TSIGKeyUsage{Id: id, Name: name, Zones: zones}, nil
}

func (h *TSIGHandler) DeleteDescribedTSIGKey(ctx context.Context, request api.DeleteDescribedTSIGKeyRequestObject) (api.DeleteDescribedTSIGKeyResponseObject, error) {
	references, err := h.deleteKey(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.DeleteDescribedTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	if len(references) != 0 {
		return api.DeleteDescribedTSIGKey409JSONResponse{Error: "TSIG key is still attached to zones", Zones: references}, nil
	}
	return api.DeleteDescribedTSIGKey204Response{}, nil
}

// deleteKey returns the referencing zones when it refuses the deletion. It
// holds the key's lock from the scan through the deletion, so an attachment
// made through DANS cannot land in between.
func (h *TSIGHandler) deleteKey(ctx context.Context, serverID, rawID string) ([]api.TSIGZoneReference, error) {
	actor, name, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return nil, err
	}
	var references []api.TSIGZoneReference
	err = h.withLocks(ctx, []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, func(store TSIGStore) error {
		var err error
		references, err = h.deleteUnreferencedKey(ctx, store, actor, name)
		return err
	})
	return references, err
}

func (h *TSIGHandler) deleteUnreferencedKey(ctx context.Context, store TSIGStore, actor database.Actor, name string) ([]api.TSIGZoneReference, error) {
	references, _, err := h.scanReferences(ctx, name)
	if err != nil || len(references) != 0 {
		return references, err
	}
	id := tsigKeyID(name)
	digest := sha256.Sum256(nil)
	intent, err := store.CreateDNSIntent(ctx, actor, database.DNSIntentInput{
		Action: "dans.tsig_key.delete", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, name),
		RequestDigest: digest[:], Deadline: mutationDeadline(ctx, h.timeout),
	})
	if err != nil {
		return nil, err
	}
	metadata := AccessMetadataFromContext(ctx)
	metadata.SetOperationID(intent.OperationID)
	metadata.SetResourceID(id)
	response, err := h.upstream.Forward(func(client api.ClientInterface) (*http.Response, error) {
		return client.DeleteTSIGKey(ctx, powerDNSServerID, id)
	})
	if err != nil {
		metadata.SetUpstreamOutcome("transport_error")
		recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: "unknown", ResponseClass: "transport_error"})
		return nil, err
	}
	metadata.SetUpstreamOutcome("response")
	_, _ = readBounded(response, upstream.MaxProbeBytes)
	status := response.StatusCode
	result, responseClass := classifyMutationResponse(status)
	removed := result == "succeeded" || status == http.StatusNotFound
	if removed {
		result = "succeeded"
	}
	outcomeCtx, cancel := outcomeContext(ctx, h.timeout)
	defer cancel()
	if _, err := store.RecordTSIGKeyDeleteOutcome(outcomeCtx, database.DNSOutcomeInput{
		IntentEventID: intent.EventID, OperationID: intent.OperationID,
		Result: result, ResponseClass: responseClass, ResponseCode: &status,
	}, h.upstreamID, name, removed); err != nil {
		h.auditFailures.ReportAuditFailure()
	}
	if !removed {
		return nil, upstreamFailure(status)
	}
	return nil, nil
}

func (h *TSIGHandler) ListZoneTransferKeys(ctx context.Context, request api.ListZoneTransferKeysRequestObject) (api.ListZoneTransferKeysResponseObject, error) {
	list, err := h.listTransferKeys(ctx, request.ServerId, request.ZoneId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.ListZoneTransferKeysdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.ListZoneTransferKeys200JSONResponse(list), nil
}

func (h *TSIGHandler) listTransferKeys(ctx context.Context, serverID, zoneID string) (api.ZoneTransferKeyList, error) {
	actor, err := h.operator(ctx, serverID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	values, err := h.readTransferValues(ctx, zoneID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	keys, rows, err := h.keysAndDescriptions(ctx, h.store, actor)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	return transferKeyList(zoneID, values, keys, rows), nil
}

func (h *TSIGHandler) AttachZoneTransferKey(ctx context.Context, request api.AttachZoneTransferKeyRequestObject) (api.AttachZoneTransferKeyResponseObject, error) {
	list, err := h.changeTransferKey(ctx, request.ServerId, request.ZoneId, request.TsigKeyId, true)
	if err != nil {
		body, status := strictAPIError(err)
		return api.AttachZoneTransferKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.AttachZoneTransferKey200JSONResponse(list), nil
}

func (h *TSIGHandler) DetachZoneTransferKey(ctx context.Context, request api.DetachZoneTransferKeyRequestObject) (api.DetachZoneTransferKeyResponseObject, error) {
	list, err := h.changeTransferKey(ctx, request.ServerId, request.ZoneId, request.TsigKeyId, false)
	if err != nil {
		body, status := strictAPIError(err)
		return api.DetachZoneTransferKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DetachZoneTransferKey200JSONResponse(list), nil
}

// changeTransferKey re-reads TSIG-ALLOW-AXFR, merges one key while keeping
// every other value, and writes the result once. The zone's lock serializes
// DANS changes to its values, and an attachment also holds the key's lock so
// the key cannot be deleted through DANS before the write. A direct PowerDNS
// write between the read and the write takes no lock and can be overwritten;
// it is never retried.
func (h *TSIGHandler) changeTransferKey(ctx context.Context, serverID, zoneID, rawID string, attach bool) (api.ZoneTransferKeyList, error) {
	actor, name, err := h.operatorKey(ctx, serverID, rawID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	locks := []database.TSIGLock{database.TSIGZoneLock(h.upstreamID, tsigZoneLockName(zoneID))}
	if attach {
		// Every lock order puts a key before a zone, so changes cannot deadlock.
		locks = append([]database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}, locks...)
	}
	var list api.ZoneTransferKeyList
	err = h.withLocks(ctx, locks, func(store TSIGStore) error {
		var err error
		list, err = h.changeLockedTransferKey(ctx, store, actor, zoneID, name, attach)
		return err
	})
	return list, err
}

func (h *TSIGHandler) changeLockedTransferKey(ctx context.Context, store TSIGStore, actor database.Actor, zoneID, name string, attach bool) (api.ZoneTransferKeyList, error) {
	values, err := h.readTransferValues(ctx, zoneID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	keys, rows, err := h.keysAndDescriptions(ctx, store, actor)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	var changed []string
	action := "dans.zone_transfer_key.detach"
	if attach {
		key, current := findTSIGKey(keys, name)
		if !current {
			return api.ZoneTransferKeyList{}, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "the TSIG key does not exist")
		}
		if slices.ContainsFunc(values, func(value string) bool { return transferValueIs(value, name) }) {
			return transferKeyList(zoneID, values, keys, rows), nil
		}
		changed = append(slices.Clone(values), key.Name)
		action = "dans.zone_transfer_key.attach"
	} else {
		changed = slices.DeleteFunc(slices.Clone(values), func(value string) bool { return transferValueIs(value, name) })
		if len(changed) == len(values) {
			return transferKeyList(zoneID, values, keys, rows), nil
		}
	}
	if err := h.writeTransferValues(ctx, store, actor, action, zoneID, name, changed); err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	return transferKeyList(zoneID, changed, keys, rows), nil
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

func (h *TSIGHandler) writeTransferValues(ctx context.Context, store TSIGStore, actor database.Actor, action, zoneID, keyName string, values []string) error {
	kind := transferKeyMetadataKind
	var encoded []byte
	if len(values) != 0 {
		var err error
		encoded, err = json.Marshal(api.Metadata{Kind: &kind, Metadata: &values})
		if err != nil {
			return err
		}
	}
	digest := sha256.Sum256(encoded)
	intent, err := store.CreateDNSIntent(ctx, actor, database.DNSIntentInput{
		Action: action, TargetKind: "powerdns_zone", TargetID: h.upstreamID + ":" + zoneID,
		Details: map[string]string{"tsig_key_id": keyName}, RequestDigest: digest[:], Deadline: mutationDeadline(ctx, h.timeout),
	})
	if err != nil {
		return err
	}
	metadata := AccessMetadataFromContext(ctx)
	metadata.SetOperationID(intent.OperationID)
	metadata.SetResourceID(zoneID)
	response, err := h.upstream.Forward(func(client api.ClientInterface) (*http.Response, error) {
		if len(values) == 0 {
			return client.DeleteMetadata(ctx, powerDNSServerID, api.ZoneId(zoneID), kind)
		}
		return client.ModifyMetadataWithBody(ctx, powerDNSServerID, api.ZoneId(zoneID), kind, "application/json", bytes.NewReader(encoded))
	})
	if err != nil {
		metadata.SetUpstreamOutcome("transport_error")
		recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: "unknown", ResponseClass: "transport_error"})
		return err
	}
	metadata.SetUpstreamOutcome("response")
	_, _ = readBounded(response, upstream.MaxProbeBytes)
	status := response.StatusCode
	result, responseClass := classifyMutationResponse(status)
	recordIntentOutcome(ctx, h.timeout, store, h.auditFailures, intent, database.DNSOutcomeInput{Result: result, ResponseClass: responseClass, ResponseCode: &status})
	if result != "succeeded" {
		return upstreamFailure(status)
	}
	return nil
}

// scanReferences reads the current keys and every current zone's
// TSIG-ALLOW-AXFR, and fails closed: an incomplete scan is an error, never an
// unreferenced result. A listed key whose ID cannot be decoded might be the
// scanned key under another spelling, so it also makes the scan incomplete.
func (h *TSIGHandler) scanReferences(ctx context.Context, name string) ([]api.TSIGZoneReference, []upstreamTSIGKey, error) {
	scanCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	keys, err := h.listUpstreamKeys(scanCtx)
	if err != nil {
		return nil, nil, incompleteScan(err, 0)
	}
	withoutDNSSEC := false
	status, body, err := h.fetch(scanCtx, maxTSIGListBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.ListZones(scanCtx, powerDNSServerID, &api.ListZonesParams{Dnssec: &withoutDNSSEC})
	})
	if err != nil || status != http.StatusOK {
		return nil, nil, incompleteScan(err, status)
	}
	var zones []api.Zone
	if err := json.Unmarshal(body, &zones); err != nil {
		return nil, nil, incompleteScan(err, status)
	}
	// JSON null decodes to a nil slice; only an array lists the zones.
	if zones == nil {
		return nil, nil, incompleteScan(errors.New("PowerDNS zone list is not an array"), status)
	}
	referenced := make([]bool, len(zones))
	group, groupCtx := errgroup.WithContext(scanCtx)
	group.SetLimit(tsigScanConcurrency)
	for index, zone := range zones {
		if zone.Id == nil || zone.Name == nil || *zone.Id == "" {
			return nil, nil, incompleteScan(errors.New("zone without ID"), status)
		}
		group.Go(func() error {
			values, err := h.readTransferValues(groupCtx, *zone.Id)
			if err != nil {
				return err
			}
			referenced[index] = slices.ContainsFunc(values, func(value string) bool { return transferValueIs(value, name) })
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, nil, incompleteScan(err, 0)
	}
	if err := scanCtx.Err(); err != nil {
		return nil, nil, incompleteScan(err, 0)
	}
	references := []api.TSIGZoneReference{}
	for index, zone := range zones {
		if referenced[index] {
			references = append(references, api.TSIGZoneReference{Id: *zone.Id, Name: *zone.Name})
		}
	}
	slices.SortFunc(references, func(a, b api.TSIGZoneReference) int { return strings.Compare(zoneSortKey(a.Name), zoneSortKey(b.Name)) })
	return references, keys, nil
}

func incompleteScan(cause error, status int) error {
	if cause == nil {
		cause = fmt.Errorf("PowerDNS status %d", status)
	}
	return httpapi.NewDetailedError(httpapi.KindUnavailable, cause, "the zone reference scan did not complete; retry later")
}

func (h *TSIGHandler) readTransferValues(ctx context.Context, zoneID string) ([]string, error) {
	status, body, err := h.fetch(ctx, upstream.MaxProbeBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.GetMetadata(ctx, powerDNSServerID, api.ZoneId(zoneID), transferKeyMetadataKind)
	})
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, database.ErrNotFound
	default:
		return nil, httpapi.NewError(httpapi.KindBadGateway, fmt.Errorf("PowerDNS metadata read status %d", status))
	}
	// PowerDNS answers with the requested kind and an array of strings, empty
	// when the zone has no values; anything else is not a reading of
	// TSIG-ALLOW-AXFR. Values decode as pointers because a null element would
	// otherwise become "", which names no key.
	var metadata struct {
		Kind     *string    `json:"kind"`
		Metadata *[]*string `json:"metadata"`
	}
	invalid := httpapi.NewError(httpapi.KindBadGateway, errors.New("PowerDNS metadata response is invalid"))
	if err := json.Unmarshal(body, &metadata); err != nil || metadata.Kind == nil || !strings.EqualFold(*metadata.Kind, transferKeyMetadataKind) || metadata.Metadata == nil {
		return nil, invalid
	}
	values := make([]string, len(*metadata.Metadata))
	for index, value := range *metadata.Metadata {
		if value == nil {
			return nil, invalid
		}
		values[index] = *value
	}
	return values, nil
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
		key.Name = strings.TrimSuffix(key.Canonical, ".")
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

func (h *TSIGHandler) keysAndDescriptions(ctx context.Context, store TSIGStore, actor database.Actor) ([]upstreamTSIGKey, []database.TsigKeyDescription, error) {
	rows, err := store.ListTSIGKeyDescriptions(ctx, actor, h.upstreamID)
	if err != nil {
		return nil, nil, err
	}
	keys, err := h.listUpstreamKeys(ctx)
	if err != nil {
		return nil, nil, err
	}
	return keys, rows, nil
}

func (h *TSIGHandler) fetch(ctx context.Context, limit int64, operation upstream.Operation) (int, []byte, error) {
	response, err := h.upstream.Forward(operation)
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

func (h *TSIGHandler) operator(ctx context.Context, serverID string) (database.Actor, error) {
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

func (h *TSIGHandler) operatorKey(ctx context.Context, serverID, rawID string) (database.Actor, string, error) {
	actor, err := h.operator(ctx, serverID)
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

// mergeTSIGKeys joins sorted upstream keys with description rows, producing
// one entry per key, orphans included, ordered by reported key ID.
func mergeTSIGKeys(keys []upstreamTSIGKey, rows []database.TsigKeyDescription) []api.DescribedTSIGKey {
	byID := make(map[string]*database.TsigKeyDescription, len(rows))
	for index := range rows {
		byID[rows[index].PowerDNSKeyID] = &rows[index]
	}
	merged := make([]api.DescribedTSIGKey, 0, len(keys)+len(rows))
	for index := range keys {
		merged = append(merged, describedTSIGKey(&keys[index], byID[keys[index].Canonical]))
		delete(byID, keys[index].Canonical)
	}
	for _, row := range byID {
		merged = append(merged, describedTSIGKey(nil, row))
	}
	slices.SortFunc(merged, func(a, b api.DescribedTSIGKey) int { return strings.Compare(a.Id, b.Id) })
	return merged
}

func describedTSIGKey(key *upstreamTSIGKey, row *database.TsigKeyDescription) api.DescribedTSIGKey {
	item := api.DescribedTSIGKey{
		Algorithm:            nullable.NewNullNullable[api.NullableString](),
		Description:          nullable.NewNullNullable[api.NullableString](),
		DescriptionCreatedAt: nullable.NewNullNullable[api.NullableTimestamp](),
		DescriptionCreatedBy: nullable.NewNullNullable[api.NullableResourceID](),
		DescriptionUpdatedAt: nullable.NewNullNullable[api.NullableTimestamp](),
		DescriptionUpdatedBy: nullable.NewNullNullable[api.NullableResourceID](),
	}
	switch {
	case key != nil && row != nil:
		item.Status = api.DescribedTSIGKeyStatus("described")
	case key != nil:
		item.Status = api.DescribedTSIGKeyStatus("undescribed")
	default:
		item.Status = api.DescribedTSIGKeyStatus("orphaned")
	}
	if key != nil {
		item.Id, item.Name = tsigKeyID(key.Canonical), key.Name
		item.Algorithm = nullable.NewNullableWithValue(api.NullableString(key.Algorithm))
	} else {
		item.Id, item.Name = tsigKeyID(row.PowerDNSKeyID), row.Name
	}
	if row != nil {
		item.Description = nullable.NewNullableWithValue(api.NullableString(row.Description))
		item.DescriptionCreatedAt = nullableTimestamp(row.CreatedAt.Valid, row.CreatedAt.Time)
		item.DescriptionUpdatedAt = nullableTimestamp(row.UpdatedAt.Valid, row.UpdatedAt.Time)
		item.DescriptionCreatedBy = tsigActorID(row.CreatedByIdentityID)
		item.DescriptionUpdatedBy = tsigActorID(row.UpdatedByIdentityID)
	}
	return item
}

func tsigActorID(value string) nullable.Nullable[api.NullableResourceID] {
	id, err := uuid.Parse(value)
	if err != nil {
		return nullable.NewNullNullable[api.NullableResourceID]()
	}
	return nullable.NewNullableWithValue(api.NullableResourceID(id))
}

func transferKeyList(zoneID string, values []string, keys []upstreamTSIGKey, rows []database.TsigKeyDescription) api.ZoneTransferKeyList {
	descriptions := make(map[string]string, len(rows))
	for _, row := range rows {
		descriptions[row.PowerDNSKeyID] = row.Description
	}
	items := make([]api.ZoneTransferKey, len(values))
	for index, value := range values {
		item := api.ZoneTransferKey{
			Value: value, Status: api.ZoneTransferKeyStatus("unresolved"),
			KeyId: nullable.NewNullNullable[api.NullableString](), DetachId: nullable.NewNullNullable[api.NullableString](),
			Name: nullable.NewNullNullable[api.NullableString](), Algorithm: nullable.NewNullNullable[api.NullableString](),
			Description: nullable.NewNullNullable[api.NullableString](),
		}
		name, parsed := transferValueKey(value)
		if parsed {
			// The detach route decodes =XX escapes, so the raw value would
			// address a different key when it contains '='.
			item.DetachId = nullable.NewNullableWithValue(api.NullableString(tsigKeyID(name)))
		}
		if key, ok := findTSIGKey(keys, name); parsed && ok {
			item.Status = api.ZoneTransferKeyStatus("resolved")
			item.KeyId = nullable.NewNullableWithValue(api.NullableString(tsigKeyID(key.Canonical)))
			item.Name = nullable.NewNullableWithValue(api.NullableString(key.Name))
			item.Algorithm = nullable.NewNullableWithValue(api.NullableString(key.Algorithm))
			if description, described := descriptions[key.Canonical]; described {
				item.Description = nullable.NewNullableWithValue(api.NullableString(description))
			}
		}
		items[index] = item
	}
	return api.ZoneTransferKeyList{ZoneId: zoneID, Items: items}
}
