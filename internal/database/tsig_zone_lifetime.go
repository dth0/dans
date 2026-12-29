package database

import (
	"context"
	"fmt"
	"slices"

	"github.com/ncode/dans/internal/tsigkey"
)

// forgetZoneTransferKeys removes the recorded transfer-key attachments of a
// zone whose lifetime is ending or starting, in every epoch, so a resync never
// restores them to a different zone of the same name. zoneNames are the
// zone's binding name and its PowerDNS zone ID; attachments are recorded
// under the canonical name of the ID. The zone's TSIG lock is held until the
// transaction ends, so a transfer-key change in progress on the zone finishes
// first and none starts before the commit. It records one audit event when
// any attachment was removed.
func forgetZoneTransferKeys(ctx context.Context, q *Queries, actor Actor, upstream, reason string, zoneNames ...string) (int64, error) {
	var names []string
	for _, zoneName := range zoneNames {
		name, err := tsigkey.DecodeID(zoneName)
		if err != nil {
			continue
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	// TSIG changes take zone locks in name order.
	slices.Sort(names)
	var forgotten int64
	for _, name := range names {
		if err := q.LockTSIGZoneForTransaction(ctx, int64(TSIGZoneLock(upstream, name))); err != nil {
			return 0, fmt.Errorf("lock zone transfer keys: %w", err)
		}
		removed, err := q.DeleteTSIGManagedAttachmentsForZone(ctx, DeleteTSIGManagedAttachmentsForZoneParams{Upstream: upstream, ZoneName: name})
		if err != nil {
			return 0, fmt.Errorf("forget zone transfer keys: %w", mapStoreError(err))
		}
		if removed == 0 {
			continue
		}
		forgotten += removed
		if err := recordManagementAudit(ctx, q, actor, "dans.zone_transfer_key.forget", "powerdns_zone", upstream+":"+name,
			map[string]any{"reason": reason, "attachment_count": removed}); err != nil {
			return 0, err
		}
	}
	return forgotten, nil
}
