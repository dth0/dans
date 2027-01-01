package database

import "context"

func (s *Store) GetAXFRMode(ctx context.Context) (AXFRMode, error) {
	return s.queries.GetAXFRMode(ctx)
}

func (s *Store) SwitchAXFRMode(ctx context.Context, actor Actor, on bool) (AXFRMode, bool, error) {
	if err := requireOperator(actor); err != nil {
		return AXFRMode{}, false, err
	}
	var result AXFRMode
	changed := false
	err := s.WithAXFRModeLock(ctx, func(locked *Store) error {
		tx, err := locked.db.Begin(ctx)
		if err != nil {
			return err
		}
		defer rollback(tx)
		q := New(tx)
		result, err = q.GetAXFRMode(ctx)
		if err != nil || (result.Mode == "on") == on {
			return err
		}
		mode, action := "off", "dans.axfr_mode.disable"
		if on {
			mode, action = "on", "dans.axfr_mode.enable"
		}
		result, err = q.SetAXFRMode(ctx, SetAXFRModeParams{Mode: mode, ChangedByIdentityID: &actor.IdentityID})
		if err != nil {
			return err
		}
		details := map[string]any{"epoch": result.Epoch, "mode": mode}
		if on {
			attachments, err := q.ClearOldAXFRAttachments(ctx, result.Epoch)
			if err != nil {
				return err
			}
			ownership, err := q.ClearOldAXFROwnership(ctx, result.Epoch)
			if err != nil {
				return err
			}
			details["cleared_attachments"] = attachments
			details["cleared_ownership"] = ownership
		}
		if err := recordManagementAudit(ctx, q, actor, action, "axfr_mode", "axfr_mode", details); err != nil {
			return err
		}
		changed = true
		return commitTSIGChange(ctx, tx, "AXFR mode")
	})
	return result, err == nil && changed, err
}
