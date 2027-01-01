package httpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/axfr"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
	"github.com/ncode/dans/internal/identifier"
	"github.com/ncode/dans/internal/page"
)

func axfrDefinition(input api.AXFRDefinition, upstream string) (database.AXFRSourceGroup, error) {
	g := database.AXFRSourceGroup{Upstream: upstream, Name: strings.TrimSpace(input.Name), AutoNS: input.AutoNs != nil && *input.AutoNs}
	if input.Description != nil {
		g.Description = *input.Description
	}
	if g.Name == "" || strings.ContainsRune(g.Name, 0) || strings.ContainsRune(g.Description, 0) {
		return g, database.ErrInvalid
	}
	var sources []string
	if input.Sources != nil {
		sources = *input.Sources
	}
	values, err := axfr.Normalize(sources, g.AutoNS)
	if err != nil {
		return g, httpapi.NewDetailedError(httpapi.KindInvalidRequest, err, err.Error())
	}
	g.Sources = values
	return g, nil
}

func axfrGroup(g database.AXFRSourceGroup) api.AXFRGroup {
	return api.AXFRGroup{Id: uuid.MustParse(g.ID), Name: g.Name, Description: g.Description, AutoNs: g.AutoNS, Sources: g.Sources, Revision: g.Revision}
}

func decodeAXFRPage(limit *api.Limit, cursor *api.Cursor) (int, string, error) {
	n, err := page.NormalizeLimit(intValue(limit))
	if err != nil {
		return 0, "", database.ErrInvalid
	}
	if cursor == nil {
		return n, "", nil
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(*cursor)
	if err != nil || strings.ContainsAny(*cursor, "\r\n") || len(key) <= sha256.Size || !utf8.Valid(key[sha256.Size:]) || strings.ContainsRune(string(key[sha256.Size:]), 0) {
		return 0, "", database.ErrInvalid
	}
	return n, string(key[sha256.Size:]), nil
}

func axfrPage(limit *api.Limit, cursor *api.Cursor, scope string) (int, string, error) {
	n, after, err := decodeAXFRPage(limit, cursor)
	if err != nil || (cursor != nil && axfrCursor(scope, after) != *cursor) {
		return 0, "", database.ErrInvalid
	}
	return n, after, nil
}

func axfrCursor(scope, after string) string {
	hash := sha256.Sum256([]byte(scope + "\x00" + after))
	return base64.RawURLEncoding.EncodeToString(append(hash[:], after...))
}

func (h *axfrHandler) ListAXFRGroups(ctx context.Context, r api.ListAXFRGroupsRequestObject) (api.ListAXFRGroupsResponseObject, error) {
	fail := func(err error) api.ListAXFRGroupsResponseObject {
		body, status := axfrError(err)
		return api.ListAXFRGroupsdefaultJSONResponse{Body: body, StatusCode: status}
	}
	if _, err := axfrActor(ctx, r.ServerId); err != nil {
		return fail(err), nil
	}
	prefix := ""
	if r.Params.NamePrefix != nil {
		prefix = *r.Params.NamePrefix
	}
	scope := "axfr-groups:" + prefix
	n, after, err := axfrPage(r.Params.Limit, r.Params.Cursor, scope)
	if err != nil || strings.ContainsRune(prefix, 0) {
		return fail(database.ErrInvalid), nil
	}
	rows, err := h.config.Store.AXFRGroups(ctx, database.ListAXFRGroupsParams{Upstream: h.config.UpstreamID, Prefix: prefix, AfterName: after, PageSize: int32(n + 1)})
	if err != nil {
		return fail(err), nil
	}
	out := api.AXFRGroupPage{Items: []api.AXFRGroup{}, NextCursor: nullable.NewNullNullable[string]()}
	for i, g := range rows {
		if i == n {
			out.NextCursor.Set(axfrCursor(scope, rows[n-1].Name))
			break
		}
		out.Items = append(out.Items, axfrGroup(g))
	}
	return api.ListAXFRGroups200JSONResponse(out), nil
}

func (h *axfrHandler) GetAXFRGroup(ctx context.Context, r api.GetAXFRGroupRequestObject) (api.GetAXFRGroupResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.GroupId.String())
	_, err := axfrActor(ctx, r.ServerId)
	var g database.AXFRSourceGroup
	if err == nil {
		g, err = h.config.Store.AXFRGroup(ctx, h.config.UpstreamID, r.GroupId.String())
	}
	if err != nil {
		body, status := axfrError(err)
		return api.GetAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetAXFRGroup200JSONResponse(axfrGroup(g)), nil
}

func (h *axfrHandler) CreateAXFRGroup(ctx context.Context, r api.CreateAXFRGroupRequestObject) (api.CreateAXFRGroupResponseObject, error) {
	actor, err := axfrActor(ctx, r.ServerId)
	var g database.AXFRSourceGroup
	if err == nil {
		g, err = axfrDefinition(*r.Body, h.config.UpstreamID)
	}
	if err == nil {
		g.ID, err = identifier.NewUUID()
	}
	if err == nil {
		err = h.config.Store.WithAXFRLocks(ctx, g.Upstream, nil, actor.AXFREpoch, func(s *database.Store) error {
			var saveErr error
			g, saveErr = s.SaveAXFRGroup(ctx, actor, g)
			return saveErr
		})
	}
	if err != nil {
		body, status := axfrError(err)
		return api.CreateAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	AccessMetadataFromContext(ctx).SetResourceID(g.ID)
	return api.CreateAXFRGroup201JSONResponse(axfrGroup(g)), nil
}

func (h *axfrHandler) DeleteAXFRGroup(ctx context.Context, r api.DeleteAXFRGroupRequestObject) (api.DeleteAXFRGroupResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.GroupId.String())
	actor, err := axfrActor(ctx, r.ServerId)
	id, upstream := r.GroupId.String(), h.config.UpstreamID
	if err == nil {
		err = h.config.Store.WithAXFRLocks(ctx, upstream, nil, actor.AXFREpoch, func(s *database.Store) error {
			zones, err := s.AXFRUsage(ctx, database.AXFRGroupUsageParams{Epoch: actor.AXFREpoch, Upstream: upstream, GroupID: id, PageSize: 1})
			if err != nil {
				return err
			}
			if len(zones) > 0 {
				return httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, fmt.Sprintf("group attached to %s; see /axfr-groups/%s/usage before deletion", zones[0], id))
			}
			return s.RemoveAXFRGroup(ctx, actor, upstream, id)
		})
	}
	if err != nil {
		body, status := axfrError(err)
		return api.DeleteAXFRGroupdefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DeleteAXFRGroup204Response{}, nil
}

func (h *axfrHandler) GetAXFRGroupUsage(ctx context.Context, r api.GetAXFRGroupUsageRequestObject) (api.GetAXFRGroupUsageResponseObject, error) {
	AccessMetadataFromContext(ctx).SetResourceID(r.GroupId.String())
	fail := func(err error) api.GetAXFRGroupUsageResponseObject {
		body, status := axfrError(err)
		return api.GetAXFRGroupUsagedefaultJSONResponse{Body: body, StatusCode: status}
	}
	actor, err := axfrActor(ctx, r.ServerId)
	if err != nil {
		return fail(err), nil
	}
	id := r.GroupId.String()
	n, after, err := axfrPage(r.Params.Limit, r.Params.Cursor, id)
	if err != nil {
		return fail(err), nil
	}
	if _, err := h.config.Store.AXFRGroup(ctx, h.config.UpstreamID, id); err != nil {
		return fail(err), nil
	}
	zones, err := h.config.Store.AXFRUsage(ctx, database.AXFRGroupUsageParams{Epoch: actor.AXFREpoch, Upstream: h.config.UpstreamID, GroupID: id, PageSize: int32(n + 1), AfterZone: after})
	if err != nil {
		return fail(err), nil
	}
	out := api.AXFRUsage{Zones: zones, NextCursor: nullable.NewNullNullable[string]()}
	if len(zones) > n {
		out.Zones = zones[:n]
		out.NextCursor.Set(axfrCursor(id, zones[n-1]))
	}
	return api.GetAXFRGroupUsage200JSONResponse(out), nil
}
