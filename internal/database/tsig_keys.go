package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/ncode/dans/internal/identifier"
)

// TSIGKeyDescriptionInput is a description record for one key. PowerDNSKeyID
// holds the canonical key name (lowercase, dot-terminated, escapes decoded),
// not the escaped PowerDNS ID. It never carries secret material.
type TSIGKeyDescriptionInput struct {
	Upstream      string
	PowerDNSKeyID string
	Name          string
	Description   string
}

const (
	// TSIGKeyTargetKind is the audit target kind of a TSIG key.
	TSIGKeyTargetKind     = "tsig_key"
	maxTSIGKeyDescription = 1024
)

// ValidTSIGKeyDescription reports whether a description is 1..1024 UTF-8
// characters, matching the table constraint, without NUL, which PostgreSQL
// text cannot store.
func ValidTSIGKeyDescription(value string) bool {
	count := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && count >= 1 && count <= maxTSIGKeyDescription && !strings.ContainsRune(value, 0)
}

func validTSIGKeyRef(upstream, keyID string) bool {
	return upstream != "" && keyID != "" && keyID != "." && strings.HasSuffix(keyID, ".") && keyID == strings.ToLower(keyID)
}

func validTSIGKeyDescriptionInput(input TSIGKeyDescriptionInput) bool {
	return validTSIGKeyRef(input.Upstream, input.PowerDNSKeyID) && input.Name != "" && ValidTSIGKeyDescription(input.Description)
}

// TSIGKeyTarget is the audit target ID for a key on one upstream.
func TSIGKeyTarget(upstream, keyID string) string { return upstream + ":" + keyID }

func (s *Store) ListTSIGKeyDescriptions(ctx context.Context, actor Actor, upstream string) ([]TsigKeyDescription, error) {
	if err := requireOperator(actor); err != nil {
		return nil, err
	}
	if upstream == "" {
		return nil, ErrInvalid
	}
	rows, err := s.queries.ListTSIGKeyDescriptions(ctx, upstream)
	if err != nil {
		return nil, fmt.Errorf("list TSIG key descriptions: %w", mapStoreError(err))
	}
	return rows, nil
}

func (s *Store) GetTSIGKeyDescription(ctx context.Context, actor Actor, upstream, keyID string) (TsigKeyDescription, error) {
	if err := requireOperator(actor); err != nil {
		return TsigKeyDescription{}, err
	}
	if !validTSIGKeyRef(upstream, keyID) {
		return TsigKeyDescription{}, ErrInvalid
	}
	row, err := s.queries.GetTSIGKeyDescription(ctx, GetTSIGKeyDescriptionParams{Upstream: upstream, PowerDNSKeyID: keyID})
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("get TSIG key description: %w", mapStoreError(err))
	}
	return row, nil
}

// PutTSIGKeyDescription sets the description of a key the caller has observed
// upstream, keeping the original creator, and audits it in the same commit.
func (s *Store) PutTSIGKeyDescription(ctx context.Context, actor Actor, input TSIGKeyDescriptionInput) (TsigKeyDescription, error) {
	if err := requireOperator(actor); err != nil {
		return TsigKeyDescription{}, err
	}
	if !validTSIGKeyDescriptionInput(input) {
		return TsigKeyDescription{}, ErrInvalid
	}
	id, err := identifier.NewUUID()
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("generate TSIG key description id: %w", err)
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("begin put TSIG key description: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	row, err := q.PutTSIGKeyDescription(ctx, PutTSIGKeyDescriptionParams{
		ID: id, Upstream: input.Upstream, PowerDNSKeyID: input.PowerDNSKeyID,
		Name: input.Name, Description: input.Description, ActorIdentityID: actor.IdentityID,
	})
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("put TSIG key description: %w", mapStoreError(err))
	}
	if err := recordManagementAudit(ctx, q, actor, "dans.tsig_key_description.update", TSIGKeyTargetKind,
		TSIGKeyTarget(input.Upstream, input.PowerDNSKeyID), map[string]any{
			"name": input.Name, "created": row.ID == id,
		}); err != nil {
		return TsigKeyDescription{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TsigKeyDescription{}, fmt.Errorf("%w: commit put TSIG key description: %v", ErrAuditUnavailable, err)
	}
	return row, nil
}

