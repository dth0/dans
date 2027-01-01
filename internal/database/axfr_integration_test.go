//go:build integration

package database

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAXFRUpgrade(t *testing.T) {
	ctx := t.Context()
	conn, _, _ := newTestSchema(t)
	migrations, err := loadMigrations(embeddedMigrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `CREATE TABLE schema_migrations (version bigint PRIMARY KEY, name text, checksum text)`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:5] {
		if _, err := conn.Exec(ctx, m.sql); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, `INSERT INTO schema_migrations VALUES ($1,$2,$3)`, m.version, m.name, m.checksumHex()); err != nil {
			t.Fatal(err)
		}
	}
	operator := insertTestOperator(t, conn, "701")
	if _, _, err := NewStore(conn).SwitchTSIGMode(ctx, operator, true); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var intact bool
	if err := conn.QueryRow(ctx, `SELECT a.mode='off' AND a.epoch=0 AND t.mode='on' AND t.epoch=1
		FROM axfr_mode a CROSS JOIN tsig_mode t`).Scan(&intact); err != nil || !intact {
		t.Fatalf("mode after upgrade: %v, %v", intact, err)
	}
	group := `INSERT INTO axfr_source_groups (id, upstream, name, sources, auto_ns, created_by_identity_id, updated_by_identity_id)
		VALUES (gen_random_uuid(),'primary','test','{}',true,$1,$1)`
	if _, err := conn.Exec(ctx, group, operator.IdentityID); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, group, operator.IdentityID)
	requireSQLState(t, err, "23505")
	attach := `INSERT INTO axfr_attachments (epoch, upstream, zone_name, group_id, created_by_identity_id)
		SELECT 1, upstream, 'example.', id, created_by_identity_id FROM axfr_source_groups`
	if _, err := conn.Exec(ctx, attach); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Exec(ctx, attach)
	requireSQLState(t, err, "23505")
	_, err = conn.Exec(ctx, `DELETE FROM axfr_source_groups`)
	// PostgreSQL 18 reports ON DELETE RESTRICT separately from a generic foreign key violation.
	requireSQLState(t, err, "23503", "23001")
}

func TestAXFRQueries(t *testing.T) {
	ctx := t.Context()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	q := New(conn)
	actor := insertTestOperator(t, conn, "702").IdentityID
	const id = "10000000-0000-4000-8000-000000000001"
	for _, mode := range []string{"on", "off", "on"} {
		m, err := q.SetAXFRMode(ctx, SetAXFRModeParams{Mode: mode, ChangedByIdentityID: &actor})
		if err != nil {
			t.Fatal(err)
		}
		if m.Epoch == 1 && mode == "on" {
			g, err := q.CreateAXFRGroup(ctx, CreateAXFRGroupParams{ID: id, Upstream: "p", Name: "a_%", Sources: []string{}, AutoNS: true, CreatedByIdentityID: actor})
			if err != nil || g.Revision != 1 {
				t.Fatalf("create = %+v, %v", g, err)
			}
			if _, err := q.AttachAXFRGroup(ctx, AttachAXFRGroupParams{1, "p", "test.", id, actor}); err != nil {
				t.Fatal(err)
			}
			if err := q.OwnAXFRSource(ctx, OwnAXFRSourceParams{1, "p", "test.", "AUTO-NS", "AUTO-NS"}); err != nil {
				t.Fatal(err)
			}
			if n, err := q.DetachAXFRGroup(ctx, DetachAXFRGroupParams{1, "p", "test.", id}); err != nil || n != 1 {
				t.Fatalf("detach = %d, %v", n, err)
			}
			if z, err := q.ListAXFRZones(ctx, ListAXFRZonesParams{1, "p"}); err != nil || len(z) != 1 || z[0] != "test." {
				t.Fatalf("pending removal = %v, %v", z, err)
			}
			if _, err := q.AttachAXFRGroup(ctx, AttachAXFRGroupParams{1, "p", "test.", id, actor}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if z, err := q.ListAXFRZones(ctx, ListAXFRZonesParams{2, "p"}); err != nil || len(z) != 0 {
		t.Fatalf("stale state = %v, %v", z, err)
	}
	if n, err := q.ClearOldAXFRAttachments(ctx, 2); err != nil || n != 1 {
		t.Fatalf("cleared attachments = %d, %v", n, err)
	}
	if n, err := q.ClearOldAXFROwnership(ctx, 2); err != nil || n != 1 {
		t.Fatalf("cleared ownership = %d, %v", n, err)
	}
	if z, err := q.ListAXFRZones(ctx, ListAXFRZonesParams{1, "p"}); err != nil || len(z) != 0 {
		t.Fatalf("old rows = %v, %v", z, err)
	}
	if groups, err := q.ListAXFRGroups(ctx, ListAXFRGroupsParams{"p", "", "a_%", 1}); err != nil || len(groups) != 1 || groups[0].ID != id {
		t.Fatalf("retained groups = %v, %v", groups, err)
	}
}

func TestAXFRLocks(t *testing.T) {
	ctx := t.Context()
	conn, schema, dsn := newTestSchema(t)
	if err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `UPDATE axfr_mode SET mode='on', epoch=2`); err != nil {
		t.Fatal(err)
	}
	config := newTSIGLockPool(t, schema, dsn, "1s").Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := NewStore(pool)
	waiter := NewStore(newTSIGLockPool(t, schema, dsn, "75ms"))
	names := []string{"z.", "a.", "a."}
	locks := axfrLocks("p", names)
	if len(locks) != 3 || locks[1].key != TSIGZoneLock("p", "a.") || locks[2].key != TSIGZoneLock("p", "z.") {
		t.Fatalf("unexpected lock order: %v", locks)
	}
	blocked := func(*Store) error {
		t.Error("unexpected lock acquisition")
		return nil
	}
	if err := store.WithAXFRLocks(ctx, "p", names, 1, blocked); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale epoch = %v", err)
	}
	err = store.WithAXFRLocks(ctx, "p", names, 2, func(locked *Store) error {
		if err := waiter.WithAXFRModeLock(ctx, blocked); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Fatalf("mode wait: %v", err)
		}
		if err := waiter.WithTSIGZoneLocks(ctx, []TSIGLock{TSIGZoneLock("p", "z.")}, blocked); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Fatalf("lifetime wait: %v", err)
		}
		_, err := locked.queries.GetAXFRMode(ctx)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := waiter.WithAXFRModeLock(ctx, func(*Store) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
