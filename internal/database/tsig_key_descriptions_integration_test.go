//go:build integration

package database

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTSIGKeyDescriptionQueries(t *testing.T) {
	t.Parallel()

	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	const (
		alice = "10000000-0000-4000-8000-000000000101"
		bob   = "10000000-0000-4000-8000-000000000102"
	)
	insertIdentity(t, conn, alice, "alice")
	insertIdentity(t, conn, bob, "bob")
	q := New(conn)

	created, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000001", Upstream: "primary", PowerDNSKeyID: "xfr.example.",
		Name: "xfr.example", Description: "secondary at site A", ActorIdentityID: alice,
	})
	if err != nil {
		t.Fatalf("PutTSIGKeyDescription(create) error = %v", err)
	}
	if created.CreatedByIdentityID != alice || created.UpdatedByIdentityID != alice || !created.UpdatedAt.Time.Equal(created.CreatedAt.Time) {
		t.Fatalf("created attribution = %+v", created)
	}

	updated, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000002", Upstream: "primary", PowerDNSKeyID: "xfr.example.",
		Name: "xfr.example", Description: "secondary at site B", ActorIdentityID: bob,
	})
	if err != nil {
		t.Fatalf("PutTSIGKeyDescription(update) error = %v", err)
	}
	if updated.ID != created.ID || updated.CreatedByIdentityID != alice || updated.UpdatedByIdentityID != bob ||
		updated.Description != "secondary at site B" || !updated.CreatedAt.Time.Equal(created.CreatedAt.Time) || updated.UpdatedAt.Time.Before(created.UpdatedAt.Time) {
		t.Fatalf("updated description = %+v, want original creator kept and bob as updater", updated)
	}

	replaced, err := q.ReplaceTSIGKeyDescription(t.Context(), ReplaceTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000003", Upstream: "primary", PowerDNSKeyID: "xfr.example.",
		Name: "xfr.example", Description: "recreated key", ActorIdentityID: bob,
	})
	if err != nil {
		t.Fatalf("ReplaceTSIGKeyDescription() error = %v", err)
	}
	if replaced.ID != "40000000-0000-4000-8000-000000000003" || replaced.CreatedByIdentityID != bob ||
		replaced.UpdatedByIdentityID != bob || replaced.Description != "recreated key" || replaced.CreatedAt.Time.Before(updated.UpdatedAt.Time) {
		t.Fatalf("replaced orphan = %+v, want a new description lifetime", replaced)
	}

	if _, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000004", Upstream: "secondary", PowerDNSKeyID: "xfr.example.",
		Name: "xfr.example", Description: "other upstream", ActorIdentityID: alice,
	}); err != nil {
		t.Fatalf("PutTSIGKeyDescription(other upstream) error = %v", err)
	}
	if _, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000005", Upstream: "primary", PowerDNSKeyID: "a.example.",
		Name: "a.example", Description: "first", ActorIdentityID: alice,
	}); err != nil {
		t.Fatalf("PutTSIGKeyDescription(second key) error = %v", err)
	}
	listed, err := q.ListTSIGKeyDescriptions(t.Context(), "primary")
	if err != nil {
		t.Fatalf("ListTSIGKeyDescriptions() error = %v", err)
	}
	if len(listed) != 2 || listed[0].PowerDNSKeyID != "a.example." || listed[1].PowerDNSKeyID != "xfr.example." {
		t.Fatalf("ListTSIGKeyDescriptions(primary) = %+v, want two rows in key ID order", listed)
	}

	deleted, err := q.DeleteTSIGKeyDescription(t.Context(), DeleteTSIGKeyDescriptionParams{Upstream: "primary", PowerDNSKeyID: "xfr.example."})
	if err != nil || deleted.ID != replaced.ID {
		t.Fatalf("DeleteTSIGKeyDescription() = %+v, %v", deleted, err)
	}
	if _, err := q.GetTSIGKeyDescription(t.Context(), GetTSIGKeyDescriptionParams{Upstream: "primary", PowerDNSKeyID: "xfr.example."}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetTSIGKeyDescription(deleted) error = %v, want no rows", err)
	}
	if _, err := q.DeleteTSIGKeyDescription(t.Context(), DeleteTSIGKeyDescriptionParams{Upstream: "primary", PowerDNSKeyID: "xfr.example."}); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("DeleteTSIGKeyDescription(missing) error = %v, want no rows", err)
	}
	if other, err := q.GetTSIGKeyDescription(t.Context(), GetTSIGKeyDescriptionParams{Upstream: "secondary", PowerDNSKeyID: "xfr.example."}); err != nil || other.Description != "other upstream" {
		t.Fatalf("GetTSIGKeyDescription(other upstream) = %+v, %v", other, err)
	}
}

func TestTSIGKeyDescriptionConstraints(t *testing.T) {
	t.Parallel()

	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	const alice = "10000000-0000-4000-8000-000000000201"
	insertIdentity(t, conn, alice, "alice")
	q := New(conn)

	tests := []struct {
		name, keyID, description, actor, state string
	}{
		{name: "empty description", keyID: "k.", description: "", actor: alice, state: "23514"},
		{name: "1025-character description", keyID: "k.", description: strings.Repeat("é", 1025), actor: alice, state: "23514"},
		{name: "uppercase key ID", keyID: "Mixed.Case.", description: "d", actor: alice, state: "23514"},
		{name: "key ID without trailing dot", keyID: "k", description: "d", actor: alice, state: "23514"},
		{name: "root key ID", keyID: ".", description: "d", actor: alice, state: "23514"},
		{name: "unknown identity", keyID: "k.", description: "d", actor: "10000000-0000-4000-8000-000000000299", state: "23503"},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
				ID: "40000000-0000-4000-8000-00000000030" + string(rune('0'+i)), Upstream: "primary",
				PowerDNSKeyID: tt.keyID, Name: "k", Description: tt.description, ActorIdentityID: tt.actor,
			})
			requireSQLState(t, err, tt.state)
		})
	}

	if _, err := q.PutTSIGKeyDescription(t.Context(), PutTSIGKeyDescriptionParams{
		ID: "40000000-0000-4000-8000-000000000399", Upstream: "primary", PowerDNSKeyID: "k.",
		Name: "k", Description: strings.Repeat("é", 1024), ActorIdentityID: alice,
	}); err != nil {
		t.Fatalf("PutTSIGKeyDescription(1024 characters) error = %v", err)
	}
}
