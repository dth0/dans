//go:build integration

package database

import (
	"bytes"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func tsigTestIntent(action string, digest byte) DNSIntentInput {
	return DNSIntentInput{
		Action: action, TargetKind: TSIGKeyTargetKind, TargetID: "primary:xfr.example.",
		RequestDigest: bytes.Repeat([]byte{digest}, 32), Deadline: time.Now().Add(time.Minute),
	}
}

func tsigTestKey(epoch int64, name string) TSIGManagedKeyInput {
	return TSIGManagedKeyInput{
		Epoch: epoch, Upstream: "primary", Name: name, Algorithm: "hmac-sha256",
		Secret: "c2VjcmV0LW9uZQ==", Description: "site A secondary",
	}
}

func TestStoreTSIGModeStartsOffAndIsReadAtAuthentication(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator, secret := insertTestOperatorWithSecret(t, conn, "601")
	writer := insertTestActorToken(t, conn, insertTestIdentity(t, conn, "602", "tsig-mode-writer"), "602")

	mode, err := store.GetTSIGMode(t.Context())
	if err != nil || mode.On || mode.Epoch != 0 || mode.ChangedBy != nil {
		t.Fatalf("GetTSIGMode() on a fresh database = %+v, %v, want off at epoch 0", mode, err)
	}
	if actor, err := store.Authenticate(t.Context(), secret); err != nil || actor.TSIGManaged || actor.TSIGEpoch != 0 {
		t.Fatalf("Authenticate() before enable = %+v, %v", actor, err)
	}
	if _, _, err := store.SwitchTSIGMode(t.Context(), writer, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("SwitchTSIGMode(non-operator) error = %v, want %v", err, ErrForbidden)
	}

	enabled, changed, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil || !changed || !enabled.On || enabled.Epoch != 1 || enabled.ChangedBy == nil || *enabled.ChangedBy != operator.IdentityID {
		t.Fatalf("SwitchTSIGMode(on) = %+v, %t, %v", enabled, changed, err)
	}
	if actor, err := store.Authenticate(t.Context(), secret); err != nil || !actor.TSIGManaged || actor.TSIGEpoch != 1 {
		t.Fatalf("Authenticate() after enable = %+v, %v", actor, err)
	}
	if again, changed, err := store.SwitchTSIGMode(t.Context(), operator, true); err != nil || changed || again.Epoch != 1 {
		t.Fatalf("SwitchTSIGMode(on again) = %+v, %t, %v, want unchanged", again, changed, err)
	}
	disabled, changed, err := store.SwitchTSIGMode(t.Context(), operator, false)
	if err != nil || !changed || disabled.On || disabled.Epoch != 1 {
		t.Fatalf("SwitchTSIGMode(off) = %+v, %t, %v, want off keeping epoch 1", disabled, changed, err)
	}

	var actions []string
	rows, err := conn.Query(t.Context(), `SELECT action FROM audit_events WHERE target_kind = 'tsig_mode' ORDER BY occurred_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	if strings.Join(actions, ",") != "dans.tsig_mode.enable,dans.tsig_mode.disable" {
		t.Errorf("mode audit actions = %v", actions)
	}
}

func TestStoreTSIGReenableHidesEarlierEpochs(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "603")
	first, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(first.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 1))
	if err != nil {
		t.Fatalf("CreateTSIGManagedKey() error = %v", err)
	}
	if _, _, err := store.AttachTSIGManagedKey(t.Context(), operator, key, "a.example.", tsigTestIntent("dans.zone_transfer_key.attach", 2)); err != nil {
		t.Fatalf("AttachTSIGManagedKey() error = %v", err)
	}
	if _, _, err := store.SwitchTSIGMode(t.Context(), operator, false); err != nil {
		t.Fatal(err)
	}
	if count := countRows(t, conn, "tsig_managed_keys"); count != 1 {
		t.Fatalf("managed keys after disable = %d, want kept", count)
	}
	second, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil || second.Epoch != 2 {
		t.Fatalf("re-enable = %+v, %v", second, err)
	}
	if keys, err := store.ListTSIGManagedKeys(t.Context(), operator, "primary", second.Epoch); err != nil || len(keys) != 0 {
		t.Fatalf("keys after re-enable = %+v, %v, want none", keys, err)
	}
	if attachments, err := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", second.Epoch, ""); err != nil || len(attachments) != 0 {
		t.Fatalf("attachments after re-enable = %+v, %v, want none", attachments, err)
	}
	if countRows(t, conn, "tsig_managed_keys") != 0 || countRows(t, conn, "tsig_managed_attachments") != 0 {
		t.Error("earlier-epoch rows were not cleared")
	}
	if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(second.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 3)); err != nil {
		t.Fatalf("CreateTSIGManagedKey(same name, new epoch) error = %v", err)
	}
}

func countRows(t *testing.T, conn DBTX, table string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStoreTSIGManagedKeyValidation(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "604")
	writer := insertTestActorToken(t, conn, insertTestIdentity(t, conn, "605", "tsig-key-writer"), "605")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		change func(*TSIGManagedKeyInput)
	}{
		{"empty description", func(input *TSIGManagedKeyInput) { input.Description = "" }},
		{"1025-character description", func(input *TSIGManagedKeyInput) { input.Description = strings.Repeat("a", 1025) }},
		{"non-canonical name", func(input *TSIGManagedKeyInput) { input.Name = "XFR.example." }},
		{"legacy algorithm", func(input *TSIGManagedKeyInput) { input.Algorithm = "hmac-md5" }},
		{"empty secret", func(input *TSIGManagedKeyInput) { input.Secret = "" }},
		{"zero epoch", func(input *TSIGManagedKeyInput) { input.Epoch = 0 }},
	} {
		input := tsigTestKey(mode.Epoch, "xfr.example.")
		tt.change(&input)
		if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, input, tsigTestIntent("dans.tsig_key.create", 4)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: CreateTSIGManagedKey() error = %v, want %v", tt.name, err, ErrInvalid)
		}
	}
	if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), writer, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 5)); !errors.Is(err, ErrForbidden) {
		t.Errorf("CreateTSIGManagedKey(non-operator) error = %v, want %v", err, ErrForbidden)
	}
	for _, description := range []string{"", strings.Repeat("a", 1025)} {
		_, err := conn.Exec(t.Context(), `
			INSERT INTO tsig_managed_keys (id, epoch, upstream, name, algorithm, secret, description, created_by_identity_id, updated_by_identity_id)
			VALUES ('40000000-0000-4000-8000-000000000601', $1, 'primary', 'xfr.example.', 'hmac-sha256', 'c2VjcmV0', $2, $3, $3)`,
			mode.Epoch, description, operator.IdentityID)
		requireSQLState(t, err, "23514")
	}
	key, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 6))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 7)); !errors.Is(err, ErrConflict) {
		t.Errorf("CreateTSIGManagedKey(duplicate) error = %v, want %v", err, ErrConflict)
	}
	if _, err := store.DescribeTSIGManagedKey(t.Context(), operator, key, strings.Repeat("é", 1025)); !errors.Is(err, ErrInvalid) {
		t.Errorf("DescribeTSIGManagedKey(1025) error = %v, want %v", err, ErrInvalid)
	}
	described, err := store.DescribeTSIGManagedKey(t.Context(), operator, key, strings.Repeat("é", 1024))
	if err != nil || described.UpdatedByIdentityID != operator.IdentityID {
		t.Fatalf("DescribeTSIGManagedKey(1024) = %+v, %v", described, err)
	}
	var audited int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE action = 'dans.tsig_key_description.update' AND target_id = 'primary:xfr.example.'`).Scan(&audited); err != nil || audited != 1 {
		t.Errorf("description audit events = %d, %v, want 1", audited, err)
	}
}

func TestStoreTSIGRecordAndForgetAttachmentsAreAudited(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "607")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 1))
	if err != nil {
		t.Fatal(err)
	}
	audits := func(action string) int {
		t.Helper()
		var count int
		if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE action = $1 AND target_kind = 'powerdns_zone' AND target_id = 'primary:a.example.'`, action).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Repeating either change records nothing more.
	for range 2 {
		if err := store.RecordTSIGManagedAttachment(t.Context(), operator, key, "a.example."); err != nil {
			t.Fatal(err)
		}
	}
	if attachments, err := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "a.example."); err != nil || len(attachments) != 1 {
		t.Fatalf("attachments = %+v, %v", attachments, err)
	}
	if got := audits("dans.zone_transfer_key.record"); got != 1 {
		t.Errorf("record audit events = %d, want 1", got)
	}
	for range 2 {
		if err := store.ForgetTSIGManagedAttachment(t.Context(), operator, key, "a.example."); err != nil {
			t.Fatal(err)
		}
	}
	if attachments, err := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "a.example."); err != nil || len(attachments) != 0 {
		t.Fatalf("attachments = %+v, %v", attachments, err)
	}
	if got := audits("dans.zone_transfer_key.forget"); got != 1 {
		t.Errorf("forget audit events = %d, want 1", got)
	}
}

func TestStoreTSIGRevealAuditsOnlyManagedKeys(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "608")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 1)); err != nil {
		t.Fatal(err)
	}
	reveals := func() int {
		t.Helper()
		var count int
		if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE action = 'dans.tsig_key.reveal'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, refused := range []struct {
		epoch int64
		name  string
	}{{mode.Epoch, "other.example."}, {mode.Epoch + 1, "xfr.example."}} {
		if err := store.RecordTSIGKeyReveal(t.Context(), operator, "primary", refused.epoch, refused.name); !errors.Is(err, ErrNotFound) {
			t.Errorf("reveal %s in epoch %d = %v, want ErrNotFound", refused.name, refused.epoch, err)
		}
	}
	if got := reveals(); got != 0 {
		t.Fatalf("reveal events after refusals = %d", got)
	}
	if err := store.RecordTSIGKeyReveal(t.Context(), operator, "primary", mode.Epoch, "xfr.example."); err != nil {
		t.Fatal(err)
	}
	if got := reveals(); got != 1 {
		t.Errorf("reveal events = %d, want 1", got)
	}
}

func TestStoreTSIGChangesCommitWithIntentAndUndoOnFailure(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "606")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	code := 422
	outcome := func(intent DNSIntent, result string, undo *TSIGUndo) {
		t.Helper()
		input := DNSOutcomeInput{IntentEventID: intent.EventID, OperationID: intent.OperationID, Result: result, ResponseClass: "client_error", ResponseCode: &code}
		if result == "unknown" {
			input = DNSOutcomeInput{IntentEventID: intent.EventID, OperationID: intent.OperationID, Result: result, ResponseClass: "transport_error"}
		}
		if _, err := store.RecordTSIGChangeOutcome(t.Context(), input, undo); err != nil {
			t.Fatalf("RecordTSIGChangeOutcome(%s) error = %v", result, err)
		}
	}
	get := func(name string) (TsigManagedKey, error) {
		return store.GetTSIGManagedKey(t.Context(), operator, "primary", mode.Epoch, name)
	}

	_, intent, undo, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "failed.example."), tsigTestIntent("dans.tsig_key.create", 8))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get("failed.example."); err != nil {
		t.Fatalf("key before the outcome error = %v, want recorded with the intent", err)
	}
	outcome(intent, "failed", undo)
	if _, err := get("failed.example."); !errors.Is(err, ErrNotFound) {
		t.Fatalf("key after failed create error = %v, want removed", err)
	}

	key, intent, undo, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 9))
	if err != nil {
		t.Fatal(err)
	}
	outcome(intent, "unknown", undo)
	if _, err := get("xfr.example."); err != nil {
		t.Fatalf("key after unknown create error = %v, want kept", err)
	}

	rotated, intent, undo, err := store.RotateTSIGManagedKey(t.Context(), operator, key, "bmV3LXNlY3JldA==", tsigTestIntent("dans.tsig_key.rotate", 10))
	if err != nil || rotated.Secret != "bmV3LXNlY3JldA==" {
		t.Fatalf("RotateTSIGManagedKey() = %+v, %v", rotated, err)
	}
	outcome(intent, "failed", undo)
	if restored, err := get("xfr.example."); err != nil || restored.Secret != key.Secret || !restored.UpdatedAt.Time.Equal(key.UpdatedAt.Time) {
		t.Fatalf("key after failed rotate = %+v, %v, want previous secret", restored, err)
	}

	intent, undo, err = store.AttachTSIGManagedKey(t.Context(), operator, key, "a.example.", tsigTestIntent("dans.zone_transfer_key.attach", 11))
	if err != nil {
		t.Fatal(err)
	}
	outcome(intent, "failed", undo)
	if attachments, _ := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "a.example."); len(attachments) != 0 {
		t.Fatalf("attachments after failed attach = %+v, want none", attachments)
	}
	for index, zone := range []string{"a.example.", "b.example."} {
		intent, undo, err = store.AttachTSIGManagedKey(t.Context(), operator, key, zone, tsigTestIntent("dans.zone_transfer_key.attach", byte(12+index)))
		if err != nil {
			t.Fatal(err)
		}
		outcome(intent, "unknown", undo)
	}
	intent, undo, err = store.AttachTSIGManagedKey(t.Context(), operator, key, "a.example.", tsigTestIntent("dans.zone_transfer_key.attach", 14))
	if err != nil || undo != nil {
		t.Fatalf("repeated AttachTSIGManagedKey() undo = %v, %v, want nothing to undo", undo, err)
	}
	outcome(intent, "failed", undo)
	if attachments, _ := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "a.example."); len(attachments) != 1 {
		t.Fatalf("a failed repeated attach removed the earlier attachment: %+v", attachments)
	}

	intent, undo, err = store.DetachTSIGManagedKey(t.Context(), operator, key, "a.example.", tsigTestIntent("dans.zone_transfer_key.detach", 15))
	if err != nil {
		t.Fatal(err)
	}
	outcome(intent, "failed", undo)
	if attachments, _ := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "a.example."); len(attachments) != 1 || attachments[0].KeyName != "xfr.example." {
		t.Fatalf("attachments after failed detach = %+v, want restored", attachments)
	}

	intent, undo, err = store.DeleteTSIGManagedKey(t.Context(), operator, key, tsigTestIntent("dans.tsig_key.delete", 16))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get("xfr.example."); !errors.Is(err, ErrNotFound) {
		t.Fatalf("key before delete outcome error = %v, want removed with the intent", err)
	}
	outcome(intent, "failed", undo)
	if restored, err := get("xfr.example."); err != nil || restored.ID != key.ID || restored.Secret != key.Secret {
		t.Fatalf("key after failed delete = %+v, %v, want restored", restored, err)
	}
	if attachments, _ := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, ""); len(attachments) != 2 {
		t.Fatalf("attachments after failed delete = %+v, want both restored", attachments)
	}

	installRejectAuditTrigger(t, conn)
	if _, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "audit.example."), tsigTestIntent("dans.tsig_key.create", 17)); !errors.Is(err, ErrAuditUnavailable) {
		t.Fatalf("CreateTSIGManagedKey(audit unavailable) error = %v, want %v", err, ErrAuditUnavailable)
	}
	if _, err := get("audit.example."); !errors.Is(err, ErrNotFound) {
		t.Errorf("key without its intent error = %v, want not stored", err)
	}
}

func TestStoreTSIGModeLockSerializesSwitchesWithChanges(t *testing.T) {
	conn, schema, dsn := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	change := NewStore(newTSIGLockPool(t, schema, dsn, "5s"))
	patient := NewStore(newTSIGLockPool(t, schema, dsn, "5s"))
	impatient := NewStore(newTSIGLockPool(t, schema, dsn, "100ms"))
	keyA, keyB := TSIGKeyLock("primary", "a."), TSIGKeyLock("primary", "b.")

	var changeDone atomic.Bool
	switched := make(chan error, 1)
	err := change.WithTSIGLocks(t.Context(), []TSIGLock{keyA}, func(*Store) error {
		if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{keyB}, func(*Store) error { return nil }); err != nil {
			t.Errorf("concurrent change on another key error = %v, want the shared mode lock granted", err)
		}
		if err := impatient.WithTSIGModeSwitchLock(t.Context(), func(*Store) error { return nil }); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Errorf("switch during a change error = %v, want %v at lock_timeout", err, ErrTSIGLockUnavailable)
		}
		go func() {
			switched <- patient.WithTSIGModeSwitchLock(t.Context(), func(*Store) error {
				if !changeDone.Load() {
					t.Error("the switch ran before the in-flight change finished")
				}
				return nil
			})
		}()
		time.Sleep(300 * time.Millisecond)
		changeDone.Store(true)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-switched; err != nil {
		t.Fatalf("waiting switch error = %v", err)
	}

	err = patient.WithTSIGModeSwitchLock(t.Context(), func(*Store) error {
		if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{keyA}, func(*Store) error {
			t.Error("a change ran during a switch")
			return nil
		}); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Errorf("change during a switch error = %v, want %v", err, ErrTSIGLockUnavailable)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{keyA}, func(*Store) error { return nil }); err != nil {
		t.Errorf("change after the switch released error = %v", err)
	}
}
