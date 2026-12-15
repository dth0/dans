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

func tsigLock(kind, upstream, name string) TSIGLock {
	digest := sha256.Sum256([]byte("dans.tsig\x00" + kind + "\x00" + upstream + "\x00" + strings.ToLower(name)))
	return TSIGLock(binary.BigEndian.Uint64(digest[:8]))
}

const tsigUnlockTimeout = 5 * time.Second

// WithTSIGLocks runs fn while holding locks, acquired in the given order on
// one pooled connection, and passes fn a store bound to that connection.
// Every query fn makes runs there, so a request holding locks never needs a
// second connection that waiters might exhaust. Waiting is bounded by ctx and
// the connection's lock_timeout. The locks are session locks, not
// transaction locks, so fn's own transactions commit independently.
func (s *Store) WithTSIGLocks(ctx context.Context, locks []TSIGLock, fn func(*Store) error) error {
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
			var released bool
			err := conn.QueryRow(unlockCtx, "SELECT pg_advisory_unlock($1)", int64(locks[index])).Scan(&released)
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
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", int64(lock)); err != nil {
			// A failed wait may still have been granted before the error.
			discard = true
			return fmt.Errorf("%w: %v", ErrTSIGLockUnavailable, err)
		}
		held++
	}
	return fn(NewStore(conn))
}
