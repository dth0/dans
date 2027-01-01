package httpserver

import (
	"context"
	"errors"

	"github.com/oapi-codegen/nullable"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
)

const axfrMetadataKind = "ALLOW-AXFR-FROM"

type axfrHandler struct {
	api.StrictServerInterface
	config GeneratedConfig
}

var errAttachmentSaved = errors.New("AXFR attachment change saved; check drift and resync before making further changes")

func axfrError(err error) (api.Error, int) {
	var body api.Error
	var status int
	if errors.Is(err, database.ErrCommitUncertain) {
		const detail = "AXFR source commit unknown; check current state and drift before continuing"
		body, status = api.Error{Error: detail, Errors: &[]string{detail}}, 504
	} else {
		if errors.Is(err, database.ErrTSIGLockUnavailable) {
			err = httpapi.NewDetailedError(httpapi.KindUnavailable, err, "AXFR source or zone change in progress")
		}
		body, status = strictAPIError(err)
	}
	if errors.Is(err, errAttachmentSaved) {
		details := []string{errAttachmentSaved.Error()}
		if body.Errors != nil {
			details = append(details, (*body.Errors)...)
		}
		body.Errors = &details
	}
	return body, status
}

func axfrActor(ctx context.Context, server string) (database.Actor, error) {
	actor, err := serverOperator(ctx, server)
	if err != nil {
		return database.Actor{}, err
	}
	if !actor.AXFRManaged {
		return database.Actor{}, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict, "managed AXFR source mode is disabled")
	}
	return actor, nil
}

func (h *axfrHandler) mode(ctx context.Context, target string) (api.AXFRMode, error) {
	AccessMetadataFromContext(ctx).SetResourceID("axfr_mode")
	actor, err := serverOperator(ctx, string(powerDNSServerID))
	if err != nil {
		return api.AXFRMode{}, err
	}
	var state database.AXFRMode
	var changed bool
	if target == "" {
		state, err = h.config.Store.GetAXFRMode(ctx)
	} else {
		if target == "on" && !h.config.FeatureModeAllowed {
			return api.AXFRMode{}, httpapi.NewDetailedError(httpapi.KindForbidden, database.ErrForbidden, "this instance's configuration does not allow enabling feature modes (feature_mode_allowed)")
		}
		state, changed, err = h.config.Store.SwitchAXFRMode(ctx, actor, target == "on")
	}
	if err != nil {
		return api.AXFRMode{}, err
	}
	result := api.AXFRMode{
		Mode: api.TSIGModeSwitchMode(state.Mode), Epoch: state.Epoch, Changed: changed, EnableAllowed: h.config.FeatureModeAllowed,
		ChangedBy: nullable.NewNullNullable[api.NullableResourceID](),
		ChangedAt: nullableTimestamp(state.ChangedAt.Valid, state.ChangedAt.Time),
	}
	if state.ChangedByIdentityID != nil {
		result.ChangedBy = tsigActorID(*state.ChangedByIdentityID)
	}
	return result, nil
}

func (h *axfrHandler) GetAXFRMode(ctx context.Context, _ api.GetAXFRModeRequestObject) (api.GetAXFRModeResponseObject, error) {
	mode, err := h.mode(ctx, "")
	if err != nil {
		body, status := axfrError(err)
		return api.GetAXFRModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.GetAXFRMode200JSONResponse(mode), nil
}

func (h *axfrHandler) EnableAXFRMode(ctx context.Context, _ api.EnableAXFRModeRequestObject) (api.EnableAXFRModeResponseObject, error) {
	mode, err := h.mode(ctx, "on")
	if err != nil {
		body, status := axfrError(err)
		return api.EnableAXFRModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.EnableAXFRMode200JSONResponse(mode), nil
}

func (h *axfrHandler) DisableAXFRMode(ctx context.Context, _ api.DisableAXFRModeRequestObject) (api.DisableAXFRModeResponseObject, error) {
	mode, err := h.mode(ctx, "off")
	if err != nil {
		body, status := axfrError(err)
		return api.DisableAXFRModedefaultJSONResponse{Body: body, StatusCode: status}, nil
	}
	return api.DisableAXFRMode200JSONResponse(mode), nil
}
