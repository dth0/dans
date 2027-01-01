package database

import (
	"context"
	"slices"
)

func axfrLocks(upstream string, zones []string) []heldTSIGLock {
	// Mode switches and source writes serialize independently of TSIG. Only
	// the zone locks are shared, in the same order as multi-zone TSIG writes.
	locks := []heldTSIGLock{{key: tsigLock("axfr-writer", "", "")}}
	names := slices.Clone(zones)
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		locks = append(locks, heldTSIGLock{key: TSIGZoneLock(upstream, name)})
	}
	return locks
}

func (s *Store) WithAXFRLocks(ctx context.Context, upstream string, zones []string, epoch int64, fn func(*Store) error) error {
	return s.withAdvisoryLocks(ctx, axfrLocks(upstream, zones), func(locked *Store) error {
		mode, err := locked.queries.GetAXFRMode(ctx)
		if err != nil {
			return mapStoreError(err)
		}
		if mode.Mode != "on" || mode.Epoch != epoch {
			return ErrConflict
		}
		return fn(locked)
	})
}

func (s *Store) WithAXFRModeLock(ctx context.Context, fn func(*Store) error) error {
	return s.withAdvisoryLocks(ctx, axfrLocks("", nil), fn)
}
