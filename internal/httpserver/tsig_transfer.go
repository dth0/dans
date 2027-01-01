package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/oapi-codegen/nullable"
	"golang.org/x/sync/errgroup"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

// recordTransferIntent records the audit intent of a TSIG-ALLOW-AXFR write,
// with any managed record change, given the digest of the written body.
type recordTransferIntent func(digest []byte) (database.DNSIntent, *database.TSIGUndo, error)

func (h *TSIGHandler) GetTSIGKeyUsage(ctx context.Context, request api.GetTSIGKeyUsageRequestObject) (api.GetTSIGKeyUsageResponseObject, error) {
	usage, err := h.usage(ctx, request.ServerId, request.TsigKeyId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetTSIGKeyUsagedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetTSIGKeyUsage200JSONResponse(usage), nil
}

func (h *TSIGHandler) usage(ctx context.Context, serverID, rawID string) (api.TSIGKeyUsage, error) {
	actor, canonical, err := h.managedKey(ctx, serverID, rawID)
	if err != nil {
		return api.TSIGKeyUsage{}, err
	}
	zones, keys, err := h.scanReferences(ctx, canonical)
	if err != nil {
		return api.TSIGKeyUsage{}, err
	}
	name := tsigDisplayName(canonical)
	if _, err := h.store.GetTSIGManagedKey(ctx, actor, h.upstreamID, actor.TSIGEpoch, canonical); err != nil && !errors.Is(err, database.ErrNotFound) {
		return api.TSIGKeyUsage{}, err
	} else if err != nil {
		if key, ok := findTSIGKey(keys, canonical); ok {
			name = key.Name
		}
	}
	id := tsigKeyID(canonical)
	AccessMetadataFromContext(ctx).SetResourceID(id)
	return api.TSIGKeyUsage{Id: id, Name: name, Zones: zones}, nil
}

func (h *TSIGHandler) DeleteDescribedTSIGKey(ctx context.Context, request api.DeleteDescribedTSIGKeyRequestObject) (api.DeleteDescribedTSIGKeyResponseObject, error) {
	deleted, failure, err := h.deleteKey(ctx, request.ServerId, request.TsigKeyId)
	switch {
	case err != nil:
		body, status := strictAPIError(err)
		failure = &tsigDeleteFailure{status: status, body: api.TSIGKeyDeleteFailed{Error: body.Error, Errors: body.Errors}}
		if !slices.Contains([]int{http.StatusConflict, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, status) {
			return api.DeleteDescribedTSIGKeydefaultJSONResponse{Body: body, StatusCode: status}, nil
		}
	case failure == nil:
		return api.DeleteDescribedTSIGKey200JSONResponse(deleted), nil
	}
	switch failure.status {
	case http.StatusConflict:
		return api.DeleteDescribedTSIGKey409JSONResponse(failure.body), nil
	case http.StatusServiceUnavailable:
		return api.DeleteDescribedTSIGKey503JSONResponse(failure.body), nil
	case http.StatusGatewayTimeout:
		return api.DeleteDescribedTSIGKey504JSONResponse(failure.body), nil
	}
	return api.DeleteDescribedTSIGKey502JSONResponse(failure.body), nil
}

type tsigDeleteFailure struct {
	body   api.TSIGKeyDeleteFailed
	status int
}

var errTSIGStopped = errors.New("TSIG change stopped after partial progress")

// tsigStopStatus is the status of a multi-step change that stopped at err:
// 504 when the failing write's outcome is unknown or DANS cannot tell whether
// it stored the step's record, 502 when PowerDNS rejected
// it, and otherwise the step was refused before it was sent, with 409 for a
// conflict and 503 for a failed read or audit record.
func tsigStopStatus(err error, unknown bool) int {
	switch {
	case unknown || errors.Is(err, database.ErrCommitUncertain):
		return http.StatusGatewayTimeout
	case isTSIGPushError(err):
		return http.StatusBadGateway
	case httpapi.StatusCode(err) == http.StatusConflict || errors.Is(err, database.ErrConflict):
		return http.StatusConflict
	}
	return http.StatusServiceUnavailable
}

// deleteKey detaches the key from every zone listing it, one audited write
// per zone, then deletes it upstream and removes its records. It stops at the
// first failure and reports which zones were detached. The zones listing or
// recording the key are found before locking, so their locks can be taken
// after the key's; a zone that starts listing or recording the key before the
// locks are held refuses the deletion.
func (h *TSIGHandler) deleteKey(ctx context.Context, serverID, rawID string) (api.TSIGKeyDeleted, *tsigDeleteFailure, error) {
	actor, name, err := h.managedKey(ctx, serverID, rawID)
	if err != nil {
		return api.TSIGKeyDeleted{}, nil, err
	}
	references, _, err := h.scanReferences(ctx, name)
	if err != nil {
		return api.TSIGKeyDeleted{}, nil, err
	}
	// Zones that record an attachment of the key are locked too, even when
	// PowerDNS no longer lists it there: if PowerDNS rejects the deletion, the
	// undo restores those attachments, so the zone must not end its lifetime
	// in between.
	recorded, err := h.recordedKeyZones(ctx, h.store, actor, actor.TSIGEpoch, name)
	if err != nil {
		return api.TSIGKeyDeleted{}, nil, err
	}
	locked := make(map[string]bool, len(references)+len(recorded))
	zoneNames := make([]string, 0, len(references)+len(recorded))
	for _, zoneName := range recorded {
		if !locked[zoneName] {
			locked[zoneName] = true
			zoneNames = append(zoneNames, zoneName)
		}
	}
	for _, reference := range references {
		zoneName := tsigZoneLockName(reference.Id)
		if !locked[zoneName] {
			locked[zoneName] = true
			zoneNames = append(zoneNames, zoneName)
		}
	}
	slices.Sort(zoneNames)
	locks := []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name)}
	for _, zoneName := range zoneNames {
		locks = append(locks, database.TSIGZoneLock(h.upstreamID, zoneName))
	}
	id := tsigKeyID(name)
	var deleted api.TSIGKeyDeleted
	var failure *tsigDeleteFailure
	err = h.withManagedLocks(ctx, actor, locks, func(store TSIGStore, epoch int64) error {
		row, err := store.GetTSIGManagedKey(ctx, actor, h.upstreamID, epoch, name)
		managed := err == nil
		if err != nil && !errors.Is(err, database.ErrNotFound) {
			return err
		}
		references, keys, err := h.scanReferences(ctx, name)
		if err != nil {
			return err
		}
		key, upstreamKey := findTSIGKey(keys, name)
		if !managed && !upstreamKey && len(references) == 0 {
			return database.ErrNotFound
		}
		recorded, err := h.recordedKeyZones(ctx, store, actor, epoch, name)
		if err != nil {
			return err
		}
		attachedElsewhere := slices.ContainsFunc(recorded, func(zoneName string) bool { return !locked[zoneName] })
		for _, reference := range references {
			attachedElsewhere = attachedElsewhere || !locked[tsigZoneLockName(reference.Id)]
		}
		if attachedElsewhere {
			return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "the key was attached to another zone meanwhile; retry")
		}
		detached := []api.TSIGZoneReference{}
		stop := func(err error, unknown bool, failed ...api.TSIGZoneReference) error {
			if len(detached) == 0 && !isTSIGPushError(err) {
				return err
			}
			failure = &tsigDeleteFailure{status: tsigStopStatus(err, unknown), body: api.TSIGKeyDeleteFailed{
				Error: tsigFailureText(err), Detached: &detached, Failed: new(append([]api.TSIGZoneReference{}, failed...)),
			}}
			return errTSIGStopped
		}
		for _, reference := range references {
			values, err := h.readTransferValues(ctx, reference.Id)
			if errors.Is(err, database.ErrNotFound) {
				// The zone was deleted after the scan, so it no longer lists the
				// key; deleting the key removes any record of the attachment.
				continue
			}
			if err != nil && len(detached) != 0 {
				err = httpapi.NewDetailedError(httpapi.KindUnavailable, err, "could not read the transfer keys of zone "+reference.Name+"; nothing was written to it")
			}
			if err != nil {
				return stop(err, false, reference)
			}
			changed := slices.DeleteFunc(slices.Clone(values), func(value string) bool { return transferValueIs(value, name) })
			if len(changed) == len(values) {
				continue
			}
			unknown, err := h.writeTransferValues(ctx, store, reference.Id, changed, func(digest []byte) (database.DNSIntent, *database.TSIGUndo, error) {
				input := h.transferIntent(ctx, "dans.zone_transfer_key.detach", reference.Id, name, digest)
				if zoneName, ok := transferZoneName(reference.Id); managed && ok {
					return store.DetachTSIGManagedKey(ctx, actor, row, zoneName, input)
				}
				intent, err := store.CreateDNSIntent(ctx, actor, input)
				return intent, nil, err
			})
			if err != nil {
				return stop(err, unknown, reference)
			}
			detached = append(detached, reference)
		}
		digest := sha256.Sum256(nil)
		input := database.DNSIntentInput{
			Action: "dans.tsig_key.delete", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, name),
			RequestDigest: digest[:], Deadline: mutationDeadline(ctx, h.timeout),
		}
		var intent database.DNSIntent
		var undo *database.TSIGUndo
		if managed {
			intent, undo, err = store.DeleteTSIGManagedKey(ctx, actor, row, input)
		} else {
			intent, err = store.CreateDNSIntent(ctx, actor, input)
		}
		if err != nil {
			return stop(err, false)
		}
		if unknown, err := h.push(ctx, store, intent, undo, id, true, func(client api.ClientInterface) (*http.Response, error) {
			return client.DeleteTSIGKey(ctx, powerDNSServerID, id)
		}); err != nil {
			return stop(err, unknown)
		}
		deleted = api.TSIGKeyDeleted{Id: id, Name: tsigDisplayName(name), Status: api.TSIGKeyDeletedStatus(api.ManagedTSIGKeyStatusUnmanaged), Detached: detached}
		if upstreamKey {
			deleted.Name = key.Name
		}
		if managed {
			deleted.Name = tsigDisplayName(row.Name)
			deleted.Status = api.TSIGKeyDeletedStatus(api.ManagedTSIGKeyStatusManaged)
		}
		return nil
	})
	if failure != nil {
		return api.TSIGKeyDeleted{}, failure, nil
	}
	if err != nil {
		return api.TSIGKeyDeleted{}, nil, err
	}
	AccessMetadataFromContext(ctx).SetResourceID(id)
	return deleted, nil, nil
}

