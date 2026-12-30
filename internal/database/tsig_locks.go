package database

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrTSIGLockUnavailable reports that a TSIG lock was not acquired because
// another change holds it past the wait limit, or the wait was cancelled.
var ErrTSIGLockUnavailable = errors.New("database: TSIG change lock unavailable")

// A TSIGLock is the PostgreSQL advisory lock key that serializes DANS changes
// to one TSIG key or one zone's TSIG-ALLOW-AXFR across every API instance.
// Keys are hashes, so an unrelated collision only serializes more.
type TSIGLock int64

// TSIGKeyLock is the lock for a canonical key name on one upstream.
func TSIGKeyLock(upstream, keyName string) TSIGLock {
	return tsigLock("key", upstream, keyName)
}

// TSIGZoneLock is the lock for one zone's transfer keys. zoneName must be
// normalized by the caller so every spelling of a zone shares a lock.
func TSIGZoneLock(upstream, zoneName string) TSIGLock {
	return tsigLock("zone", upstream, zoneName)
}

// TSIGModeLock serializes mode switches with every DANS TSIG change: changes
// hold it shared, switches hold it exclusively.
var TSIGModeLock = tsigLock("mode", "", "")

func tsigLock(kind, upstream, name string) TSIGLock {
	digest := sha256.Sum256([]byte("dans.tsig\x00" + kind + "\x00" + upstream + "\x00" + strings.ToLower(name)))
	return TSIGLock(binary.BigEndian.Uint64(digest[:8]))
}

const tsigUnlockTimeout = 5 * time.Second

type heldTSIGLock struct {
	key    TSIGLock
	shared bool
}

// WithTSIGLocks runs fn while holding the mode lock in shared form and then
// locks, acquired in the given order on one pooled connection, and passes fn
// a store bound to that connection. Every query fn makes runs there, so a
// request holding locks never needs a second connection that waiters might
// exhaust. Waiting is bounded by ctx and the connection's lock_timeout. The
// locks are session locks, not transaction locks, so fn's own transactions
// commit independently.
func (s *Store) WithTSIGLocks(ctx context.Context, locks []TSIGLock, fn func(*Store) error) error {
	held := make([]heldTSIGLock, 0, len(locks)+1)
	held = append(held, heldTSIGLock{key: TSIGModeLock, shared: true})
	for _, lock := range locks {
		held = append(held, heldTSIGLock{key: lock})
	}
	return s.withAdvisoryLocks(ctx, held, fn)
}

// WithTSIGModeSwitchLock runs fn while holding the mode lock exclusively, so
// no DANS TSIG change is in progress and none starts until fn returns.
func (s *Store) WithTSIGModeSwitchLock(ctx context.Context, fn func(*Store) error) error {
	return s.withAdvisoryLocks(ctx, []heldTSIGLock{{key: TSIGModeLock}}, fn)
}

// WithTSIGZoneLocks runs fn while holding zone locks, without the mode lock,
// on one pooled connection, like WithTSIGLocks. Zone creation and deletion
// hold them while PowerDNS changes the zone, so no transfer-key change on the
// zone runs between the upstream change and its record in DANS. They take
// these locks before any zone binding lock; fn's transactions may take the
// same zone locks again, which succeeds at once on this session.
func (s *Store) WithTSIGZoneLocks(ctx context.Context, locks []TSIGLock, fn func(*Store) error) error {
	held := make([]heldTSIGLock, 0, len(locks))
	for _, lock := range locks {
		held = append(held, heldTSIGLock{key: lock})
	}
	return s.withAdvisoryLocks(ctx, held, fn)
}

func (s *Store) withAdvisoryLocks(ctx context.Context, locks []heldTSIGLock, fn func(*Store) error) error {
	pool, ok := s.db.(interface {
		Acquire(context.Context) (*pgxpool.Conn, error)
	})
	if !ok {
		return errors.New("TSIG locks: store is not backed by a connection pool")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("%w: acquire connection: %v", ErrTSIGLockUnavailable, err)
	}
	held, discard := 0, false
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tsigUnlockTimeout)
		defer cancel()
		for index := held - 1; index >= 0 && !discard; index-- {
			statement := "SELECT pg_advisory_unlock($1)"
			if locks[index].shared {
				statement = "SELECT pg_advisory_unlock_shared($1)"
			}
			var released bool
			err := conn.QueryRow(unlockCtx, statement, int64(locks[index].key)).Scan(&released)
			discard = err != nil || !released
		}
		if discard {
			// Ending the session is the only other way to free its locks.
			_ = conn.Hijack().Close(unlockCtx)
			return
		}
		conn.Release()
	}()
	for _, lock := range locks {
		statement := "SELECT pg_advisory_lock($1)"
		if lock.shared {
			statement = "SELECT pg_advisory_lock_shared($1)"
		}
		if _, err := conn.Exec(ctx, statement, int64(lock.key)); err != nil {
			// A failed wait may still have been granted before the error.
			discard = true
			return fmt.Errorf("%w: %v", ErrTSIGLockUnavailable, err)
		}
		held++
	}
	return fn(NewStore(conn))
}
