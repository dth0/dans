//go:build integration

package database

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStoreZoneLifetimeForgetsTransferKeys(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "621")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 1))
	if err != nil {
		t.Fatal(err)
	}
	group, err := New(conn).CreateAXFRGroup(t.Context(), CreateAXFRGroupParams{ID: key.ID, Upstream: "primary", Name: "group", Sources: []string{}, AutoNS: true, CreatedByIdentityID: operator.IdentityID})
	if err != nil {
		t.Fatal(err)
	}
	attach := func(zone string) {
		if _, err := New(conn).AttachAXFRGroup(t.Context(), AttachAXFRGroupParams{1, "primary", zone, group.ID, operator.IdentityID}); err != nil {
			t.Fatal(err)
		}
		if err := New(conn).OwnAXFRSource(t.Context(), OwnAXFRSourceParams{1, "primary", zone, "AUTO-NS", "AUTO-NS"}); err != nil {
			t.Fatal(err)
		}
		t.Helper()
		if err := store.RecordTSIGManagedAttachment(t.Context(), operator, key, zone); err != nil {
			t.Fatalf("RecordTSIGManagedAttachment(%s) error = %v", zone, err)
		}
	}
	attached := func() string {
		t.Helper()
		rows, err := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "")
		if err != nil {
			t.Fatal(err)
		}
		var zones []string
		for _, row := range rows {
			zones = append(zones, row.ZoneName)
		}
		sources, err := New(conn).ListAXFRZones(t.Context(), ListAXFRZonesParams{1, "primary"})
		if err != nil || !slices.Equal(sources, zones) {
			t.Fatalf("AXFR zones = %v, %v; TSIG zones = %v", sources, err, zones)
		}
		return strings.Join(zones, ",")
	}
	forgotten := func(zone string) string {
		t.Helper()
		var reasons []string
		rows, err := conn.Query(t.Context(), `
			SELECT details->>'reason' || ':' || (details->>'attachment_count')
			FROM audit_events
			WHERE action = 'dans.zone_transfer_key.forget' AND target_kind = 'powerdns_zone' AND target_id = $1
			ORDER BY occurred_at, id`, "primary:"+zone)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var reason string
			if err := rows.Scan(&reason); err != nil {
				t.Fatal(err)
			}
			reasons = append(reasons, reason)
		}
		return strings.Join(reasons, ",")
	}
	deletion := func(digest byte) ZoneDeletionByUpstreamInput {
		return ZoneDeletionByUpstreamInput{
			Upstream: "primary", RequestDigest: bytes.Repeat([]byte{digest}, 32), Deadline: time.Now().Add(time.Minute),
		}
	}
	attach("kept.lifetime.test.")

	// A zone DANS deletes takes its attachments with it.
	bound, err := store.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "bound.lifetime.test.", ZoneName: "bound.lifetime.test.",
	})
	if err != nil {
		t.Fatal(err)
	}
	attach("bound.lifetime.test.")
	plan, err := store.PrepareZoneDeletion(t.Context(), operator, ZoneDeletionInput{
		BindingID: bound.ID, RequestDigest: bytes.Repeat([]byte{0x21}, 32), Deadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("PrepareZoneDeletion() error = %v", err)
	}
	if got := attached(); got != "kept.lifetime.test." {
		t.Errorf("attachments after the bound deletion = %q", got)
	}
	if got := forgotten("bound.lifetime.test."); got != "zone_deleted:1" {
		t.Errorf("bound deletion forget audits = %q", got)
	}

	// A retry deletes the zone again, so an attachment recorded while the
	// zone outlived the failed attempt goes too.
	code := 500
	if _, err := store.RecordZoneDeletionOutcome(t.Context(), plan, ZoneDeletionOutcomeInput{
		Result: ZoneDeletionFailed, ResponseClass: "server_error", ResponseCode: &code,
	}); err != nil {
		t.Fatal(err)
	}
	attach("bound.lifetime.test.")
	retry, err := store.PrepareZoneDeletionRetry(t.Context(), operator, ZoneDeletionInput{
		BindingID: bound.ID, RequestDigest: bytes.Repeat([]byte{0x22}, 32), Deadline: time.Now().Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("PrepareZoneDeletionRetry() error = %v", err)
	}
	if got := attached(); got != "kept.lifetime.test." {
		t.Errorf("attachments after the retry = %q", got)
	}

	// Rebinding adopts the zone that survived, keeping what it carries now.
	if _, err := store.RecordZoneDeletionOutcome(t.Context(), retry, ZoneDeletionOutcomeInput{
		Result: ZoneDeletionFailed, ResponseClass: "server_error", ResponseCode: &code,
	}); err != nil {
		t.Fatal(err)
	}
	attach("bound.lifetime.test.")
	if _, err := store.RebindZoneBinding(t.Context(), operator, bound.ID, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "bound.lifetime.test.", ZoneName: "bound.lifetime.test.",
	}); err != nil {
		t.Fatalf("RebindZoneBinding() error = %v", err)
	}
	if got := attached(); got != "bound.lifetime.test.,kept.lifetime.test." {
		t.Errorf("attachments after the rebind = %q", got)
	}
	if got := forgotten("bound.lifetime.test."); got != "zone_deleted:1,zone_deleted:1" {
		t.Errorf("bound zone forget audits = %q", got)
	}

	// An unbound zone, named by an ID in another spelling, loses its
	// attachments too.
	attach("unbound.lifetime.test.")
	input := deletion(0x23)
	input.PowerDNSZoneID = "Unbound.Lifetime.Test."
	if _, err := store.PrepareZoneDeletionByUpstreamZoneID(t.Context(), operator, input); err != nil {
		t.Fatalf("PrepareZoneDeletionByUpstreamZoneID(unbound) error = %v", err)
	}
	if got := attached(); got != "bound.lifetime.test.,kept.lifetime.test." {
		t.Errorf("attachments after the unbound deletion = %q", got)
	}
	if got := forgotten("unbound.lifetime.test."); got != "zone_deleted:1" {
		t.Errorf("unbound deletion forget audits = %q", got)
	}

	// A zone deleted outside DANS leaves attachments behind; a zone DANS
	// creates under that name starts without them.
	attach("recreated.lifetime.test.")
	if _, err := store.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "recreated.lifetime.test.", ZoneName: "Recreated.Lifetime.Test.",
	}); err != nil {
		t.Fatal(err)
	}
	if got := attached(); got != "bound.lifetime.test.,kept.lifetime.test." {
		t.Errorf("attachments after the recreation = %q", got)
	}
	if got := forgotten("recreated.lifetime.test."); got != "zone_created:1" {
		t.Errorf("recreation forget audits = %q", got)
	}

	// A zone deleted outside DANS after DANS created it keeps an active
	// binding. Adopting the zone keeps what it records; creating it again
	// through DANS clears that.
	attach("recreated.lifetime.test.")
	recreated := ZoneBindingInput{Upstream: "primary", PowerDNSZoneID: "recreated.lifetime.test.", ZoneName: "recreated.lifetime.test."}
	if _, err := store.EnsureZoneBinding(t.Context(), operator, recreated); err != nil {
		t.Fatal(err)
	}
	if got := attached(); got != "bound.lifetime.test.,kept.lifetime.test.,recreated.lifetime.test." {
		t.Errorf("attachments after adopting the bound zone = %q", got)
	}
	if _, err := store.BindCreatedZone(t.Context(), operator, recreated); err != nil {
		t.Fatal(err)
	}
	if got := attached(); got != "bound.lifetime.test.,kept.lifetime.test." {
		t.Errorf("attachments after creating the bound zone again = %q", got)
	}

	// Ensuring a binding that exists already, or deleting a zone without
	// attachments, records no forget events.
	if _, err := store.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "recreated.lifetime.test.", ZoneName: "recreated.lifetime.test.",
	}); err != nil {
		t.Fatal(err)
	}
	input = deletion(0x24)
	input.PowerDNSZoneID = "empty.lifetime.test."
	if _, err := store.PrepareZoneDeletionByUpstreamZoneID(t.Context(), operator, input); err != nil {
		t.Fatal(err)
	}
	if got := forgotten("recreated.lifetime.test.") + "|" + forgotten("empty.lifetime.test."); got != "zone_created:1,zone_created:1|" {
		t.Errorf("forget audits = %q", got)
	}
}

