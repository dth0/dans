package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/identifier"
)

const (
	// TSIGKeyTargetKind is the audit target kind of a TSIG key.
	TSIGKeyTargetKind = "tsig_key"
	// TSIGModeTargetKind is the audit target kind of the TSIG mode.
	TSIGModeTargetKind    = "tsig_mode"
	maxTSIGKeyDescription = 1024
	// MaxTSIGSecret is the longest Base64 TSIG secret DANS stores, in bytes.
	MaxTSIGSecret = 1024
)

// ErrCommitUncertain reports a commit whose outcome is unknown: the change may
// or may not have been stored.
var ErrCommitUncertain = errors.New("database: commit outcome unknown")

// commitTSIGChange commits tx. PostgreSQL answers a commit it refused with
// ROLLBACK, which pgx reports as ErrTxCommitRollback, so nothing was stored;
// any other failure, such as a lost connection, may have come after the
// commit took effect.
func commitTSIGChange(ctx context.Context, tx pgx.Tx, what string) error {
	err := tx.Commit(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrTxCommitRollback):
		return fmt.Errorf("%w: commit %s: %v", ErrAuditUnavailable, what, err)
	}
	return fmt.Errorf("%w: commit %s: %v", ErrCommitUncertain, what, err)
}

// ValidTSIGKeyDescription reports whether a description is 1..1024 UTF-8
// characters, matching the table constraint, without NUL, which PostgreSQL
// text cannot store.
func ValidTSIGKeyDescription(value string) bool {
	count := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && count >= 1 && count <= maxTSIGKeyDescription && !strings.ContainsRune(value, 0)
}

// validTSIGName reports whether a key or zone name is in canonical form:
// lowercase and dot-terminated, as tsigkey.Canonical produces.
func validTSIGName(name string) bool {
	return name != "" && strings.HasSuffix(name, ".") && name == strings.ToLower(name)
}

func validTSIGKeyRef(upstream, keyName string) bool {
	return upstream != "" && keyName != "." && validTSIGName(keyName)
}

func validTSIGSecret(secret string) bool { return secret != "" && len(secret) <= MaxTSIGSecret }

// TSIGKeyTarget is the audit target ID for a key on one upstream.
func TSIGKeyTarget(upstream, keyName string) string { return upstream + ":" + keyName }

// TSIGMode is the deployment-wide TSIG mode. Epoch increases each time the
// mode is turned on; managed records belong to exactly one epoch.
type TSIGMode struct {
	On        bool
	Epoch     int64
	ChangedBy *string
	ChangedAt *time.Time
}

func tsigModeFromRow(mode string, epoch int64, changedBy *string, changedAt pgtype.Timestamptz) TSIGMode {
	state := TSIGMode{On: mode == "on", Epoch: epoch, ChangedBy: changedBy}
	if changedAt.Valid {
		at := changedAt.Time
		state.ChangedAt = &at
	}
	return state
}

// GetTSIGMode reads the current mode. Callers holding the shared mode lock
// read a mode that cannot change until they release it.
func (s *Store) GetTSIGMode(ctx context.Context) (TSIGMode, error) {
	row, err := s.queries.GetTSIGMode(ctx)
	if err != nil {
		return TSIGMode{}, fmt.Errorf("get TSIG mode: %w", mapStoreError(err))
	}
	return tsigModeFromRow(row.Mode, row.Epoch, row.ChangedByIdentityID, row.ChangedAt), nil
}

