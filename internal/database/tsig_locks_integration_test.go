//go:build integration

package database

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func newTSIGLockPool(t *testing.T, schema, dsn, lockTimeout string) *pgxpool.Pool {
	t.Helper()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.RuntimeParams["search_path"] = schema
	config.ConnConfig.RuntimeParams["lock_timeout"] = lockTimeout
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// Advisory locks are database-wide, so tests that wait on the shared mode lock
// with a short lock_timeout do not run in parallel with each other.
func TestStoreTSIGLocksSerializeAcrossSessionsAndAreReleased(t *testing.T) {
	conn, schema, dsn := newTestSchema(t)
	if err := Migrate(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	store := NewStore(newTSIGLockPool(t, schema, dsn, "5s"))
	waiter := NewStore(newTSIGLockPool(t, schema, dsn, "100ms"))
	key, zone := TSIGKeyLock("primary", "XFR."), TSIGZoneLock("primary", "a.example.")
	if key != TSIGKeyLock("primary", "xfr.") || key == zone {
		t.Fatalf("lock keys: key %d, zone %d", key, zone)
	}
	tryLock := func(lock TSIGLock) bool {
		t.Helper()
		var acquired bool
		if err := conn.QueryRow(t.Context(), "SELECT pg_try_advisory_lock($1)", int64(lock)).Scan(&acquired); err != nil {
			t.Fatal(err)
		}
		if acquired {
			if _, err := conn.Exec(t.Context(), "SELECT pg_advisory_unlock($1)", int64(lock)); err != nil {
				t.Fatal(err)
			}
		}
		return acquired
	}

	failure := errors.New("change failed")
	err := store.WithTSIGLocks(t.Context(), []TSIGLock{key, zone}, func(locked *Store) error {
		var lockingPID, queryPID int
		if err := locked.db.QueryRow(t.Context(), "SELECT pg_backend_pid()").Scan(&queryPID); err != nil {
			return err
		}
		if err := locked.db.QueryRow(t.Context(), "SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1 AND classid = (($1::bigint >> 32) & 4294967295)::oid AND objid = ($1::bigint & 4294967295)::oid", int64(zone)).Scan(&lockingPID); err != nil {
			return err
		}
		if lockingPID != queryPID {
			t.Errorf("locked store queries run on backend %d, locks are held by %d", queryPID, lockingPID)
		}
		if tryLock(key) || tryLock(zone) {
			t.Error("another session acquired a held TSIG lock")
		}
		started := time.Now()
		waitErr := waiter.WithTSIGLocks(t.Context(), []TSIGLock{zone}, func(*Store) error {
			t.Error("a waiter ran while the lock was held")
			return nil
		})
		if !errors.Is(waitErr, ErrTSIGLockUnavailable) || time.Since(started) > 3*time.Second {
			t.Errorf("waiter error = %v after %s, want %v within its lock_timeout", waitErr, time.Since(started), ErrTSIGLockUnavailable)
		}
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := waiter.WithTSIGLocks(cancelled, []TSIGLock{key}, func(*Store) error { return nil }); !errors.Is(err, ErrTSIGLockUnavailable) {
			t.Errorf("cancelled waiter error = %v, want %v", err, ErrTSIGLockUnavailable)
		}
		return failure
	})
	if !errors.Is(err, failure) {
		t.Fatalf("WithTSIGLocks() error = %v, want fn's error", err)
	}
	if !tryLock(key) || !tryLock(zone) {
		t.Error("TSIG locks were not released after fn failed")
	}
	if err := waiter.WithTSIGLocks(t.Context(), []TSIGLock{zone, key}, func(*Store) error { return nil }); err != nil {
		t.Errorf("WithTSIGLocks() after release error = %v", err)
	}
}

func TestStoreTSIGLocksRequireAPool(t *testing.T) {
	t.Parallel()
	conn, _, _ := newTestSchema(t)
	if err := NewStore(conn).WithTSIGLocks(t.Context(), []TSIGLock{TSIGKeyLock("primary", "xfr.")}, func(*Store) error {
		t.Error("fn ran without locks")
		return nil
	}); err == nil {
		t.Error("WithTSIGLocks() on a single connection succeeded")
	}
}