func TestStoreZoneDeletionWaitsForTransferKeyChanges(t *testing.T) {
	t.Parallel()
	conn, schema, dsn := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(newTSIGLockPool(t, schema, dsn, "100ms"))
	operator := insertTestOperator(t, conn, "622")
	binding, err := store.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "locked.lifetime.test.", ZoneName: "locked.lifetime.test.",
	})
	if err != nil {
		t.Fatal(err)
	}
	holder := NewStore(newTSIGLockPool(t, schema, dsn, "5s"))
	err = holder.WithTSIGLocks(t.Context(), []TSIGLock{TSIGZoneLock("primary", "locked.lifetime.test.")}, func(*Store) error {
		_, err := store.PrepareZoneDeletion(t.Context(), operator, ZoneDeletionInput{
			BindingID: binding.ID, RequestDigest: bytes.Repeat([]byte{0x25}, 32), Deadline: time.Now().Add(time.Minute),
		})
		if err == nil || !strings.Contains(err.Error(), "lock zone transfer keys") {
			t.Errorf("PrepareZoneDeletion() during a transfer-key change error = %v, want a lock timeout", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if active, err := store.GetZoneBinding(t.Context(), operator, binding.ID); err != nil || active.RetiredAt.Valid {
		t.Fatalf("binding after the timed-out deletion = %+v, %v, want still active", active, err)
	}
	if _, err := store.PrepareZoneDeletion(t.Context(), operator, ZoneDeletionInput{
		BindingID: binding.ID, RequestDigest: bytes.Repeat([]byte{0x26}, 32), Deadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatalf("PrepareZoneDeletion() after the change error = %v", err)
	}
}

// Zone locks hold one zone's transfer-key changes without the mode lock, and
// the zone binding takes the same lock again on the holding session.
func TestStoreZoneLocksHoldOnlyTheZone(t *testing.T) {
	t.Parallel()
	conn, schema, dsn := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(newTSIGLockPool(t, schema, dsn, "5s"))
	impatient := NewStore(newTSIGLockPool(t, schema, dsn, "100ms"))
	operator := insertTestOperator(t, conn, "623")
	zone := TSIGZoneLock("primary", "held.lifetime.test.")
	nothing := func(*Store) error { return nil }
	err := store.WithTSIGZoneLocks(t.Context(), []TSIGLock{zone}, func(locked *Store) error {
		if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{zone}, nothing); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Errorf("transfer-key change on the held zone error = %v, want %v", err, ErrTSIGLockUnavailable)
		}
		if err := impatient.WithTSIGModeSwitchLock(t.Context(), nothing); err != nil {
			t.Errorf("mode switch while a zone is held error = %v", err)
		}
		if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{TSIGZoneLock("primary", "other.lifetime.test.")}, nothing); err != nil {
			t.Errorf("transfer-key change on another zone error = %v", err)
		}
		if _, err := locked.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
			Upstream: "primary", PowerDNSZoneID: "held.lifetime.test.", ZoneName: "held.lifetime.test.",
		}); err != nil {
			t.Errorf("BindCreatedZone() under the zone lock error = %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := impatient.WithTSIGLocks(t.Context(), []TSIGLock{zone}, nothing); err != nil {
		t.Errorf("transfer-key change after release error = %v", err)
	}
}

// A zone name is taken literally, so a name containing =XX forgets only its
// own attachments, and the root zone's attachments end with it.
func TestStoreZoneLifetimeTreatsNamesLiterally(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(conn)
	operator := insertTestOperator(t, conn, "624")
	mode, _, err := store.SwitchTSIGMode(t.Context(), operator, true)
	if err != nil {
		t.Fatal(err)
	}
	key, _, _, err := store.CreateTSIGManagedKey(t.Context(), operator, tsigTestKey(mode.Epoch, "xfr.example."), tsigTestIntent("dans.tsig_key.create", 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{".", "my_zone.literal.test.", "my=5fzone.literal.test."} {
		if err := New(conn).OwnAXFRSource(t.Context(), OwnAXFRSourceParams{1, "primary", zone, "AUTO-NS", "AUTO-NS"}); err != nil {
			t.Fatal(err)
		}
		if err := store.RecordTSIGManagedAttachment(t.Context(), operator, key, zone); err != nil {
			t.Fatalf("RecordTSIGManagedAttachment(%s) error = %v", zone, err)
		}
	}
	attached := func() string {
		t.Helper()
		rows, err := store.ListTSIGManagedAttachments(t.Context(), operator, "primary", mode.Epoch, "")
		if err != nil {
			t.Fatal(err)
		}
		var zones []string
		for _, row := range rows {
			zones = append(zones, row.ZoneName)
		}
		sources, err := New(conn).ListAXFRZones(t.Context(), ListAXFRZonesParams{1, "primary"})
		if err != nil || !slices.Equal(sources, zones) {
			t.Fatalf("AXFR zones = %v, %v; TSIG zones = %v", sources, err, zones)
		}
		return strings.Join(zones, ",")
	}

	if _, err := store.BindCreatedZone(t.Context(), operator, ZoneBindingInput{
		Upstream: "primary", PowerDNSZoneID: "my=3D5fzone.literal.test.", ZoneName: "my=5fzone.literal.test.",
	}); err != nil {
		t.Fatal(err)
	}
	if got := attached(); got != ".,my_zone.literal.test." {
		t.Errorf("attachments after creating my=5fzone = %q, want my_zone's kept", got)
	}

	if _, err := store.PrepareZoneDeletionByUpstreamZoneID(t.Context(), operator, ZoneDeletionByUpstreamInput{
		Upstream: "primary", PowerDNSZoneID: "=2E", RequestDigest: bytes.Repeat([]byte{0x27}, 32), Deadline: time.Now().Add(time.Minute),
	}); err != nil {
		t.Fatalf("PrepareZoneDeletionByUpstreamZoneID(root) error = %v", err)
	}
	if got := attached(); got != "my_zone.literal.test." {
		t.Errorf("attachments after deleting the root zone = %q", got)
	}
}
