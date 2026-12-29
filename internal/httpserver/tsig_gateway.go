package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/ncode/dans/internal/database"
	"github.com/ncode/dans/internal/httpapi"
)

// TSIGWriteRejectionRecorder audits PowerDNS-compatible TSIG writes refused
// while the TSIG mode is on.
type TSIGWriteRejectionRecorder interface {
	RecordTSIGWriteRejection(context.Context, database.Actor, database.TSIGWriteRejection) error
}

const (
	dansTSIGKeysRoute     = "/api/v1/dans/servers/localhost/tsig-keys"
	dansTransferKeysRoute = "/api/v1/dans/servers/localhost/zones/{zone_id}/transfer-keys/{tsig_key_id}"
)

// rejectManagedTSIGWrite refuses a PowerDNS-compatible TSIG write, without an
// intent or an upstream request, when the request's authorization snapshot
// has the TSIG mode on. It reports whether the request was refused. A lost
// rejection audit is reported like any other lost terminal audit, and the
// write is still refused.
func (proxy *PowerDNSProxy) rejectManagedTSIGWrite(w http.ResponseWriter, request *http.Request, operation, targetKind, targetID, instead string) bool {
	actor, ok := ActorFromContext(request.Context())
	if !ok || !actor.TSIGManaged {
		return false
	}
	requestID := RequestIDFromContext(request.Context())
	actor.RequestID = requestID
	rejection := database.TSIGWriteRejection{Operation: operation, TargetKind: targetKind, TargetID: auditTargetID(targetID)}
	if proxy.TSIGRejections == nil || proxy.TSIGRejections.RecordTSIGWriteRejection(request.Context(), actor, rejection) != nil {
		if proxy.AuditFailures != nil {
			proxy.AuditFailures.ReportAuditFailure()
		}
	}
	httpapi.WriteError(w, requestID, httpapi.NewDetailedError(httpapi.KindConflict, database.ErrConflict,
		"managed TSIG mode is on; "+instead))
	return true
}

// auditTargetID fits a target ID derived from a client's request into what the
// audit store accepts, valid UTF-8 without NUL and at most
// database.MaxAuditTargetBytes long, so an unusual request cannot cost its audit
// record.
func auditTargetID(target string) string {
	target = strings.ReplaceAll(strings.ToValidUTF8(target, "\uFFFD"), "\x00", "\uFFFD")
	if len(target) <= database.MaxAuditTargetBytes {
		return target
	}
	end := database.MaxAuditTargetBytes
	for !utf8.RuneStart(target[end]) {
		end--
	}
	return target[:end]
}

// requestedZoneTarget is the audit target of a zone-create request: the
// requested zone name, like the target of the creation itself, or the
// collection path when the body names no zone.
func (proxy *PowerDNSProxy) requestedZoneTarget(request *http.Request, body []byte) string {
	var requested struct {
		Name *string `json:"name"`
	}
	if json.Unmarshal(body, &requested) == nil && requested.Name != nil && *requested.Name != "" {
		return proxy.UpstreamID + ":" + *requested.Name
	}
	return proxy.resourceTarget(request)
}

// bufferBody reads the request body and replaces it with a rereadable copy.
func bufferBody(request *http.Request) ([]byte, error) {
	body, err := readBody(request)
	if err != nil {
		return nil, err
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	return body, nil
}

// jsonMemberValues returns every value of the named member of a JSON object,
// so a body repeating a member cannot hide one of its values from a check.
// A body that is not a JSON object yields what was read before the error;
// PowerDNS rejects such bodies itself.
func jsonMemberValues(body []byte, name string) []json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	var values []json.RawMessage
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return values
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return values
		}
		if key, ok := token.(string); ok && key == name {
			values = append(values, value)
		}
	}
	return values
}

func namesTransferKeyKind(body []byte) bool {
	for _, value := range jsonMemberValues(body, "kind") {
		var kind string
		if json.Unmarshal(value, &kind) == nil && strings.EqualFold(kind, transferKeyMetadataKind) {
			return true
		}
	}
	return false
}

func setsMasterTSIGKeys(body []byte) bool {
	for _, value := range jsonMemberValues(body, "master_tsig_key_ids") {
		var ids []json.RawMessage
		if json.Unmarshal(value, &ids) == nil && len(ids) != 0 {
			return true
		}
	}
	return false
}

// namesMasterTSIGKeys reports whether a zone update would write
// TSIG-ALLOW-AXFR. PowerDNS replaces the metadata with the member's keys for
// any value but null, so an empty list, or a value that is not a list,
// clears it.
func namesMasterTSIGKeys(body []byte) bool {
	for _, value := range jsonMemberValues(body, "master_tsig_key_ids") {
		if !bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return true
		}
	}
	return false
}
