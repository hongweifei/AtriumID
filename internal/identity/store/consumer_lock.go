package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrConsumerLocked reports that another connection owns the sync consumer lock.
var ErrConsumerLocked = errors.New("store: sync consumer is busy")

// ConsumerLock is a PostgreSQL advisory lock held on a dedicated pooled connection. The
// lock serialises one sync Drain against admin replay/clear operations.
type ConsumerLock struct {
	conn  *pgxpool.Conn
	name  string
	store *Store
}

// Store returns a handle bound to the lock-holding connection.
func (l *ConsumerLock) Store() *Store { return l.store }

func tryConsumerLock(ctx context.Context, conn *pgxpool.Conn, name string) (bool, error) {
	var acquired bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_try_advisory_lock(hashtext('atrium.consumer'), hashtext($1))`, name).Scan(&acquired); err != nil {
		return false, err
	}
	return acquired, nil
}

func lockConsumerConn(ctx context.Context, conn *pgxpool.Conn, name string, wait bool) error {
	for {
		acquired, err := tryConsumerLock(ctx, conn, name)
		if err != nil {
			return fmt.Errorf("store: try consumer lock: %w", err)
		}
		if acquired {
			return nil
		}
		if !wait {
			return ErrConsumerLocked
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("store: wait for consumer lock: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func unlockConsumerConn(conn *pgxpool.Conn, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx,
		`SELECT pg_advisory_unlock(hashtext('atrium.consumer'), hashtext($1))`, name); err != nil {
		if hijacked := conn.Hijack(); hijacked != nil {
			_ = hijacked.Close(ctx)
		}
		return
	}
	conn.Release()
}

// AcquireConsumerLock takes the advisory lock for a consumer. wait polls until the active
// Drain or admin operation releases it; without wait it fails with ErrConsumerLocked.
func (s *Store) AcquireConsumerLock(ctx context.Context, name string, wait bool) (*ConsumerLock, error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: acquire consumer lock connection: %w", err)
	}
	if err := lockConsumerConn(ctx, conn, name, wait); err != nil {
		conn.Release()
		return nil, err
	}
	return &ConsumerLock{
		conn: conn, name: name,
		store: &Store{pool: s.pool, conn: conn, log: s.log},
	}, nil
}

// Release unlocks the advisory lock and returns the connection to the pool. If the unlock
// itself fails the connection is closed so the session releases the lock.
func (l *ConsumerLock) Release() {
	if l == nil || l.conn == nil {
		return
	}
	unlockConsumerConn(l.conn, l.name)
	l.conn = nil
}

// InConsumerLockTx holds the consumer lock and runs fn in a transaction on the same
// connection, so admin mutations neither race Drain nor consume an extra pool slot.
func (s *Store) InConsumerLockTx(ctx context.Context, name string, wait bool, fn func(tx *Store) error) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire consumer lock connection: %w", err)
	}
	if err := lockConsumerConn(ctx, conn, name, wait); err != nil {
		conn.Release()
		return err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		unlockConsumerConn(conn, name)
		return fmt.Errorf("store: begin locked transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
		unlockConsumerConn(conn, name)
	}()
	if err := fn(&Store{pool: s.pool, conn: tx, log: s.log}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit locked transaction: %w", err)
	}
	committed = true
	return nil
}
