package database

import (
	"context"
	"maps"
)

type AXFRZone struct {
	Epoch          int64
	Upstream, Name string
}

func (s *Store) AXFRZones(ctx context.Context, upstream string, epoch int64) ([]string, error) {
	return s.queries.ListAXFRZones(ctx, ListAXFRZonesParams{Epoch: epoch, Upstream: upstream})
}

func (s *Store) AXFRZoneState(ctx context.Context, z AXFRZone) ([]AXFRSourceGroup, []AXFROwnedSource, error) {
	groups, err := s.queries.GetAXFRZoneGroups(ctx, GetAXFRZoneGroupsParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name})
	if err != nil {
		return nil, nil, err
	}
	owned, err := s.queries.GetAXFROwnership(ctx, GetAXFROwnershipParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name})
	return groups, owned, err
}

func (s *Store) ChangeAXFRAttachment(ctx context.Context, actor Actor, z AXFRZone, id string, attach bool) error {
	action := "dans.axfr_group.detach"
	if attach {
		action = "dans.axfr_group.attach"
	}
	return s.axfrChange(ctx, actor, action, "powerdns_zone", z.Upstream+":"+z.Name, map[string]string{"group_id": id}, func(q *Queries) error {
		if attach {
			_, err := q.AttachAXFRGroup(ctx, AttachAXFRGroupParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name, GroupID: id, CreatedByIdentityID: actor.IdentityID})
			return err
		}
		_, err := q.DetachAXFRGroup(ctx, DetachAXFRGroupParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name, GroupID: id})
		return err
	})
}

func (s *Store) DetachMissingAXFRGroup(ctx context.Context, actor Actor, z AXFRZone, id string) error {
	details := map[string]any{"group_id": id, "zone_missing": true}
	return s.axfrChange(ctx, actor, "dans.axfr_group.detach", "powerdns_zone", z.Upstream+":"+z.Name, details, func(q *Queries) error {
		if _, err := q.DetachAXFRGroup(ctx, DetachAXFRGroupParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name, GroupID: id}); err != nil {
			return err
		}
		// A missing zone has no live values. Old ownership must not be used
		// to remove an unrelated value if the name is later reused.
		forgotten, err := q.ForgetAXFROwnership(ctx, ForgetAXFROwnershipParams{Upstream: z.Upstream, ZoneName: z.Name})
		details["forgotten_sources"] = forgotten
		return err
	})
}

type AXFROwnershipChange struct {
	Zone          AXFRZone
	Before, After map[string]string
}

func (z AXFRZone) transition(ctx context.Context, q *Queries, from, to map[string]string) error {
	for key, raw := range from {
		if to[key] != raw {
			if err := q.ReleaseAXFRSource(ctx, ReleaseAXFRSourceParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name, Source: key}); err != nil {
				return err
			}
		}
	}
	for key, raw := range to {
		if from[key] != raw {
			if err := q.OwnAXFRSource(ctx, OwnAXFRSourceParams{Epoch: z.Epoch, Upstream: z.Upstream, ZoneName: z.Name, Source: key, RawValue: raw}); err != nil {
				return err
			}
		}
	}
	return nil
}

// Keep old entries until a successful removal and record new entries before
// sending, so an unknown outcome remains recoverable in either direction.
func (c AXFROwnershipChange) provisional() map[string]string {
	p := maps.Clone(c.Before)
	maps.Copy(p, c.After)
	return p
}

func (s *Store) RecordAXFROwnership(ctx context.Context, actor Actor, change AXFROwnershipChange) error {
	if maps.Equal(change.Before, change.After) {
		return nil
	}
	z := change.Zone
	return s.axfrChange(ctx, actor, "dans.axfr_source.ownership", "powerdns_zone", z.Upstream+":"+z.Name, map[string]int{"before": len(change.Before), "after": len(change.After)}, func(q *Queries) error {
		return z.transition(ctx, q, change.Before, change.After)
	})
}

func (s *Store) BeginAXFRWrite(ctx context.Context, actor Actor, change AXFROwnershipChange, input DNSIntentInput) (DNSIntent, error) {
	if err := requireOperator(actor); err != nil {
		return DNSIntent{}, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return DNSIntent{}, err
	}
	defer rollback(tx)
	q := New(tx)
	intent, err := createDNSIntentWithQueries(ctx, q, actor, input)
	if err != nil {
		return DNSIntent{}, err
	}
	if err := change.Zone.transition(ctx, q, change.Before, change.provisional()); err != nil {
		return DNSIntent{}, err
	}
	return intent, commitTSIGChange(ctx, tx, "AXFR metadata intent")
}

func (s *Store) FinishAXFRWrite(ctx context.Context, change AXFROwnershipChange, input DNSOutcomeInput) error {
	_, err := s.recordDNSOutcome(ctx, input, func(q *Queries) error {
		switch input.Result {
		case "succeeded":
			return change.Zone.transition(ctx, q, change.provisional(), change.After)
		case "failed":
			return change.Zone.transition(ctx, q, change.provisional(), change.Before)
		}
		return nil
	})
	return err
}
