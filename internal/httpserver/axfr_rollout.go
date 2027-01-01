package httpserver

import (
	"context"
	"errors"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/oapi-codegen/nullable"
	"golang.org/x/sync/errgroup"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/axfr"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/tsigkey"
)

type axfrScope struct {
	actor       database.Actor
	group, zone string
	definition  *api.AXFRDefinition
}

func (h *axfrHandler) targets(ctx context.Context, s *database.Store, scope axfrScope, all bool) ([]string, error) {
	id, epoch := h.config.UpstreamID, scope.actor.AXFREpoch
	if scope.zone != "" {
		name, ok := transferZoneName(scope.zone)
		if !ok {
			return nil, database.ErrInvalid
		}
		return []string{name}, nil
	}
	if scope.group != "" {
		if _, err := s.AXFRGroup(ctx, id, scope.group); err != nil {
			return nil, err
		}
		return s.AXFRUsage(ctx, database.AXFRGroupUsageParams{Epoch: epoch, Upstream: id, GroupID: scope.group, PageSize: math.MaxInt32})
	}
	zones, err := s.AXFRZones(ctx, id, epoch)
	if err != nil || !all {
		return zones, err
	}
	live, err := listTransferZones(ctx, h.config.Upstream)
	if err != nil {
		return nil, axfrIncomplete(err)
	}
	for _, z := range live {
		name, ok := transferZoneName(*z.Id)
		if !ok {
			return nil, axfrIncomplete(database.ErrInvalid)
		}
		zones = append(zones, name)
	}
	slices.Sort(zones)
	return slices.Compact(zones), nil
}

func axfrIncomplete(err error) error {
	return httpapi.NewDetailedError(httpapi.KindUnavailable, err, "AXFR source comparison incomplete; drift is unknown")
}

func (scope axfrScope) readFailure(state axfrState, err error) error {
	if !errors.Is(err, database.ErrNotFound) {
		return axfrIncomplete(err)
	}
	if scope.zone != "" {
		return database.ErrNotFound
	}
	advice := "check attachments"
	if len(state.Groups) == 0 && len(state.Owned) > 0 {
		advice = "resync this zone to clear pending ownership"
	}
	return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "AXFR comparison incomplete: zone "+state.Zone+" is missing from PowerDNS; "+advice)
}

func staleAXFRPreview() error {
	return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "AXFR review is stale; preview the changes again")
}

type axfrReview struct {
	id     string
	group  database.AXFRSourceGroup
	states []axfrState
}

func (h *axfrHandler) review(ctx context.Context, s *database.Store, scope axfrScope, zones []string) (axfrReview, error) {
	ctx, cancel := context.WithTimeout(ctx, h.config.MutationTimeout)
	defer cancel()
	var result axfrReview
	u := h.config.UpstreamID
	if scope.group != "" {
		g, err := axfrDefinition(*scope.definition, u)
		if err != nil {
			return result, err
		}
		old, err := s.AXFRGroup(ctx, u, scope.group)
		if err != nil {
			return result, err
		}
		g.ID, g.Revision = old.ID, old.Revision
		result.group = g
	}
	// A locked review uses one pgx connection. Only the PowerDNS reads may
	// run concurrently. Keep the original zone order for the preview digest.
	result.states = make([]axfrState, len(zones))
	for i, name := range zones {
		state := &result.states[i]
		state.Zone, state.ID = name, tsigkey.EncodeID(name)
		groups, owned, err := s.AXFRZoneState(ctx, database.AXFRZone{Epoch: scope.actor.AXFREpoch, Upstream: u, Name: name})
		if err != nil {
			return result, axfrIncomplete(err)
		}
		state.Groups, state.Owned = groups, owned
	}
	scan, scanCtx := errgroup.WithContext(ctx)
	scan.SetLimit(tsigScanConcurrency)
	for i := range result.states {
		if scanCtx.Err() != nil {
			break
		}
		state := &result.states[i]
		scan.Go(func() error {
			values, err := readTransferMetadata(scanCtx, h.config.Upstream, state.ID, axfrMetadataKind)
			if err != nil {
				return scope.readFailure(*state, err)
			}
			state.Live = values
			return nil
		})
	}
	if err := scan.Wait(); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, axfrIncomplete(err)
	}
	result.id = axfrDigest([]any{scope.actor.AXFREpoch, result.group, result.states})
	if scope.group != "" {
		for j := range result.states {
			state := &result.states[j]
			i := slices.IndexFunc(state.Groups, func(g database.AXFRSourceGroup) bool { return g.ID == scope.group })
			if i < 0 {
				return result, staleAXFRPreview()
			}
			prior := state.Groups[i]
			state.retained = map[string]bool{axfr.AutoNS: prior.AutoNS}
			for _, source := range prior.Sources {
				state.retained[source] = true
			}
			state.Groups[i] = result.group
		}
	}
	return result, nil
}

