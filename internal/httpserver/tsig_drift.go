package httpserver

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/oapi-codegen/nullable"
	"golang.org/x/sync/errgroup"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/tsigkey"
	"github.com/ncode/dans/internal/upstream"
)

// tsigDriftEntry is one reported difference with what resync needs to apply
// it.
type tsigDriftEntry struct {
	item api.TSIGDriftItem
	// row is the managed key of a managed key or attachment entry.
	row      database.TsigManagedKey
	keyName  string
	zoneID   string
	zoneName string
}

// tsigDriftState is a drift read: the differences found and the live values
// of every zone read, keyed by canonical zone name. A zone missing from
// PowerDNS has no values entry.
type tsigDriftState struct {
	entries []tsigDriftEntry
	values  map[string][]string
}

func (h *TSIGHandler) GetTSIGKeyDrift(ctx context.Context, request api.GetTSIGKeyDriftRequestObject) (api.GetTSIGKeyDriftResponseObject, error) {
	report, err := h.drift(ctx, request.ServerId, "")
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetTSIGKeyDriftdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetTSIGKeyDrift200JSONResponse(report), nil
}

func (h *TSIGHandler) GetZoneTransferKeyDrift(ctx context.Context, request api.GetZoneTransferKeyDriftRequestObject) (api.GetZoneTransferKeyDriftResponseObject, error) {
	report, err := h.drift(ctx, request.ServerId, request.ZoneId)
	if err != nil {
		body, status := strictAPIError(err)
		return api.GetZoneTransferKeyDriftdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetZoneTransferKeyDrift200JSONResponse(report), nil
}

func (h *TSIGHandler) drift(ctx context.Context, serverID, zoneID string) (api.TSIGDriftReport, error) {
	actor, err := h.managed(ctx, serverID)
	if err != nil {
		return api.TSIGDriftReport{}, err
	}
	state, err := h.readDrift(ctx, h.store, actor, actor.TSIGEpoch, zoneID, true)
	if err != nil {
		return api.TSIGDriftReport{}, err
	}
	items := make([]api.TSIGDriftItem, len(state.entries))
	for index, entry := range state.entries {
		items[index] = entry.item
	}
	if zoneID != "" {
		AccessMetadataFromContext(ctx).SetResourceID(zoneID)
	}
	return api.TSIGDriftReport{Items: items}, nil
}

func incompleteDrift(err error) error {
	return httpapi.NewDetailedError(httpapi.KindUnavailable, err, "the drift read did not complete; retry later")
}

// readDrift compares the managed records with live PowerDNS, for every
// managed key and attachment when zoneID is empty, or for one zone's
// attachments and the managed keys they name. With everyZone and an empty
// zoneID it also reads zones without a recorded attachment, so their unmanaged
// values are reported; resync skips them because it never changes unmanaged
// values. Any failed read fails the whole report. Secrets are compared but
// never reported.
func (h *TSIGHandler) readDrift(ctx context.Context, store TSIGStore, actor database.Actor, epoch int64, zoneID string, everyZone bool) (tsigDriftState, error) {
	zoneName := ""
	if zoneID != "" {
		var ok bool
		if zoneName, ok = transferZoneName(zoneID); !ok {
			return tsigDriftState{}, database.ErrInvalid
		}
	}
	rows, err := store.ListTSIGManagedKeys(ctx, actor, h.upstreamID, epoch)
	if err != nil {
		return tsigDriftState{}, err
	}
	attachments, err := store.ListTSIGManagedAttachments(ctx, actor, h.upstreamID, epoch, zoneName)
	if err != nil {
		return tsigDriftState{}, err
	}
	readCtx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	state := tsigDriftState{values: map[string][]string{}}
	zoneIDs := map[string]string{}
	if zoneID != "" {
		values, err := h.readTransferValues(readCtx, zoneID)
		if errors.Is(err, database.ErrNotFound) {
			return tsigDriftState{}, err
		}
		if err != nil {
			return tsigDriftState{}, incompleteDrift(err)
		}
		state.values[zoneName], zoneIDs[zoneName] = values, zoneID
	}
	keys, err := h.listUpstreamKeys(readCtx)
	if err != nil {
		return tsigDriftState{}, incompleteDrift(err)
	}
	byName := make(map[string]database.TsigManagedKey, len(rows))
	for _, row := range rows {
		byName[row.Name] = row
	}
	scope := rows
	if zoneID != "" {
		scope = nil
		for _, attachment := range attachments {
			if row, ok := byName[attachment.KeyName]; ok && !slices.ContainsFunc(scope, func(r database.TsigManagedKey) bool { return r.ID == row.ID }) {
				scope = append(scope, row)
			}
		}
	}
	slices.SortFunc(scope, func(a, b database.TsigManagedKey) int { return strings.Compare(a.Name, b.Name) })

	live := make([]*api.TSIGKey, len(scope))
	missingZones := map[string]bool{}
	var zoneNames []string
	if zoneID == "" {
		for _, attachment := range attachments {
			if _, seen := zoneIDs[attachment.ZoneName]; !seen {
				zoneIDs[attachment.ZoneName] = tsigKeyID(attachment.ZoneName)
				zoneNames = append(zoneNames, attachment.ZoneName)
			}
		}
	}
	if zoneID == "" && everyZone {
		zones, err := h.listCurrentZones(readCtx)
		if err != nil {
			return tsigDriftState{}, incompleteDrift(err)
		}
		for _, zone := range zones {
			// Key-name rules reject the root zone's name. The root zone cannot
			// hold managed attachments, but its unmanaged values are drift.
			name, err := tsigkey.DecodeID(*zone.Id)
			if err != nil && *zone.Name == "." {
				name, err = ".", nil
			}
			if err != nil {
				return tsigDriftState{}, incompleteDrift(fmt.Errorf("PowerDNS zone ID %q does not name a zone: %w", *zone.Id, err))
			}
			if _, seen := zoneIDs[name]; !seen {
				zoneNames = append(zoneNames, name)
			}
			zoneIDs[name] = *zone.Id
		}
	}
	zoneValues := make([][]string, len(zoneNames))
	group, groupCtx := errgroup.WithContext(readCtx)
	group.SetLimit(tsigScanConcurrency)
	for index, row := range scope {
		if _, found := findTSIGKey(keys, row.Name); !found {
			continue
		}
		group.Go(func() error {
			key, err := h.readUpstreamKey(groupCtx, row.Name)
			live[index] = key
			return err
		})
	}
	for index, name := range zoneNames {
		group.Go(func() error {
			values, err := h.readTransferValues(groupCtx, zoneIDs[name])
			if errors.Is(err, database.ErrNotFound) {
				return nil
			}
			zoneValues[index] = values
			if err == nil && values == nil {
				zoneValues[index] = []string{}
			}
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return tsigDriftState{}, incompleteDrift(err)
	}
	if err := readCtx.Err(); err != nil {
		return tsigDriftState{}, incompleteDrift(err)
	}
	for index, name := range zoneNames {
		if zoneValues[index] == nil {
			missingZones[name] = true
			continue
		}
		state.values[name] = zoneValues[index]
	}

	for index, row := range scope {
		entry := func(status api.TSIGDriftItemStatus) tsigDriftEntry {
			item := newDriftItem(api.Key, status)
			item.KeyId = nullableText(tsigKeyID(row.Name))
			item.KeyName = nullableText(tsigDisplayName(row.Name))
			item.Algorithm = nullableText(row.Algorithm)
			return tsigDriftEntry{item: item, row: row, keyName: row.Name}
		}
		key := live[index]
		if key == nil {
			state.entries = append(state.entries, entry(api.TSIGDriftItemStatusMissingUpstream))
			continue
		}
		if upstreamAlgorithm := stringValue(key.Algorithm); normalizedTSIGAlgorithm(upstreamAlgorithm) != normalizedTSIGAlgorithm(row.Algorithm) {
			mismatch := entry(api.TSIGDriftItemStatusAlgorithmMismatch)
			mismatch.item.UpstreamAlgorithm = nullableText(upstreamAlgorithm)
			state.entries = append(state.entries, mismatch)
		}
		if !sameTSIGSecret(stringValue(key.Key), row.Secret) {
			state.entries = append(state.entries, entry(api.TSIGDriftItemStatusSecretMismatch))
		}
	}
	if zoneID == "" {
		for _, key := range keys {
			if _, managed := byName[key.Canonical]; managed {
				continue
			}
			item := newDriftItem(api.Key, api.TSIGDriftItemStatusUnmanaged)
			item.KeyId = nullableText(tsigKeyID(key.Canonical))
			item.KeyName = nullableText(key.Name)
			item.Algorithm = nullableText(key.Algorithm)
			state.entries = append(state.entries, tsigDriftEntry{item: item, keyName: key.Canonical})
		}
	}

	slices.SortFunc(attachments, func(a, b database.ListTSIGManagedAttachmentsRow) int {
		return cmp.Or(strings.Compare(zoneSortKey(a.ZoneName), zoneSortKey(b.ZoneName)), strings.Compare(a.KeyName, b.KeyName))
	})
	attached := map[string]map[string]bool{}
	for _, attachment := range attachments {
		if attached[attachment.ZoneName] == nil {
			attached[attachment.ZoneName] = map[string]bool{}
		}
		attached[attachment.ZoneName][attachment.KeyName] = true
		row, managed := byName[attachment.KeyName]
		if !managed {
			continue
		}
		values := state.values[attachment.ZoneName]
		if !missingZones[attachment.ZoneName] && slices.ContainsFunc(values, func(value string) bool { return transferValueIs(value, attachment.KeyName) }) {
			continue
		}
		item := newDriftItem(api.Attachment, api.TSIGDriftItemStatusMissingUpstream)
		item.KeyId = nullableText(tsigKeyID(row.Name))
		item.KeyName = nullableText(tsigDisplayName(row.Name))
		item.ZoneId = nullableText(zoneIDs[attachment.ZoneName])
		item.ZoneName = nullableText(tsigDisplayName(attachment.ZoneName))
		item.Value = nullableText(tsigDisplayName(row.Name))
		item.Algorithm = nullableText(row.Algorithm)
		state.entries = append(state.entries, tsigDriftEntry{item: item, row: row, keyName: row.Name, zoneID: zoneIDs[attachment.ZoneName], zoneName: attachment.ZoneName})
	}
	readZones := make([]string, 0, len(state.values))
	for name := range state.values {
		readZones = append(readZones, name)
	}
	slices.SortFunc(readZones, func(a, b string) int { return strings.Compare(zoneSortKey(a), zoneSortKey(b)) })
	for _, name := range readZones {
		for _, value := range state.values[name] {
			keyName, parsed := transferValueKey(value)
			if parsed && attached[name][keyName] {
				if _, managed := byName[keyName]; managed {
					continue
				}
			}
			item := newDriftItem(api.Attachment, api.TSIGDriftItemStatusUnmanaged)
			item.ZoneId = nullableText(zoneIDs[name])
			item.ZoneName = nullableText(tsigZoneDisplayName(name))
			item.Value = nullableText(value)
			if parsed {
				item.KeyId = nullableText(tsigKeyID(keyName))
				item.KeyName = nullableText(tsigDisplayName(keyName))
				if key, ok := findTSIGKey(keys, keyName); ok {
					item.KeyName = nullableText(key.Name)
					item.Algorithm = nullableText(key.Algorithm)
				}
			}
			state.entries = append(state.entries, tsigDriftEntry{item: item, keyName: keyName, zoneID: zoneIDs[name], zoneName: name})
		}
	}
	return state, nil
}

// readUpstreamKey reads one key with its secret, or nil when PowerDNS does
// not have it.
func (h *TSIGHandler) readUpstreamKey(ctx context.Context, name string) (*api.TSIGKey, error) {
	status, body, err := h.fetch(ctx, upstream.MaxProbeBytes, func(client api.ClientInterface) (*http.Response, error) {
		return client.GetTSIGKey(ctx, powerDNSServerID, tsigKeyID(name))
	})
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	var key api.TSIGKey
	if status != http.StatusOK || json.Unmarshal(body, &key) != nil || key.Key == nil {
		return nil, httpapi.NewError(httpapi.KindBadGateway, fmt.Errorf("PowerDNS TSIG key read status %d", status))
	}
	return &key, nil
}

func (h *TSIGHandler) ResyncTSIGKeys(ctx context.Context, request api.ResyncTSIGKeysRequestObject) (api.ResyncTSIGKeysResponseObject, error) {
	result, status, err := h.resync(ctx, request.ServerId, "")
	if err == nil && status == 0 {
		return api.ResyncTSIGKeys200JSONResponse(result), nil
	}
	failed, body, status := tsigResyncStopped(result, status, err)
	switch status {
	case http.StatusConflict:
		return api.ResyncTSIGKeys409JSONResponse(failed), nil
	case http.StatusBadGateway:
		return api.ResyncTSIGKeys502JSONResponse(failed), nil
	case http.StatusServiceUnavailable:
		return api.ResyncTSIGKeys503JSONResponse(failed), nil
	case http.StatusGatewayTimeout:
		return api.ResyncTSIGKeys504JSONResponse(failed), nil
	}
	return api.ResyncTSIGKeysdefaultJSONResponse{Body: body, StatusCode: status}, nil
}

func (h *TSIGHandler) ResyncZoneTransferKeys(ctx context.Context, request api.ResyncZoneTransferKeysRequestObject) (api.ResyncZoneTransferKeysResponseObject, error) {
	result, status, err := h.resync(ctx, request.ServerId, request.ZoneId)
	if err == nil && status == 0 {
		return api.ResyncZoneTransferKeys200JSONResponse(result), nil
	}
	failed, body, status := tsigResyncStopped(result, status, err)
	switch status {
	case http.StatusConflict:
		return api.ResyncZoneTransferKeys409JSONResponse(failed), nil
	case http.StatusBadGateway:
		return api.ResyncZoneTransferKeys502JSONResponse(failed), nil
	case http.StatusServiceUnavailable:
		return api.ResyncZoneTransferKeys503JSONResponse(failed), nil
	case http.StatusGatewayTimeout:
		return api.ResyncZoneTransferKeys504JSONResponse(failed), nil
	}
	return api.ResyncZoneTransferKeysdefaultJSONResponse{Body: body, StatusCode: status}, nil
}

// tsigResyncStopped is the body of a resync that did not finish: its progress
// when it stopped at status after progress or at a push, and otherwise the
// error body, which the statuses with a declared stop body also carry.
func tsigResyncStopped(result api.TSIGResyncResult, status int, err error) (api.TSIGResyncFailed, api.Error, int) {
	if err != nil {
		body, status := strictAPIError(err)
		return api.TSIGResyncFailed{Error: body.Error, Errors: body.Errors}, body, status
	}
	text, _ := result.Error.Get()
	return api.TSIGResyncFailed{Error: string(text), Applied: &result.Applied, Failed: &result.Failed}, api.Error{}, status
}

// resync pushes every managed key and attachment that differs from PowerDNS,
// one audited request each, keys before attachments, never touching unmanaged
// keys or values. It stops at the first failure; status is that failure's
// status, as tsigStopStatus reports it, and 0 when every difference was
// applied. Locks cover the keys and zones recorded before locking; records
// added meanwhile wait for the next resync.
func (h *TSIGHandler) resync(ctx context.Context, serverID, zoneID string) (api.TSIGResyncResult, int, error) {
	actor, err := h.managed(ctx, serverID)
	if err != nil {
		return api.TSIGResyncResult{}, 0, err
	}
	zoneName := ""
	if zoneID != "" {
		var ok bool
		if zoneName, ok = transferZoneName(zoneID); !ok {
			return api.TSIGResyncResult{}, 0, database.ErrInvalid
		}
	}
	attachments, err := h.store.ListTSIGManagedAttachments(ctx, actor, h.upstreamID, actor.TSIGEpoch, zoneName)
	if err != nil {
		return api.TSIGResyncResult{}, 0, err
	}
	lockedKeys, lockedZones := map[string]bool{}, map[string]bool{}
	if zoneID == "" {
		rows, err := h.store.ListTSIGManagedKeys(ctx, actor, h.upstreamID, actor.TSIGEpoch)
		if err != nil {
			return api.TSIGResyncResult{}, 0, err
		}
		for _, row := range rows {
			lockedKeys[row.Name] = true
		}
	} else {
		lockedZones[tsigZoneLockName(zoneID)] = true
	}
	for _, attachment := range attachments {
		lockedKeys[attachment.KeyName] = true
		if zoneID == "" {
			lockedZones[attachment.ZoneName] = true
		}
	}
	var locks []database.TSIGLock
	for _, name := range slices.Sorted(maps.Keys(lockedKeys)) {
		locks = append(locks, database.TSIGKeyLock(h.upstreamID, name))
	}
	for _, name := range slices.Sorted(maps.Keys(lockedZones)) {
		locks = append(locks, database.TSIGZoneLock(h.upstreamID, name))
	}
	result := api.TSIGResyncResult{Applied: []api.TSIGDriftItem{}, Failed: []api.TSIGDriftItem{}, Error: nullable.NewNullNullable[api.NullableString]()}
	status := 0
	err = h.withManagedLocks(ctx, actor, locks, func(store TSIGStore, epoch int64) error {
		state, err := h.readDrift(ctx, store, actor, epoch, zoneID, false)
		if err != nil {
			return err
		}
		pushed := map[string]bool{}
		stop := func(entry tsigDriftEntry, err error, outcomeUnknown bool) error {
			if len(result.Applied) == 0 && !isTSIGPushError(err) {
				return err
			}
			result.Failed = []api.TSIGDriftItem{entry.item}
			result.Error = nullableText(tsigFailureText(err))
			status = tsigStopStatus(err, outcomeUnknown)
			return errTSIGStopped
		}
		for _, entry := range state.entries {
			if entry.item.Status == api.TSIGDriftItemStatusUnmanaged || !lockedKeys[entry.keyName] {
				continue
			}
			if entry.item.Kind == api.Key {
				if !pushed[entry.keyName] {
					if outcomeUnknown, err := h.resyncKey(ctx, store, actor, entry); err != nil {
						return stop(entry, err, outcomeUnknown)
					}
					pushed[entry.keyName] = true
				}
				result.Applied = append(result.Applied, entry.item)
				continue
			}
			if !lockedZones[entry.zoneName] {
				continue
			}
			values, live := state.values[entry.zoneName]
			if !live {
				return stop(entry, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict,
					"zone "+entry.zoneName+" no longer exists in PowerDNS; detach the key from it"), false)
			}
			changed := append(slices.Clone(values), tsigDisplayName(entry.keyName))
			outcomeUnknown, err := h.writeTransferValues(ctx, store, entry.zoneID, changed, func(digest []byte) (database.DNSIntent, *database.TSIGUndo, error) {
				intent, err := store.CreateDNSIntent(ctx, actor, h.transferIntent(ctx, "dans.zone_transfer_key.resync", entry.zoneID, entry.keyName, digest))
				if err != nil {
					return database.DNSIntent{}, nil, err
				}
				return intent, nil, nil
			})
			if err != nil {
				return stop(entry, err, outcomeUnknown)
			}
			state.values[entry.zoneName] = changed
			result.Applied = append(result.Applied, entry.item)
		}
		return nil
	})
	if status != 0 {
		return result, status, nil
	}
	if err != nil {
		return api.TSIGResyncResult{}, 0, err
	}
	if zoneID != "" {
		AccessMetadataFromContext(ctx).SetResourceID(zoneID)
	}
	return result, 0, nil
}

func (h *TSIGHandler) resyncKey(ctx context.Context, store TSIGStore, actor database.Actor, entry tsigDriftEntry) (bool, error) {
	row := entry.row
	intent, err := store.CreateDNSIntent(ctx, actor, database.DNSIntentInput{
		Action: "dans.tsig_key.resync", TargetKind: database.TSIGKeyTargetKind, TargetID: database.TSIGKeyTarget(h.upstreamID, row.Name),
		RequestDigest: tsigCreateDigest(tsigDisplayName(row.Name), row.Algorithm, row.Description, true),
		Deadline:      mutationDeadline(ctx, h.timeout),
	})
	if err != nil {
		return false, err
	}
	payload, id := upstreamTSIGPayload(row), tsigKeyID(row.Name)
	return h.push(ctx, store, intent, nil, id, false, func(client api.ClientInterface) (*http.Response, error) {
		if entry.item.Status == api.TSIGDriftItemStatusMissingUpstream {
			return client.CreateTSIGKey(ctx, powerDNSServerID, payload)
		}
		return client.PutTSIGKey(ctx, powerDNSServerID, id, payload)
	})
}

func newDriftItem(kind api.TSIGDriftItemKind, status api.TSIGDriftItemStatus) api.TSIGDriftItem {
	null := nullable.NewNullNullable[api.NullableString]
	return api.TSIGDriftItem{
		Kind: kind, Status: status, KeyId: null(), KeyName: null(), ZoneId: null(), ZoneName: null(),
		Value: null(), Algorithm: null(), UpstreamAlgorithm: null(),
	}
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func normalizedTSIGAlgorithm(value string) string {
	return strings.TrimSuffix(strings.ToLower(value), ".")
}

// sameTSIGSecret compares secrets by their decoded octets, so a different
// Base64 spelling of the same key is not reported as drift.
func sameTSIGSecret(a, b string) bool {
	decodedA, errA := base64.StdEncoding.DecodeString(a)
	decodedB, errB := base64.StdEncoding.DecodeString(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return bytes.Equal(decodedA, decodedB)
}