// recordedKeyZones returns the zones that record an attachment of the key in
// epoch.
func (h *TSIGHandler) recordedKeyZones(ctx context.Context, store TSIGStore, actor database.Actor, epoch int64, name string) ([]string, error) {
	attachments, err := store.ListTSIGManagedAttachments(ctx, actor, h.upstreamID, epoch, "")
	if err != nil {
		return nil, err
	}
	zones := []string{}
	for _, attachment := range attachments {
		if attachment.KeyName == name && !slices.Contains(zones, attachment.ZoneName) {
			zones = append(zones, attachment.ZoneName)
		}
	}
	return zones, nil
}

// tsigFailureText is the public description of an error that stopped a
// multi-step change.
func tsigFailureText(err error) string {
	body, _ := strictAPIError(err)
	if body.Errors != nil && len(*body.Errors) != 0 {
		return body.Error + ": " + strings.Join(*body.Errors, "; ")
	}
	return body.Error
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
	actor, err := h.managed(ctx, serverID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	values, err := h.readTransferValues(ctx, zoneID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	keys, err := h.listUpstreamKeys(ctx)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	return h.transferView(ctx, h.store, actor, actor.TSIGEpoch, zoneID, values, keys)
}

// transferView builds a zone's transfer-key list from live values and keys
// already read, so a change never needs an upstream read after its write.
func (h *TSIGHandler) transferView(ctx context.Context, store TSIGStore, actor database.Actor, epoch int64, zoneID string, values []string, keys []upstreamTSIGKey) (api.ZoneTransferKeyList, error) {
	rows, err := store.ListTSIGManagedKeys(ctx, actor, h.upstreamID, epoch)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	var attachments []database.ListTSIGManagedAttachmentsRow
	if zoneName, ok := transferZoneName(zoneID); ok {
		if attachments, err = store.ListTSIGManagedAttachments(ctx, actor, h.upstreamID, epoch, zoneName); err != nil {
			return api.ZoneTransferKeyList{}, err
		}
	}
	return transferKeyList(zoneID, values, keys, rows, attachments), nil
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
// every other value, and writes the result once, recording the managed
// attachment with the intent. The key's and zone's locks serialize DANS
// changes; every lock order puts keys before zones, so changes cannot
// deadlock. A write is sent only when the live list changes: attaching a key
// PowerDNS already lists only records the attachment, and detaching a
// recorded attachment PowerDNS no longer lists only removes the record.
func (h *TSIGHandler) changeTransferKey(ctx context.Context, serverID, zoneID, rawID string, attach bool) (api.ZoneTransferKeyList, error) {
	actor, name, err := h.managedKey(ctx, serverID, rawID)
	if err != nil {
		return api.ZoneTransferKeyList{}, err
	}
	zoneName, zoneManageable := transferZoneName(zoneID)
	if attach && !zoneManageable {
		return api.ZoneTransferKeyList{}, database.ErrInvalid
	}
	locks := []database.TSIGLock{database.TSIGKeyLock(h.upstreamID, name), database.TSIGZoneLock(h.upstreamID, tsigZoneLockName(zoneID))}
	var list api.ZoneTransferKeyList
	err = h.withManagedLocks(ctx, actor, locks, func(store TSIGStore, epoch int64) error {
		row, err := store.GetTSIGManagedKey(ctx, actor, h.upstreamID, epoch, name)
		managed := err == nil
		if err != nil && !errors.Is(err, database.ErrNotFound) {
			return err
		}
		if attach && !managed {
			return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "only managed TSIG keys can be attached")
		}
		// The managed records are read before any write, and the response is
		// built from them, so a failed read cannot hide an applied write.
		rows, err := store.ListTSIGManagedKeys(ctx, actor, h.upstreamID, epoch)
		if err != nil {
			return err
		}
		var attachments []database.ListTSIGManagedAttachmentsRow
		if zoneManageable {
			if attachments, err = store.ListTSIGManagedAttachments(ctx, actor, h.upstreamID, epoch, zoneName); err != nil {
				return err
			}
		}
		recorded := managed && slices.ContainsFunc(attachments, func(attachment database.ListTSIGManagedAttachmentsRow) bool { return attachment.KeyID == row.ID })
		attachment := database.ListTSIGManagedAttachmentsRow{Epoch: epoch, Upstream: h.upstreamID, ZoneName: zoneName, KeyID: row.ID, KeyName: row.Name}
		withoutKey := func() []database.ListTSIGManagedAttachmentsRow {
			return slices.DeleteFunc(slices.Clone(attachments), func(other database.ListTSIGManagedAttachmentsRow) bool { return other.KeyID == row.ID })
		}
		values, err := h.readTransferValues(ctx, zoneID)
		if errors.Is(err, database.ErrNotFound) && !attach && recorded {
			// The zone is gone from PowerDNS; only the record remains.
			if err := store.ForgetTSIGManagedAttachment(ctx, actor, row, zoneName); err != nil {
				return err
			}
			list = api.ZoneTransferKeyList{ZoneId: zoneID, Items: []api.ZoneTransferKey{}}
			return nil
		}
		if err != nil {
			return err
		}
		keys, err := h.listUpstreamKeys(ctx)
		if err != nil {
			return err
		}
		listed := slices.ContainsFunc(values, func(value string) bool { return transferValueIs(value, name) })
		action := "dans.zone_transfer_key.detach"
		var changed []string
		var record recordTransferIntent
		switch {
		case attach && listed && !recorded:
			if err := store.RecordTSIGManagedAttachment(ctx, actor, row, zoneName); err != nil {
				return err
			}
			attachments = append(attachments, attachment)
		case attach && !listed:
			action = "dans.zone_transfer_key.attach"
			changed = append(slices.Clone(values), tsigDisplayName(name))
			record = func(digest []byte) (database.DNSIntent, *database.TSIGUndo, error) {
				return store.AttachTSIGManagedKey(ctx, actor, row, zoneName, h.transferIntent(ctx, action, zoneID, name, digest))
			}
		case !attach && listed:
			changed = slices.DeleteFunc(slices.Clone(values), func(value string) bool { return transferValueIs(value, name) })
			record = func(digest []byte) (database.DNSIntent, *database.TSIGUndo, error) {
				input := h.transferIntent(ctx, action, zoneID, name, digest)
				if recorded {
					return store.DetachTSIGManagedKey(ctx, actor, row, zoneName, input)
				}
				intent, err := store.CreateDNSIntent(ctx, actor, input)
				return intent, nil, err
			}
		case !attach && recorded:
			if err := store.ForgetTSIGManagedAttachment(ctx, actor, row, zoneName); err != nil {
				return err
			}
			attachments = withoutKey()
		}
		if record != nil {
			if _, err := h.writeTransferValues(ctx, store, zoneID, changed, record); err != nil {
				return err
			}
			values = changed
			if attach && !recorded {
				attachments = append(attachments, attachment)
			} else if !attach && recorded {
				attachments = withoutKey()
			}
		}
		list = transferKeyList(zoneID, values, keys, rows, attachments)
		return nil
	})
	return list, err
}

func (h *TSIGHandler) transferIntent(ctx context.Context, action, zoneID, keyName string, digest []byte) database.DNSIntentInput {
	return database.DNSIntentInput{
		Action: action, TargetKind: "powerdns_zone", TargetID: h.upstreamID + ":" + zoneID,
		Details: map[string]string{"tsig_key_id": keyName}, RequestDigest: digest, Deadline: mutationDeadline(ctx, h.timeout),
	}
}

// writeTransferValues writes a zone's TSIG-ALLOW-AXFR in one audited request,
// deleting the metadata when values is empty.
func (h *TSIGHandler) writeTransferValues(ctx context.Context, store TSIGStore, zoneID string, values []string, record recordTransferIntent) (unknown bool, err error) {
	kind := transferKeyMetadataKind
	var encoded []byte
	if len(values) != 0 {
		if encoded, err = json.Marshal(api.Metadata{Kind: &kind, Metadata: &values}); err != nil {
			return false, err
		}
	}
	digest := sha256.Sum256(encoded)
	intent, undo, err := record(digest[:])
	if err != nil {
		return false, err
	}
	return h.push(ctx, store, intent, undo, zoneID, false, func(client api.ClientInterface) (*http.Response, error) {
		if len(values) == 0 {
			return client.DeleteMetadata(ctx, powerDNSServerID, api.ZoneId(zoneID), kind)
		}
		return client.ModifyMetadataWithBody(ctx, powerDNSServerID, api.ZoneId(zoneID), kind, "application/json", bytes.NewReader(encoded))
	})
}

// scanReferences reads the current keys and every current zone's
// TSIG-ALLOW-AXFR, and fails closed: an incomplete scan is an error, never an
// unreferenced result.
func (h *TSIGHandler) scanReferences(ctx context.Context, name string) ([]api.TSIGZoneReference, []upstreamTSIGKey, error) {
	scanCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	keys, err := h.listUpstreamKeys(scanCtx)
	if err != nil {
		return nil, nil, incompleteScan(err)
	}
	zones, err := h.listCurrentZones(scanCtx)
	if err != nil {
		return nil, nil, incompleteScan(err)
	}
	referenced := make([]bool, len(zones))
	group, groupCtx := errgroup.WithContext(scanCtx)
	group.SetLimit(tsigScanConcurrency)
	for index, zone := range zones {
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
		return nil, nil, incompleteScan(err)
	}
	if err := scanCtx.Err(); err != nil {
		return nil, nil, incompleteScan(err)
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

// listCurrentZones lists every zone PowerDNS serves; each has an ID and a
// name.
func (h *TSIGHandler) listCurrentZones(ctx context.Context) ([]api.Zone, error) {
	return listTransferZones(ctx, h.upstream)
}

func listTransferZones(ctx context.Context, upstreamClient *upstream.Client) ([]api.Zone, error) {
	withoutDNSSEC := false
	status, body, err := fetchTransfer(ctx, upstreamClient, maxTSIGListBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.ListZones(ctx, powerDNSServerID, &api.ListZonesParams{Dnssec: &withoutDNSSEC})
	})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("PowerDNS zone list status %d", status)
	}
	var zones []api.Zone
	if err := json.Unmarshal(body, &zones); err != nil {
		return nil, err
	}
	// JSON null decodes to a nil slice; only an array lists the zones.
	if zones == nil {
		return nil, errors.New("PowerDNS zone list is not an array")
	}
	for _, zone := range zones {
		if zone.Id == nil || zone.Name == nil || *zone.Id == "" {
			return nil, errors.New("zone without ID")
		}
	}
	return zones, nil
}

func incompleteScan(cause error) error {
	return httpapi.NewDetailedError(httpapi.KindUnavailable, cause, "the zone reference scan did not complete; retry later")
}

func (h *TSIGHandler) readTransferValues(ctx context.Context, zoneID string) ([]string, error) {
	return readTransferMetadata(ctx, h.upstream, zoneID, transferKeyMetadataKind)
}

func readTransferMetadata(ctx context.Context, upstreamClient *upstream.Client, zoneID, kind string) ([]string, error) {
	status, body, err := fetchTransfer(ctx, upstreamClient, upstream.MaxProbeBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.GetMetadata(ctx, powerDNSServerID, api.ZoneId(zoneID), kind)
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
	// when the zone has no values; anything else is not a valid metadata response. Values decode as pointers because a null element would
	// otherwise become "", which names no key.
	var metadata struct {
		Kind     *string    `json:"kind"`
		Metadata *[]*string `json:"metadata"`
	}
	invalid := httpapi.NewError(httpapi.KindBadGateway, errors.New("PowerDNS metadata response is invalid"))
	if err := json.Unmarshal(body, &metadata); err != nil || metadata.Kind == nil || !strings.EqualFold(*metadata.Kind, kind) || metadata.Metadata == nil {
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

// transferKeyList reports each live value as a managed attachment or an
// unmanaged value, followed by the recorded attachments PowerDNS does not
// list.
func transferKeyList(zoneID string, values []string, keys []upstreamTSIGKey, rows []database.TsigManagedKey, attachments []database.ListTSIGManagedAttachmentsRow) api.ZoneTransferKeyList {
	byName := make(map[string]database.TsigManagedKey, len(rows))
	for _, row := range rows {
		byName[row.Name] = row
	}
	attached := make(map[string]bool, len(attachments))
	for _, attachment := range attachments {
		attached[attachment.KeyName] = true
	}
	listed := make(map[string]bool, len(values))
	items := make([]api.ZoneTransferKey, 0, len(values)+len(attachments))
	for _, value := range values {
		item := emptyTransferKey(value, "unmanaged")
		name, parsed := transferValueKey(value)
		if parsed {
			// The detach route decodes =XX escapes, so the raw value would
			// address a different key when it contains '='.
			item.DetachId = nullableText(tsigKeyID(name))
			if row, managed := byName[name]; managed && attached[name] {
				listed[name] = true
				item = managedTransferKey(item, row, "managed")
			} else if key, ok := findTSIGKey(keys, name); ok {
				item.KeyId = nullableText(tsigKeyID(key.Canonical))
				item.Name = nullableText(key.Name)
				item.Algorithm = nullableText(key.Algorithm)
			}
		}
		items = append(items, item)
	}
	for _, attachment := range attachments {
		row, managed := byName[attachment.KeyName]
		if !managed || listed[attachment.KeyName] {
			continue
		}
		listed[attachment.KeyName] = true
		item := emptyTransferKey(tsigDisplayName(row.Name), "missing_upstream")
		item.DetachId = nullableText(tsigKeyID(row.Name))
		items = append(items, managedTransferKey(item, row, "missing_upstream"))
	}
	return api.ZoneTransferKeyList{ZoneId: zoneID, Items: items}
}

func emptyTransferKey(value, status string) api.ZoneTransferKey {
	return api.ZoneTransferKey{
		Value: value, Status: api.ZoneTransferKeyStatus(status),
		KeyId: nullable.NewNullNullable[api.NullableString](), DetachId: nullable.NewNullNullable[api.NullableString](),
		Name: nullable.NewNullNullable[api.NullableString](), Algorithm: nullable.NewNullNullable[api.NullableString](),
		Description: nullable.NewNullNullable[api.NullableString](),
	}
}

func managedTransferKey(item api.ZoneTransferKey, row database.TsigManagedKey, status string) api.ZoneTransferKey {
	item.Status = api.ZoneTransferKeyStatus(status)
	item.KeyId = nullableText(tsigKeyID(row.Name))
	item.Name = nullableText(tsigDisplayName(row.Name))
	item.Algorithm = nullableText(row.Algorithm)
	item.Description = nullableText(row.Description)
	return item
}