// SwitchTSIGMode turns the mode on or off and audits the switch in the same
// commit. Turning it on starts a new epoch and deletes every managed record of
// earlier epochs. Switching to the current mode changes nothing and reports
// changed false. Callers hold the exclusive mode lock.
func (s *Store) SwitchTSIGMode(ctx context.Context, actor Actor, on bool) (TSIGMode, bool, error) {
	if err := requireOperator(actor); err != nil {
		return TSIGMode{}, false, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return TSIGMode{}, false, fmt.Errorf("begin TSIG mode switch: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	current, err := q.LockTSIGMode(ctx)
	if err != nil {
		return TSIGMode{}, false, fmt.Errorf("lock TSIG mode: %w", mapStoreError(err))
	}
	if (current.Mode == "on") == on {
		return tsigModeFromRow(current.Mode, current.Epoch, current.ChangedByIdentityID, current.ChangedAt), false, nil
	}
	mode, action := "off", "dans.tsig_mode.disable"
	if on {
		mode, action = "on", "dans.tsig_mode.enable"
	}
	identityID := actor.IdentityID
	row, err := q.SetTSIGMode(ctx, SetTSIGModeParams{Mode: mode, ActorIdentityID: &identityID})
	if err != nil {
		return TSIGMode{}, false, fmt.Errorf("set TSIG mode: %w", mapStoreError(err))
	}
	details := map[string]any{"mode": mode, "epoch": row.Epoch}
	if on {
		cleared, err := q.DeleteTSIGManagedKeysBeforeEpoch(ctx, row.Epoch)
		if err != nil {
			return TSIGMode{}, false, fmt.Errorf("clear earlier TSIG epochs: %w", mapStoreError(err))
		}
		details["cleared_keys"] = cleared
	}
	if err := recordManagementAudit(ctx, q, actor, action, TSIGModeTargetKind, "tsig_mode", details); err != nil {
		return TSIGMode{}, false, err
	}
	if err := commitTSIGChange(ctx, tx, "TSIG mode switch"); err != nil {
		return TSIGMode{}, false, err
	}
	return tsigModeFromRow(row.Mode, row.Epoch, row.ChangedByIdentityID, row.ChangedAt), true, nil
}

// TSIGManagedKeyInput is a new managed key. Name is the canonical key name.
type TSIGManagedKeyInput struct {
	Epoch       int64
	Upstream    string
	Name        string
	Algorithm   string
	Secret      string
	Description string
}

func validTSIGManagedKeyInput(input TSIGManagedKeyInput) bool {
	return input.Epoch > 0 && validTSIGKeyRef(input.Upstream, input.Name) && api.TSIGKeyAlgorithm(input.Algorithm).Valid() &&
		validTSIGSecret(input.Secret) && ValidTSIGKeyDescription(input.Description)
}

func (s *Store) ListTSIGManagedKeys(ctx context.Context, actor Actor, upstream string, epoch int64) ([]TsigManagedKey, error) {
	if err := requireOperator(actor); err != nil {
		return nil, err
	}
	if upstream == "" || epoch <= 0 {
		return nil, ErrInvalid
	}
	rows, err := s.queries.ListTSIGManagedKeys(ctx, ListTSIGManagedKeysParams{Epoch: epoch, Upstream: upstream})
	if err != nil {
		return nil, fmt.Errorf("list managed TSIG keys: %w", mapStoreError(err))
	}
	return rows, nil
}

func (s *Store) GetTSIGManagedKey(ctx context.Context, actor Actor, upstream string, epoch int64, name string) (TsigManagedKey, error) {
	if err := requireOperator(actor); err != nil {
		return TsigManagedKey{}, err
	}
	if !validTSIGKeyRef(upstream, name) || epoch <= 0 {
		return TsigManagedKey{}, ErrInvalid
	}
	row, err := s.queries.GetTSIGManagedKey(ctx, GetTSIGManagedKeyParams{Epoch: epoch, Upstream: upstream, Name: name})
	if err != nil {
		return TsigManagedKey{}, fmt.Errorf("get managed TSIG key: %w", mapStoreError(err))
	}
	return row, nil
}

// ListTSIGManagedAttachments lists the epoch's attachments, of one zone when
// zoneName is not empty, ordered by zone and key name.
func (s *Store) ListTSIGManagedAttachments(ctx context.Context, actor Actor, upstream string, epoch int64, zoneName string) ([]ListTSIGManagedAttachmentsRow, error) {
	if err := requireOperator(actor); err != nil {
		return nil, err
	}
	if upstream == "" || epoch <= 0 || zoneName != "" && !validTSIGName(zoneName) {
		return nil, ErrInvalid
	}
	params := ListTSIGManagedAttachmentsParams{Epoch: epoch, Upstream: upstream}
	if zoneName != "" {
		params.ZoneName = &zoneName
	}
	rows, err := s.queries.ListTSIGManagedAttachments(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list managed TSIG attachments: %w", mapStoreError(err))
	}
	return rows, nil
}

// TSIGUndo reverts the record change committed with an audit intent. It is
// applied only when the upstream request definitely failed.
type TSIGUndo struct {
	apply func(context.Context, *Queries) error
}

// recordTSIGChange commits a record change together with its audit intent, so
// the database holds the intended state before PowerDNS is contacted.
func (s *Store) recordTSIGChange(ctx context.Context, actor Actor, intentInput DNSIntentInput, change func(*Queries) (*TSIGUndo, error)) (DNSIntent, *TSIGUndo, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return DNSIntent{}, nil, fmt.Errorf("%w: begin TSIG change: %v", ErrAuditUnavailable, err)
	}
	defer rollback(tx)
	q := New(tx)
	undo, err := change(q)
	if err != nil {
		return DNSIntent{}, nil, err
	}
	intent, err := createDNSIntentWithQueries(ctx, q, actor, intentInput)
	if err != nil {
		return DNSIntent{}, nil, err
	}
	if err := commitTSIGChange(ctx, tx, "TSIG change"); err != nil {
		return DNSIntent{}, nil, err
	}
	return intent, undo, nil
}

// CreateTSIGManagedKey stores a new managed key with the intent to push it.
func (s *Store) CreateTSIGManagedKey(ctx context.Context, actor Actor, input TSIGManagedKeyInput, intentInput DNSIntentInput) (TsigManagedKey, DNSIntent, *TSIGUndo, error) {
	if err := requireOperator(actor); err != nil {
		return TsigManagedKey{}, DNSIntent{}, nil, err
	}
	if !validTSIGManagedKeyInput(input) {
		return TsigManagedKey{}, DNSIntent{}, nil, ErrInvalid
	}
	id, err := identifier.NewUUID()
	if err != nil {
		return TsigManagedKey{}, DNSIntent{}, nil, fmt.Errorf("generate managed TSIG key id: %w", err)
	}
	var key TsigManagedKey
	intent, undo, err := s.recordTSIGChange(ctx, actor, intentInput, func(q *Queries) (*TSIGUndo, error) {
		var err error
		key, err = q.InsertTSIGManagedKey(ctx, InsertTSIGManagedKeyParams{
			ID: id, Epoch: input.Epoch, Upstream: input.Upstream, Name: input.Name, Algorithm: input.Algorithm,
			Secret: input.Secret, Description: input.Description,
			CreatedByIdentityID: actor.IdentityID, UpdatedByIdentityID: actor.IdentityID,
		})
		if err != nil {
			return nil, fmt.Errorf("insert managed TSIG key: %w", mapStoreError(err))
		}
		return &TSIGUndo{apply: func(ctx context.Context, q *Queries) error {
			return ignoreNotFound(q.DeleteTSIGManagedKey(ctx, id))
		}}, nil
	})
	return key, intent, undo, err
}

// RotateTSIGManagedKey stores a new secret with the intent to push it.
func (s *Store) RotateTSIGManagedKey(ctx context.Context, actor Actor, previous TsigManagedKey, secret string, intentInput DNSIntentInput) (TsigManagedKey, DNSIntent, *TSIGUndo, error) {
	if err := requireOperator(actor); err != nil {
		return TsigManagedKey{}, DNSIntent{}, nil, err
	}
	if identifier.ValidateUUID(previous.ID) != nil || !validTSIGSecret(secret) {
		return TsigManagedKey{}, DNSIntent{}, nil, ErrInvalid
	}
	var key TsigManagedKey
	intent, undo, err := s.recordTSIGChange(ctx, actor, intentInput, func(q *Queries) (*TSIGUndo, error) {
		var err error
		key, err = q.UpdateTSIGManagedKeySecret(ctx, UpdateTSIGManagedKeySecretParams{ID: previous.ID, Secret: secret, ActorIdentityID: actor.IdentityID})
		if err != nil {
			return nil, fmt.Errorf("rotate managed TSIG key: %w", mapStoreError(err))
		}
		return &TSIGUndo{apply: func(ctx context.Context, q *Queries) error {
			return ignoreNotFound(q.UpdateTSIGManagedKeySecret(ctx, UpdateTSIGManagedKeySecretParams{
				ID: previous.ID, Secret: previous.Secret, ActorIdentityID: previous.UpdatedByIdentityID, UpdatedAt: previous.UpdatedAt,
			}))
		}}, nil
	})
	return key, intent, undo, err
}

// DescribeTSIGManagedKey changes a managed key's description and audits it in
// the same commit. No upstream request is involved.
func (s *Store) DescribeTSIGManagedKey(ctx context.Context, actor Actor, key TsigManagedKey, description string) (TsigManagedKey, error) {
	if err := requireOperator(actor); err != nil {
		return TsigManagedKey{}, err
	}
	if identifier.ValidateUUID(key.ID) != nil || !ValidTSIGKeyDescription(description) {
		return TsigManagedKey{}, ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return TsigManagedKey{}, fmt.Errorf("begin describe managed TSIG key: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	updated, err := q.UpdateTSIGManagedKeyDescription(ctx, UpdateTSIGManagedKeyDescriptionParams{ID: key.ID, Description: description, ActorIdentityID: actor.IdentityID})
	if err != nil {
		return TsigManagedKey{}, fmt.Errorf("describe managed TSIG key: %w", mapStoreError(err))
	}
	if err := recordManagementAudit(ctx, q, actor, "dans.tsig_key_description.update", TSIGKeyTargetKind,
		TSIGKeyTarget(updated.Upstream, updated.Name), map[string]any{"name": updated.Name}); err != nil {
		return TsigManagedKey{}, err
	}
	if err := commitTSIGChange(ctx, tx, "describe managed TSIG key"); err != nil {
		return TsigManagedKey{}, err
	}
	return updated, nil
}

// DeleteTSIGManagedKey removes a managed key and its remaining attachments
// with the intent to delete it upstream.
func (s *Store) DeleteTSIGManagedKey(ctx context.Context, actor Actor, key TsigManagedKey, intentInput DNSIntentInput) (DNSIntent, *TSIGUndo, error) {
	if err := requireOperator(actor); err != nil {
		return DNSIntent{}, nil, err
	}
	if identifier.ValidateUUID(key.ID) != nil {
		return DNSIntent{}, nil, ErrInvalid
	}
	return s.recordTSIGChange(ctx, actor, intentInput, func(q *Queries) (*TSIGUndo, error) {
		attachments, err := q.ListTSIGManagedAttachments(ctx, ListTSIGManagedAttachmentsParams{Epoch: key.Epoch, Upstream: key.Upstream})
		if err != nil {
			return nil, fmt.Errorf("list managed TSIG attachments: %w", mapStoreError(err))
		}
		deleted, err := q.DeleteTSIGManagedKey(ctx, key.ID)
		if err != nil {
			return nil, fmt.Errorf("delete managed TSIG key: %w", mapStoreError(err))
		}
		return &TSIGUndo{apply: func(ctx context.Context, q *Queries) error {
			if _, err := q.InsertTSIGManagedKey(ctx, InsertTSIGManagedKeyParams{
				ID: deleted.ID, Epoch: deleted.Epoch, Upstream: deleted.Upstream, Name: deleted.Name,
				Algorithm: deleted.Algorithm, Secret: deleted.Secret, Description: deleted.Description,
				CreatedByIdentityID: deleted.CreatedByIdentityID, CreatedAt: deleted.CreatedAt,
				UpdatedByIdentityID: deleted.UpdatedByIdentityID, UpdatedAt: deleted.UpdatedAt,
			}); err != nil {
				return fmt.Errorf("restore managed TSIG key: %w", mapStoreError(err))
			}
			for _, attachment := range attachments {
				if attachment.KeyID != deleted.ID {
					continue
				}
				if _, err := q.InsertTSIGManagedAttachment(ctx, InsertTSIGManagedAttachmentParams{
					Epoch: attachment.Epoch, Upstream: attachment.Upstream, ZoneName: attachment.ZoneName, KeyID: attachment.KeyID,
					CreatedByIdentityID: attachment.CreatedByIdentityID, CreatedAt: attachment.CreatedAt,
				}); err != nil {
					return fmt.Errorf("restore managed TSIG attachment: %w", mapStoreError(err))
				}
			}
			return nil
		}}, nil
	})
}

// AttachTSIGManagedKey records an attachment with the intent to write the
// zone's metadata. An attachment already recorded is kept and not undone.
func (s *Store) AttachTSIGManagedKey(ctx context.Context, actor Actor, key TsigManagedKey, zoneName string, intentInput DNSIntentInput) (DNSIntent, *TSIGUndo, error) {
	if err := requireOperator(actor); err != nil {
		return DNSIntent{}, nil, err
	}
	if identifier.ValidateUUID(key.ID) != nil || !validTSIGName(zoneName) {
		return DNSIntent{}, nil, ErrInvalid
	}
	return s.recordTSIGChange(ctx, actor, intentInput, func(q *Queries) (*TSIGUndo, error) {
		inserted, err := q.InsertTSIGManagedAttachment(ctx, InsertTSIGManagedAttachmentParams{
			Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID, CreatedByIdentityID: actor.IdentityID,
		})
		if err != nil {
			return nil, fmt.Errorf("record managed TSIG attachment: %w", mapStoreError(err))
		}
		if inserted == 0 {
			return nil, nil
		}
		return &TSIGUndo{apply: func(ctx context.Context, q *Queries) error {
			return ignoreNotFound(q.DeleteTSIGManagedAttachment(ctx, DeleteTSIGManagedAttachmentParams{
				Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID,
			}))
		}}, nil
	})
}

// DetachTSIGManagedKey removes a recorded attachment, if any, with the intent
// to write the zone's metadata.
func (s *Store) DetachTSIGManagedKey(ctx context.Context, actor Actor, key TsigManagedKey, zoneName string, intentInput DNSIntentInput) (DNSIntent, *TSIGUndo, error) {
	if err := requireOperator(actor); err != nil {
		return DNSIntent{}, nil, err
	}
	if identifier.ValidateUUID(key.ID) != nil || !validTSIGName(zoneName) {
		return DNSIntent{}, nil, ErrInvalid
	}
	return s.recordTSIGChange(ctx, actor, intentInput, func(q *Queries) (*TSIGUndo, error) {
		removed, err := q.DeleteTSIGManagedAttachment(ctx, DeleteTSIGManagedAttachmentParams{
			Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID,
		})
		if errors.Is(mapStoreError(err), ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("remove managed TSIG attachment: %w", mapStoreError(err))
		}
		return &TSIGUndo{apply: func(ctx context.Context, q *Queries) error {
			_, err := q.InsertTSIGManagedAttachment(ctx, InsertTSIGManagedAttachmentParams{
				Epoch: removed.Epoch, Upstream: removed.Upstream, ZoneName: removed.ZoneName, KeyID: removed.KeyID,
				CreatedByIdentityID: removed.CreatedByIdentityID, CreatedAt: removed.CreatedAt,
			})
			if err != nil {
				return fmt.Errorf("restore managed TSIG attachment: %w", mapStoreError(err))
			}
			return nil
		}}, nil
	})
}

// RecordTSIGManagedAttachment records an attachment PowerDNS already lists,
// without an upstream request, and audits it in the same commit.
func (s *Store) RecordTSIGManagedAttachment(ctx context.Context, actor Actor, key TsigManagedKey, zoneName string) error {
	if err := requireOperator(actor); err != nil {
		return err
	}
	if identifier.ValidateUUID(key.ID) != nil || !validTSIGName(zoneName) {
		return ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin record managed TSIG attachment: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	inserted, err := q.InsertTSIGManagedAttachment(ctx, InsertTSIGManagedAttachmentParams{
		Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID, CreatedByIdentityID: actor.IdentityID,
	})
	if err != nil {
		return fmt.Errorf("record managed TSIG attachment: %w", mapStoreError(err))
	}
	if inserted == 0 {
		return nil
	}
	if err := recordManagementAudit(ctx, q, actor, "dans.zone_transfer_key.record", "powerdns_zone", key.Upstream+":"+zoneName,
		map[string]any{"tsig_key_id": key.Name}); err != nil {
		return err
	}
	if err := commitTSIGChange(ctx, tx, "record managed TSIG attachment"); err != nil {
		return err
	}
	return nil
}

// ForgetTSIGManagedAttachment removes a recorded attachment that PowerDNS no
// longer lists, without an upstream request, and audits it in the same commit.
func (s *Store) ForgetTSIGManagedAttachment(ctx context.Context, actor Actor, key TsigManagedKey, zoneName string) error {
	if err := requireOperator(actor); err != nil {
		return err
	}
	if identifier.ValidateUUID(key.ID) != nil || !validTSIGName(zoneName) {
		return ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin forget managed TSIG attachment: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	_, err = q.DeleteTSIGManagedAttachment(ctx, DeleteTSIGManagedAttachmentParams{
		Epoch: key.Epoch, Upstream: key.Upstream, ZoneName: zoneName, KeyID: key.ID,
	})
	if errors.Is(mapStoreError(err), ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("forget managed TSIG attachment: %w", mapStoreError(err))
	}
	if err := recordManagementAudit(ctx, q, actor, "dans.zone_transfer_key.forget", "powerdns_zone", key.Upstream+":"+zoneName,
		map[string]any{"tsig_key_id": key.Name}); err != nil {
		return err
	}
	if err := commitTSIGChange(ctx, tx, "forget managed TSIG attachment"); err != nil {
		return err
	}
	return nil
}

// RecordTSIGChangeOutcome records the outcome of a TSIG change's intent and,
// when the upstream request definitely failed, applies undo in the same
// commit. An unknown outcome keeps the recorded change.
func (s *Store) RecordTSIGChangeOutcome(ctx context.Context, input DNSOutcomeInput, undo *TSIGUndo) (DNSOutcome, error) {
	if input.Result != "failed" || undo == nil || undo.apply == nil {
		return s.recordDNSOutcome(ctx, input, nil)
	}
	return s.recordDNSOutcome(ctx, input, func(q *Queries) error { return undo.apply(ctx, q) })
}

// RecordTSIGKeyReveal durably commits the reveal audit event of a managed key
// in epoch, and returns ErrNotFound without an event when there is no such
// key. Callers must not return the secret unless this returns nil.
func (s *Store) RecordTSIGKeyReveal(ctx context.Context, actor Actor, upstream string, epoch int64, keyName string) error {
	if err := requireOperator(actor); err != nil {
		return err
	}
	if !validTSIGKeyRef(upstream, keyName) {
		return ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin TSIG key reveal audit: %v", ErrAuditUnavailable, err)
	}
	defer rollback(tx)
	queries := New(tx)
	exists, err := queries.TSIGManagedKeyExists(ctx, TSIGManagedKeyExistsParams{Epoch: epoch, Upstream: upstream, Name: keyName})
	if err != nil {
		return fmt.Errorf("%w: read TSIG key for reveal audit: %v", ErrAuditUnavailable, err)
	}
	if !exists {
		return ErrNotFound
	}
	if err := recordManagementAudit(ctx, queries, actor, "dans.tsig_key.reveal", TSIGKeyTargetKind,
		TSIGKeyTarget(upstream, keyName), map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit TSIG key reveal audit: %v", ErrAuditUnavailable, err)
	}
	return nil
}

// TSIGWriteRejection describes a PowerDNS-compatible TSIG write refused while
// the mode is on. Details must not contain secrets or request bodies.
type TSIGWriteRejection struct {
	Operation  string
	AXFRSource bool
	TargetKind string
	TargetID   string
}

// RecordTSIGWriteRejection audits a refused PowerDNS-compatible TSIG write.
func (s *Store) RecordTSIGWriteRejection(ctx context.Context, actor Actor, rejection TSIGWriteRejection) error {
	if err := requireActor(actor); err != nil {
		return err
	}
	if rejection.Operation == "" || rejection.TargetKind == "" || rejection.TargetID == "" || len(rejection.TargetID) > MaxAuditTargetBytes {
		return ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin TSIG write rejection audit: %v", ErrAuditUnavailable, err)
	}
	defer rollback(tx)
	action := "dans.powerdns_tsig_write.rejected"
	if rejection.AXFRSource {
		action = "dans.powerdns_axfr_write.rejected"
	}
	if err := recordManagementAudit(ctx, New(tx), actor, action, rejection.TargetKind,
		rejection.TargetID, map[string]any{"operation": rejection.Operation}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit TSIG write rejection audit: %v", ErrAuditUnavailable, err)
	}
	return nil
}

func ignoreNotFound[T any](_ T, err error) error {
	if err == nil || errors.Is(mapStoreError(err), ErrNotFound) {
		return nil
	}
	return mapStoreError(err)
}
