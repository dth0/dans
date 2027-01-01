package database

import "context"

func (s *Store) AXFRGroup(ctx context.Context, upstream, id string) (AXFRSourceGroup, error) {
	g, err := s.queries.GetAXFRGroup(ctx, GetAXFRGroupParams{Upstream: upstream, ID: id})
	return g, mapStoreError(err)
}

func (s *Store) AXFRGroups(ctx context.Context, params ListAXFRGroupsParams) ([]AXFRSourceGroup, error) {
	return s.queries.ListAXFRGroups(ctx, params)
}

func (s *Store) AXFRUsage(ctx context.Context, params AXFRGroupUsageParams) ([]string, error) {
	return s.queries.AXFRGroupUsage(ctx, params)
}

func (s *Store) axfrChange(ctx context.Context, actor Actor, action, kind, id string, details any, change func(*Queries) error) error {
	if err := requireOperator(actor); err != nil {
		return err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollback(tx)
	q := New(tx)
	if err := change(q); err != nil {
		return mapStoreError(err)
	}
	if err := recordManagementAudit(ctx, q, actor, action, kind, id, details); err != nil {
		return err
	}
	return commitTSIGChange(ctx, tx, action)
}

func (s *Store) SaveAXFRGroup(ctx context.Context, actor Actor, group AXFRSourceGroup) (AXFRSourceGroup, error) {
	action := "dans.axfr_group.create"
	if group.Revision != 0 {
		action = "dans.axfr_group.update"
	}
	var saved AXFRSourceGroup
	err := s.axfrChange(ctx, actor, action, "axfr_group", group.ID, map[string]any{"name": group.Name, "revision": group.Revision + 1}, func(q *Queries) error {
		var err error
		if group.Revision == 0 {
			saved, err = q.CreateAXFRGroup(ctx, CreateAXFRGroupParams{
				ID: group.ID, Upstream: group.Upstream, Name: group.Name, Description: group.Description,
				Sources: group.Sources, AutoNS: group.AutoNS, CreatedByIdentityID: actor.IdentityID,
			})
		} else {
			saved, err = q.UpdateAXFRGroup(ctx, UpdateAXFRGroupParams{
				ID: group.ID, Upstream: group.Upstream, Name: group.Name, Description: group.Description,
				Sources: group.Sources, AutoNS: group.AutoNS, UpdatedByIdentityID: actor.IdentityID, Revision: group.Revision,
			})
		}
		return err
	})
	return saved, err
}

func (s *Store) RemoveAXFRGroup(ctx context.Context, actor Actor, upstream, id string) error {
	return s.axfrChange(ctx, actor, "dans.axfr_group.delete", "axfr_group", id, map[string]any{"upstream": upstream}, func(q *Queries) error {
		n, err := q.DeleteAXFRGroup(ctx, DeleteAXFRGroupParams{Upstream: upstream, ID: id})
		if err == nil && n == 0 {
			return ErrNotFound
		}
		return err
	})
}