func (h *axfrHandler) report(ctx context.Context, scope axfrScope, limit *api.Limit, cursor *api.Cursor) (api.AXFRReport, error) {
	ctx, cancel := context.WithTimeout(ctx, h.config.MutationTimeout)
	defer cancel()
	out := api.AXFRReport{Zones: []api.AXFRDelta{}, NextCursor: nullable.NewNullNullable[string]()}
	n, key, err := decodeAXFRPage(limit, cursor)
	if err != nil {
		return out, err
	}
	start := 0
	if cursor != nil {
		start, err = strconv.Atoi(key)
		if err != nil || start <= 0 || strconv.Itoa(start) != key {
			return out, database.ErrInvalid
		}
	}
	if scope.definition != nil {
		if _, err := axfrDefinition(*scope.definition, h.config.UpstreamID); err != nil {
			return out, err
		}
	}
	s := h.config.Store
	names, err := h.targets(ctx, s, scope, true)
	if err != nil {
		return out, err
	}
	r, err := h.review(ctx, s, scope, names)
	if err != nil {
		return out, err
	}
	if scope.group != "" {
		out.PreviewId = &r.id
	}
	if cursor != nil && axfrCursor(r.id, key) != *cursor {
		if scope.group != "" {
			return out, staleAXFRPreview()
		}
		return out, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "AXFR drift has changed; restart the drift check")
	}
	if cursor != nil && start >= len(names) {
		return out, database.ErrInvalid
	}
	for i := start; i < len(names); i++ {
		diff := r.states[i].plan().delta
		if scope.group == "" && len(diff.Add)+len(diff.Remove)+len(diff.Unmanaged) == 0 {
			continue
		}
		if len(out.Zones) == n {
			out.NextCursor.Set(axfrCursor(r.id, strconv.Itoa(i)))
			break
		}
		out.Zones = append(out.Zones, diff)
	}
	return out, nil
}

func (h *axfrHandler) applySources(ctx context.Context, scope axfrScope, preview string) (*api.AXFRProgress, error) {
	if scope.definition != nil {
		if _, err := axfrDefinition(*scope.definition, h.config.UpstreamID); err != nil {
			return nil, err
		}
	}
	u, actor := h.config.UpstreamID, scope.actor
	names, err := h.targets(ctx, h.config.Store, scope, false)
	if err != nil {
		return nil, err
	}
	var progress *api.AXFRProgress
	err = h.config.Store.WithAXFRLocks(ctx, u, names, actor.AXFREpoch, func(s *database.Store) error {
		current, err := h.targets(ctx, s, scope, false)
		if err != nil {
			return err
		}
		if !slices.Equal(current, names) {
			return staleAXFRPreview()
		}
		var review axfrReview
		action := "dans.axfr_source.resync"
		if scope.group != "" {
			review, err = h.review(ctx, s, scope, names)
			if err != nil {
				return err
			}
			if preview != review.id {
				return staleAXFRPreview()
			}
			if _, err := s.SaveAXFRGroup(ctx, actor, review.group); err != nil {
				return err
			}
			action = "dans.axfr_source.rollout"
		}
		progress = &api.AXFRProgress{Applied: []string{}, Unchanged: []string{}, Unattempted: []string{}}
		for i, name := range names {
			state, readErr := h.readZone(ctx, s, database.AXFRZone{Epoch: actor.AXFREpoch, Upstream: u, Name: name}, tsigkey.EncodeID(name))
			// Only an explicit zone resync may retire a pending final removal
			// after PowerDNS confirms the zone (and thus its metadata) is gone.
			if scope.zone != "" && errors.Is(readErr, database.ErrNotFound) && len(state.Groups) == 0 && len(state.Owned) > 0 {
				state.Live = nil
				readErr = nil
			}
			if readErr != nil {
				progress.Failed = &name
				progress.Unattempted = names[i+1:]
				return scope.readFailure(state, readErr)
			}
			if scope.group != "" && !slices.Equal(state.Live, review.states[i].Live) {
				progress.Failed = &name
				progress.Unattempted = names[i+1:]
				return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "group saved but live metadata changed; inspect drift")
			}
			plan := state.plan()
			if err := h.push(ctx, s, actor, state, plan, action); err != nil {
				progress.Unattempted = names[i+1:]
				if httpapi.StatusCode(err) == http.StatusGatewayTimeout || errors.Is(err, database.ErrCommitUncertain) {
					progress.Unknown = &name
				} else {
					progress.Failed = &name
				}
				return err
			}
			before := make(map[string]string)
			for _, row := range state.Owned {
				before[row.Source] = row.RawValue
			}
			if slices.Equal(state.Live, plan.values) && maps.Equal(before, plan.owned) {
				progress.Unchanged = append(progress.Unchanged, name)
			} else {
				progress.Applied = append(progress.Applied, name)
			}
		}
		return nil
	})
	return progress, err
}

