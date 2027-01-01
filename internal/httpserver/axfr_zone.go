package httpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/upstream"
)

func (h *axfrHandler) readZone(ctx context.Context, s *database.Store, z database.AXFRZone, id string) (axfrState, error) {
	state := axfrState{Zone: z.Name, ID: id}
	var err error
	state.Groups, state.Owned, err = s.AXFRZoneState(ctx, z)
	if err == nil {
		state.Live, err = readTransferMetadata(ctx, h.config.Upstream, id, axfrMetadataKind)
	}
	return state, err
}

func (h *axfrHandler) push(ctx context.Context, s *database.Store, actor database.Actor, state axfrState, plan axfrPlan, action string) error {
	change := database.AXFROwnershipChange{
		Zone:   database.AXFRZone{Epoch: actor.AXFREpoch, Upstream: h.config.UpstreamID, Name: state.Zone},
		Before: map[string]string{}, After: plan.owned,
	}
	for _, row := range state.Owned {
		change.Before[row.Source] = row.RawValue
	}
	if slices.Equal(state.Live, plan.values) {
		return s.RecordAXFROwnership(ctx, actor, change)
	}
	kind := axfrMetadataKind
	var data []byte
	if len(plan.values) != 0 {
		var err error
		data, err = json.Marshal(api.Metadata{Kind: &kind, Metadata: &plan.values})
		if err != nil {
			return err
		}
	}
	digest := sha256.Sum256(data)
	intent, err := s.BeginAXFRWrite(ctx, actor, change, database.DNSIntentInput{
		Action: action, TargetKind: "powerdns_zone", TargetID: h.config.UpstreamID + ":" + state.ID,
		RequestDigest: digest[:], Deadline: mutationDeadline(ctx, h.config.MutationTimeout),
	})
	if err != nil {
		return err
	}
	meta := AccessMetadataFromContext(ctx)
	meta.SetOperationID(intent.OperationID)
	resp, sendErr := h.config.Upstream.Forward(func(c api.ClientInterface) (*http.Response, error) {
		if len(data) == 0 {
			return c.DeleteMetadata(ctx, powerDNSServerID, state.ID, kind)
		}
		return c.ModifyMetadataWithBody(ctx, powerDNSServerID, state.ID, kind, "application/json", bytes.NewReader(data))
	})
	outcome := database.DNSOutcomeInput{IntentEventID: intent.EventID, OperationID: intent.OperationID, Result: "unknown", ResponseClass: "transport_error"}
	if sendErr == nil {
		meta.SetUpstreamOutcome("response")
		_, _ = readBounded(resp, upstream.MaxProbeBytes)
		outcome.ResponseCode = &resp.StatusCode
		outcome.Result, outcome.ResponseClass = classifyMutationResponse(resp.StatusCode)
	} else {
		meta.SetUpstreamOutcome("transport_error")
	}
	end, cancel := outcomeContext(ctx, h.config.MutationTimeout)
	defer cancel()
	if err := s.FinishAXFRWrite(end, change, outcome); err != nil {
		h.config.AuditFailures.ReportAuditFailure()
		return httpapi.NewDetailedError(httpapi.KindGatewayTimeout, err, "AXFR source outcome not recorded; inspect drift")
	}
	if sendErr != nil {
		return httpapi.NewDetailedError(httpapi.KindGatewayTimeout, sendErr, "AXFR source write outcome unknown; inspect drift")
	}
	if outcome.Result != "succeeded" {
		return upstreamFailure(resp.StatusCode)
	}
	return nil
}

func (state axfrState) removeUnmanaged(id string) (axfrPlan, error) {
	view := state.plan().view
	idx := slices.IndexFunc(view.Sources, func(v api.AXFRSource) bool { return v.RemoveId != nil && *v.RemoveId == id })
	if idx < 0 {
		return axfrPlan{}, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "unmanaged entry changed; refresh the zone")
	}
	p := axfrPlan{values: slices.Clone(state.Live), owned: map[string]string{}}
	for _, row := range state.Owned {
		p.owned[row.Source] = row.RawValue
	}
	item := view.Sources[idx]
	key := sourceKey(item.Value)
	other := false
	for i, value := range state.Live {
		if i != idx && sourceKey(value) == key {
			other = true
		}
	}
	if len(item.Groups) > 0 && !other {
		p.owned[key] = item.Value
	} else {
		p.values = slices.Delete(p.values, idx, idx+1)
	}
	return p, nil
}