// DeleteTSIGKeyDescription removes a description record and audits it in the
// same commit. Callers decide whether the key is orphaned.
func (s *Store) DeleteTSIGKeyDescription(ctx context.Context, actor Actor, upstream, keyID string) (TsigKeyDescription, error) {
	if err := requireOperator(actor); err != nil {
		return TsigKeyDescription{}, err
	}
	if !validTSIGKeyRef(upstream, keyID) {
		return TsigKeyDescription{}, ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("begin delete TSIG key description: %w", err)
	}
	defer rollback(tx)
	q := New(tx)
	row, err := q.DeleteTSIGKeyDescription(ctx, DeleteTSIGKeyDescriptionParams{Upstream: upstream, PowerDNSKeyID: keyID})
	if err != nil {
		return TsigKeyDescription{}, fmt.Errorf("delete TSIG key description: %w", mapStoreError(err))
	}
	if err := recordManagementAudit(ctx, q, actor, "dans.tsig_key_description.delete", TSIGKeyTargetKind,
		TSIGKeyTarget(upstream, keyID), map[string]any{"name": row.Name}); err != nil {
		return TsigKeyDescription{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TsigKeyDescription{}, fmt.Errorf("%w: commit delete TSIG key description: %v", ErrAuditUnavailable, err)
	}
	return row, nil
}

// RecordTSIGKeyReveal durably commits the reveal audit event. Callers must not
// read the secret unless this returns nil.
func (s *Store) RecordTSIGKeyReveal(ctx context.Context, actor Actor, upstream, keyID string) error {
	if err := requireOperator(actor); err != nil {
		return err
	}
	if !validTSIGKeyRef(upstream, keyID) {
		return ErrInvalid
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin TSIG key reveal audit: %v", ErrAuditUnavailable, err)
	}
	defer rollback(tx)
	if err := recordManagementAudit(ctx, New(tx), actor, "dans.tsig_key.reveal", TSIGKeyTargetKind,
		TSIGKeyTarget(upstream, keyID), map[string]any{}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit TSIG key reveal audit: %v", ErrAuditUnavailable, err)
	}
	return nil
}

// RecordTSIGKeyCreateOutcome records a successful creation outcome and
// replaces any description for the key's ID in the same transaction.
func (s *Store) RecordTSIGKeyCreateOutcome(ctx context.Context, actor Actor, input DNSOutcomeInput, description TSIGKeyDescriptionInput) (DNSOutcome, error) {
	if input.Result != "succeeded" || !validTSIGKeyDescriptionInput(description) || identifier.ValidateUUID(actor.IdentityID) != nil {
		return DNSOutcome{}, ErrInvalid
	}
	id, err := identifier.NewUUID()
	if err != nil {
		return DNSOutcome{}, fmt.Errorf("generate TSIG key description id: %w", err)
	}
	return s.recordDNSOutcome(ctx, input, func(q *Queries) error {
		_, err := q.ReplaceTSIGKeyDescription(ctx, ReplaceTSIGKeyDescriptionParams{
			ID: id, Upstream: description.Upstream, PowerDNSKeyID: description.PowerDNSKeyID,
			Name: description.Name, Description: description.Description, ActorIdentityID: actor.IdentityID,
		})
		if err != nil {
			return fmt.Errorf("replace TSIG key description: %w", mapStoreError(err))
		}
		return nil
	})
}

// RecordTSIGKeyDeleteOutcome records the deletion outcome and, when removed is
// true, deletes the key's description in the same transaction.
func (s *Store) RecordTSIGKeyDeleteOutcome(ctx context.Context, input DNSOutcomeInput, upstream, keyID string, removed bool) (DNSOutcome, error) {
	if !removed {
		return s.RecordDNSOutcome(ctx, input)
	}
	if input.Result != "succeeded" || !validTSIGKeyRef(upstream, keyID) {
		return DNSOutcome{}, ErrInvalid
	}
	return s.recordDNSOutcome(ctx, input, func(q *Queries) error {
		_, err := q.DeleteTSIGKeyDescription(ctx, DeleteTSIGKeyDescriptionParams{Upstream: upstream, PowerDNSKeyID: keyID})
		if err != nil && !errors.Is(mapStoreError(err), ErrNotFound) {
			return fmt.Errorf("delete TSIG key description: %w", mapStoreError(err))
		}
		return nil
	})
}