func (h *axfrHandler) PreviewAXFRGroup(ctx context.Context, r api.PreviewAXFRGroupRequestObject) (api.PreviewAXFRGroupResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.GroupId.String())
	actor, err := axfrActor(ctx, r.ServerId)
	var out api.AXFRReport
	if err == nil {
		out, err = h.report(ctx, axfrScope{actor: actor, group: r.GroupId.String(), definition: r.Body}, r.Params.Limit, r.Params.Cursor)
	}
	if err != nil {
		body, status := axfrError(err)
		return api.PreviewAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.PreviewAXFRGroup200JSONResponse(out), nil
}

func (h *axfrHandler) GetAXFRDrift(ctx context.Context, r api.GetAXFRDriftRequestObject) (api.GetAXFRDriftResponseObject, error) {
	actor, err := axfrActor(ctx, r.ServerId)
	var out api.AXFRReport
	if err == nil {
		out, err = h.report(ctx, axfrScope{actor: actor}, r.Params.Limit, r.Params.Cursor)
	}
	if err != nil {
		body, status := axfrError(err)
		return api.GetAXFRDriftdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetAXFRDrift200JSONResponse(out), nil
}

func (h *axfrHandler) GetZoneAXFRDrift(ctx context.Context, r api.GetZoneAXFRDriftRequestObject) (api.GetZoneAXFRDriftResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.ZoneId)
	actor, err := axfrActor(ctx, r.ServerId)
	var out api.AXFRReport
	if err == nil {
		out, err = h.report(ctx, axfrScope{actor: actor, zone: r.ZoneId}, nil, nil)
	}
	if err != nil {
		body, status := axfrError(err)
		return api.GetZoneAXFRDriftdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetZoneAXFRDrift200JSONResponse(out), nil
}

func (h *axfrHandler) UpdateAXFRGroup(ctx context.Context, r api.UpdateAXFRGroupRequestObject) (api.UpdateAXFRGroupResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.GroupId.String())
	actor, err := axfrActor(ctx, r.ServerId)
	var progress *api.AXFRProgress
	if err == nil {
		progress, err = h.applySources(ctx, axfrScope{actor: actor, group: r.GroupId.String(), definition: &r.Body.Definition}, r.Body.PreviewId)
	}
	if err != nil {
		body, status := axfrError(err)
		return api.UpdateAXFRGroupdefaultJSONResponse{Body: api.AXFRFailure{Error: body.Error, Errors: body.Errors, Progress: progress}, StatusCode: status}, nil
	}
	return api.UpdateAXFRGroup200JSONResponse(*progress), nil
}

func (h *axfrHandler) ResyncAXFRGroups(ctx context.Context, r api.ResyncAXFRGroupsRequestObject) (api.ResyncAXFRGroupsResponseObject, error) {
	actor, err := axfrActor(ctx, r.ServerId)
	var progress *api.AXFRProgress
	if err == nil {
		progress, err = h.applySources(ctx, axfrScope{actor: actor}, "")
	}
	if err != nil {
		body, status := axfrError(err)
		return api.ResyncAXFRGroupsdefaultJSONResponse{Body: api.AXFRFailure{Error: body.Error, Errors: body.Errors, Progress: progress}, StatusCode: status}, nil
	}
	return api.ResyncAXFRGroups200JSONResponse(*progress), nil
}

func (h *axfrHandler) ResyncZoneAXFRSources(ctx context.Context, r api.ResyncZoneAXFRSourcesRequestObject) (api.ResyncZoneAXFRSourcesResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.ZoneId)
	actor, err := axfrActor(ctx, r.ServerId)
	var progress *api.AXFRProgress
	if err == nil {
		progress, err = h.applySources(ctx, axfrScope{actor: actor, zone: r.ZoneId}, "")
	}
	if err != nil {
		body, status := axfrError(err)
		return api.ResyncZoneAXFRSourcesdefaultJSONResponse{Body: api.AXFRFailure{Error: body.Error, Errors: body.Errors, Progress: progress}, StatusCode: status}, nil
	}
	return api.ResyncZoneAXFRSources200JSONResponse(*progress), nil
}