func (h *axfrHandler) zone(ctx context.Context, server, id, group, remove string, attach bool) (api.AXFRZone, error) {
	AccessMetadataFromContext(ctx).SetResourceID(id)
	actor, err := axfrActor(ctx, server)
	if err != nil {
		return api.AXFRZone{}, err
	}
	name, ok := transferZoneName(id)
	if !ok {
		return api.AXFRZone{}, database.ErrInvalid
	}
	z := database.AXFRZone{Epoch: actor.AXFREpoch, Upstream: h.config.UpstreamID, Name: name}
	if group == "" && remove == "" {
		state, err := h.readZone(ctx, h.config.Store, z, id)
		if err != nil {
			return api.AXFRZone{}, err
		}
		return state.plan().view, nil
	}
	var result api.AXFRZone
	saved := false
	err = h.config.Store.WithAXFRLocks(ctx, z.Upstream, []string{name}, z.Epoch, func(s *database.Store) error {
		if group != "" {
			if _, err := s.AXFRGroup(ctx, z.Upstream, group); err != nil {
				return err
			}
		}
		state, err := h.readZone(ctx, s, z, id)
		index := slices.IndexFunc(state.Groups, func(g database.AXFRSourceGroup) bool { return g.ID == group })
		if err != nil {
			if group == "" || attach || index < 0 || !errors.Is(err, database.ErrNotFound) {
				return err
			}
			if err := s.DetachMissingAXFRGroup(ctx, actor, z, group); err != nil {
				return err
			}
			state.Groups = slices.Delete(state.Groups, index, index+1)
			state.Owned = nil
			result = state.plan().view
			return nil
		}
		var p axfrPlan
		action := "dans.axfr_source.apply"
		if remove != "" {
			action = "dans.axfr_source.remove_unmanaged"
			p, err = state.removeUnmanaged(remove)
			if err != nil {
				return err
			}
		} else {
			p = state.plan()
			obsolete := len(p.delta.Remove) != 0
			if !attach && index >= 0 {
				// Only pre-existing removals are drift. A detach must never restore a missing grant.
				state.Groups = slices.Delete(state.Groups, index, index+1)
				p = state.plan()
			}
			if obsolete || len(p.delta.Add) != 0 {
				return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "managed AXFR sources differ from PowerDNS; inspect drift and resync only after verifying the intended grants")
			}
			if (index >= 0) == attach {
				result = p.view
				return nil
			}
			if err := s.ChangeAXFRAttachment(ctx, actor, z, group, attach); err != nil {
				return err
			}
			saved = true
			if attach {
				state.Groups, _, err = s.AXFRZoneState(ctx, z)
				if err != nil {
					return err
				}
				p = state.plan()
			}
		}
		if err := h.push(ctx, s, actor, state, p, action); err != nil {
			return err
		}
		state.Live = p.values
		_, state.Owned, err = s.AXFRZoneState(ctx, z)
		if err != nil {
			return errors.Join(database.ErrAuditUnavailable, err)
		}
		result = state.plan().view
		return nil
	})
	if err != nil && saved {
		err = errors.Join(errAttachmentSaved, err)
	}
	return result, err
}

func (h *axfrHandler) ListZoneAXFRSources(ctx context.Context, r api.ListZoneAXFRSourcesRequestObject) (api.ListZoneAXFRSourcesResponseObject, error) {
	result, err := h.zone(ctx, r.ServerId, r.ZoneId, "", "", false)
	if err != nil {
		body, status := axfrError(err)
		return api.ListZoneAXFRSourcesdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.ListZoneAXFRSources200JSONResponse(result), nil
}

func (h *axfrHandler) AttachZoneAXFRGroup(ctx context.Context, r api.AttachZoneAXFRGroupRequestObject) (api.AttachZoneAXFRGroupResponseObject, error) {
	result, err := h.zone(ctx, r.ServerId, r.ZoneId, r.GroupId.String(), "", true)
	if err != nil {
		body, status := axfrError(err)
		return api.AttachZoneAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.AttachZoneAXFRGroup200JSONResponse(result), nil
}

func (h *axfrHandler) DetachZoneAXFRGroup(ctx context.Context, r api.DetachZoneAXFRGroupRequestObject) (api.DetachZoneAXFRGroupResponseObject, error) {
	result, err := h.zone(ctx, r.ServerId, r.ZoneId, r.GroupId.String(), "", false)
	if err != nil {
		body, status := axfrError(err)
		return api.DetachZoneAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DetachZoneAXFRGroup200JSONResponse(result), nil
}

func (h *axfrHandler) RemoveUnmanagedAXFRSource(ctx context.Context, r api.RemoveUnmanagedAXFRSourceRequestObject) (api.RemoveUnmanagedAXFRSourceResponseObject, error) {
	result, err := h.zone(ctx, r.ServerId, r.ZoneId, "", r.SourceId, false)
	if err != nil {
		body, status := axfrError(err)
		return api.RemoveUnmanagedAXFRSourcedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.RemoveUnmanagedAXFRSource200JSONResponse(result), nil
}
