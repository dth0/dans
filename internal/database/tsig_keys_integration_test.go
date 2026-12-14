//go:build integration

package database

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

func TestStoreTSIGKeyDescriptionsAreAuditedAndOperatorOnly(t *testing.T) {
	t.Parallel()

	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "501")
	writer := insertTestActorToken(t, conn, insertTestIdentity(t, conn, "502", "tsig-writer"), "502")
	input := TSIGKeyDescriptionInput{Upstream: "primary", PowerDNSKeyID: "xfr.example.", Name: "xfr.example", Description: "site A"}

	if _, err := store.PutTSIGKeyDescription(t.Context(), writer, input); !errors.Is(err, ErrForbidden) {
		t.Fatalf("PutTSIGKeyDescription(non-operator) error = %v, want %v", err, ErrForbidden)
	}
	if err := store.RecordTSIGKeyReveal(t.Context(), writer, "primary", "xfr.example."); !errors.Is(err, ErrForbidden) {
		t.Fatalf("RecordTSIGKeyReveal(non-operator) error = %v, want %v", err, ErrForbidden)
	}
	invalid := input
	invalid.PowerDNSKeyID = "XFR.example."
	if _, err := store.PutTSIGKeyDescription(t.Context(), operator, invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("PutTSIGKeyDescription(non-canonical) error = %v, want %v", err, ErrInvalid)
	}

	created, err := store.PutTSIGKeyDescription(t.Context(), operator, input)
	if err != nil || created.Description != "site A" || created.CreatedByIdentityID != operator.IdentityID {
		t.Fatalf("PutTSIGKeyDescription(create) = %+v, %v", created, err)
	}
	input.Description = "site B"
	if updated, err := store.PutTSIGKeyDescription(t.Context(), operator, input); err != nil || updated.ID != created.ID {
		t.Fatalf("PutTSIGKeyDescription(update) = %+v, %v", updated, err)
	}
	if err := store.RecordTSIGKeyReveal(t.Context(), operator, "primary", "xfr.example."); err != nil {
		t.Fatalf("RecordTSIGKeyReveal() error = %v", err)
	}
	if deleted, err := store.DeleteTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example."); err != nil || deleted.ID != created.ID {
		t.Fatalf("DeleteTSIGKeyDescription() = %+v, %v", deleted, err)
	}
	if _, err := store.DeleteTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example."); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteTSIGKeyDescription(missing) error = %v, want %v", err, ErrNotFound)
	}

	rows, err := conn.Query(t.Context(), `
		SELECT action, target_kind, target_id, actor_identity_id::text, details->>'name', details->>'created'
		FROM audit_events WHERE event_kind = 'management' AND action LIKE 'dans.tsig_key%'
		ORDER BY occurred_at, id`)
	if err != nil {
		t.Fatalf("read TSIG audit: %v", err)
	}
	defer rows.Close()
	type event struct{ action, kind, target, actor, name, created string }
	var got []event
	for rows.Next() {
		var e event
		var name, created *string
		if err := rows.Scan(&e.action, &e.kind, &e.target, &e.actor, &name, &created); err != nil {
			t.Fatalf("scan TSIG audit: %v", err)
		}
		if name != nil {
			e.name = *name
		}
		if created != nil {
			e.created = *created
		}
		got = append(got, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate TSIG audit: %v", err)
	}
	want := []event{
		{"dans.tsig_key_description.update", "tsig_key", "primary:xfr.example.", operator.IdentityID, "xfr.example", "true"},
		{"dans.tsig_key_description.update", "tsig_key", "primary:xfr.example.", operator.IdentityID, "xfr.example", "false"},
		{"dans.tsig_key.reveal", "tsig_key", "primary:xfr.example.", operator.IdentityID, "", ""},
		{"dans.tsig_key_description.delete", "tsig_key", "primary:xfr.example.", operator.IdentityID, "xfr.example", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("TSIG audit events = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("TSIG audit event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestStoreTSIGKeyRevealAndDescriptionFailClosedWithoutAudit(t *testing.T) {
	t.Parallel()

	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "503")
	installRejectAuditTrigger(t, conn)

	if err := store.RecordTSIGKeyReveal(t.Context(), operator, "primary", "xfr.example."); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("RecordTSIGKeyReveal(audit unavailable) error = %v, want %v", err, ErrAuditUnavailable)
	}
	if _, err := store.PutTSIGKeyDescription(t.Context(), operator, TSIGKeyDescriptionInput{
		Upstream: "primary", PowerDNSKeyID: "xfr.example.", Name: "xfr.example", Description: "d",
	}); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("PutTSIGKeyDescription(audit unavailable) error = %v, want %v", err, ErrAuditUnavailable)
	}
	var descriptions int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM tsig_key_descriptions`).Scan(&descriptions); err != nil {
		t.Fatalf("count descriptions: %v", err)
	}
	if descriptions != 0 {
		t.Errorf("description rows after audit failure = %d, want 0", descriptions)
	}
}

func TestStoreTSIGKeyOutcomesChangeDescriptionsAtomically(t *testing.T) {
	t.Parallel()

	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "504")
	orphan, err := store.PutTSIGKeyDescription(t.Context(), operator, TSIGKeyDescriptionInput{
		Upstream: "primary", PowerDNSKeyID: "xfr.example.", Name: "xfr.example", Description: "old key",
	})
	if err != nil {
		t.Fatalf("PutTSIGKeyDescription(orphan) error = %v", err)
	}
	newIntent := func(action string, digest byte) DNSIntent {
		t.Helper()
		intent, err := store.CreateDNSIntent(t.Context(), operator, DNSIntentInput{
			Action: action, TargetKind: "tsig_key", TargetID: "primary:xfr.example.",
			Details:       map[string]string{"tsig_key_id": "xfr.example."},
			RequestDigest: bytes.Repeat([]byte{digest}, 32), Deadline: time.Now().Add(time.Minute),
		})
		if err != nil {
			t.Fatalf("CreateDNSIntent(%s) error = %v", action, err)
		}
		return intent
	}
	code := 201
	description := TSIGKeyDescriptionInput{Upstream: "primary", PowerDNSKeyID: "xfr.example.", Name: "xfr.example", Description: "new key"}

	failed := newIntent("dans.tsig_key.create", 0x41)
	if _, err := store.RecordTSIGKeyCreateOutcome(t.Context(), operator, DNSOutcomeInput{
		IntentEventID: failed.EventID, OperationID: failed.OperationID, Result: "failed", ResponseClass: "client_error", ResponseCode: &code,
	}, description); !errors.Is(err, ErrInvalid) {
		t.Fatalf("RecordTSIGKeyCreateOutcome(failed with description) error = %v, want %v", err, ErrInvalid)
	}

	created := newIntent("dans.tsig_key.create", 0x42)
	if _, err := store.RecordTSIGKeyCreateOutcome(t.Context(), operator, DNSOutcomeInput{
		IntentEventID: created.EventID, OperationID: created.OperationID, Result: "succeeded", ResponseClass: "success",
		ResponseCode: &code, ResponseDigest: bytes.Repeat([]byte{0x43}, 32),
	}, description); err != nil {
		t.Fatalf("RecordTSIGKeyCreateOutcome() error = %v", err)
	}
	replaced, err := store.GetTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example.")
	if err != nil || replaced.ID == orphan.ID || replaced.Description != "new key" {
		t.Fatalf("description after create = %+v, %v, want replaced orphan", replaced, err)
	}
	var details string
	if err := conn.QueryRow(t.Context(), `SELECT details->>'tsig_key_id' FROM audit_events WHERE id = $1`, created.EventID).Scan(&details); err != nil || details != "xfr.example." {
		t.Fatalf("intent details tsig_key_id = %q, %v", details, err)
	}

	unknown := newIntent("dans.tsig_key.delete", 0x44)
	if _, err := store.RecordTSIGKeyDeleteOutcome(t.Context(), DNSOutcomeInput{
		IntentEventID: unknown.EventID, OperationID: unknown.OperationID, Result: "unknown", ResponseClass: "transport_error",
	}, "primary", "xfr.example.", false); err != nil {
		t.Fatalf("RecordTSIGKeyDeleteOutcome(unknown) error = %v", err)
	}
	if _, err := store.GetTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example."); err != nil {
		t.Fatalf("description after unknown delete error = %v, want kept", err)
	}

	removedCode := 204
	removed := newIntent("dans.tsig_key.delete", 0x45)
	installRejectAuditTrigger(t, conn)
	if _, err := store.RecordTSIGKeyDeleteOutcome(t.Context(), DNSOutcomeInput{
		IntentEventID: removed.EventID, OperationID: removed.OperationID, Result: "succeeded", ResponseClass: "success",
		ResponseCode: &removedCode, ResponseDigest: bytes.Repeat([]byte{0x46}, 32),
	}, "primary", "xfr.example.", true); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("RecordTSIGKeyDeleteOutcome(audit unavailable) error = %v, want %v", err, ErrAuditUnavailable)
	}
	if _, err := store.GetTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example."); err != nil {
		t.Fatalf("description after failed outcome commit error = %v, want kept", err)
	}
	if _, err := conn.Exec(t.Context(), `DROP TRIGGER reject_audit_insert ON audit_events; DROP FUNCTION reject_audit_insert()`); err != nil {
		t.Fatalf("restore audit persistence: %v", err)
	}
	for range 2 {
		if _, err := store.RecordTSIGKeyDeleteOutcome(t.Context(), DNSOutcomeInput{
			IntentEventID: removed.EventID, OperationID: removed.OperationID, Result: "succeeded", ResponseClass: "success",
			ResponseCode: &removedCode, ResponseDigest: bytes.Repeat([]byte{0x46}, 32),
		}, "primary", "xfr.example.", true); err != nil {
			t.Fatalf("RecordTSIGKeyDeleteOutcome() error = %v", err)
		}
	}
	if _, err := store.GetTSIGKeyDescription(t.Context(), operator, "primary", "xfr.example."); !errors.Is(err, ErrNotFound) {
		t.Fatalf("description after delete error = %v, want %v", err, ErrNotFound)
	}
}
