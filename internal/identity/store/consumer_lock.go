package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// ErrConsumerLocked reports that another connection owns the sync consumer lock.
var ErrConsumerLocked = errors.New("store: sync consumer is busy")

const (
	lockPollInterval    = 100 * time.Millisecond
	libSQLLockLease     = 30 * time.Second
	libSQLLockHeartbeat = 10 * time.Second
)

// ConsumerLock serialises one sync Drain against admin replay/clear operations.
// PostgreSQL holds a session advisory lock on a dedicated connection; libSQL
// holds a lease row in runtime_lock.
type ConsumerLock struct {
	dialect  database.Dialect
	name     string
	owner    string
	conn     database.Conn
	store    *Store
	cancel   context.CancelFunc
	done     chan struct{}
	released bool
}

// Store returns a handle bound to the lock-holding connection (PostgreSQL) or
// the shared pool (libSQL).
func (l *ConsumerLock) Store() *Store { return l.store }

func tryConsumerLock(ctx context.Context, conn database.Conn, name string) (bool, error) {
	var acquired bool
	if err := conn.QueryRow(ctx,
		`SELECT pg_try_advisory_lock(hashtext('atrium.consumer'), hashtext($1))`, name).Scan(&acquired); err != nil {
		return false, err
	}
	return acquired, nil
}

func lockConsumerConn(ctx context.Context, conn database.Conn, name string, wait bool) error {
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
		case <-time.After(lockPollInterval):
		}
	}
}

func unlockConsumerConn(conn database.Conn, name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx,
		`SELECT pg_advisory_unlock(hashtext('atrium.consumer'), hashtext($1))`, name); err != nil {
		_ = conn.Discard(ctx)
		return
	}
	_ = conn.Close()
}

func (s *Store) acquirePostgresConsumerLock(ctx context.Context, name string, wait bool) (*ConsumerLock, error) {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: acquire consumer lock connection: %w", err)
	}
	if err := lockConsumerConn(ctx, conn, name, wait); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &ConsumerLock{
		dialect: database.DialectPostgres,
		name:    name,
		conn:    conn,
		store:   &Store{db: s.db, conn: conn, log: s.log, emailLinkPolicy: s.emailLinkPolicy},
	}, nil
}

func (s *Store) acquireLibSQLConsumerLock(ctx context.Context, name string, wait bool) (*ConsumerLock, error) {
	owner := uuid.NewString()
	for {
		now := time.Now().UTC().Truncate(time.Microsecond)
		var currentOwner string
		var expiresAt time.Time
		err := s.db.QueryRow(ctx,
			`SELECT owner, expires_at FROM runtime_lock WHERE name = $1`, name).Scan(&currentOwner, &expiresAt)
		switch {
		case err == nil && expiresAt.After(now):
			if !wait {
				return nil, ErrConsumerLocked
			}
		case err != nil && !errors.Is(err, database.ErrNoRows):
			return nil, fmt.Errorf("store: read consumer lock: %w", err)
		default:
			if _, err := s.db.Exec(ctx,
				`DELETE FROM runtime_lock WHERE name = $1 AND expires_at <= $2`, name, now); err != nil {
				return nil, fmt.Errorf("store: clear expired consumer lock: %w", err)
			}
			tag, err := s.db.Exec(ctx,
				`INSERT INTO runtime_lock (name, owner, expires_at, updated_at)
				 VALUES ($1, $2, $3, $4)
				 ON CONFLICT (name) DO NOTHING`,
				name, owner, now.Add(libSQLLockLease), now)
			if err != nil {
				return nil, fmt.Errorf("store: acquire consumer lock: %w", err)
			}
			if tag.RowsAffected() == 1 {
				lock := &ConsumerLock{
					dialect: database.DialectLibSQL,
					name:    name,
					owner:   owner,
					store:   &Store{db: s.db, log: s.log, emailLinkPolicy: s.emailLinkPolicy},
				}
				lock.startLibSQLHeartbeat(s)
				return lock, nil
			}
			if !wait {
				return nil, ErrConsumerLocked
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("store: wait for consumer lock: %w", ctx.Err())
		case <-time.After(lockPollInterval):
		}
	}
}

func (l *ConsumerLock) startLibSQLHeartbeat(store *Store) {
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	l.done = make(chan struct{})
	go func() {
		defer close(l.done)
		ticker := time.NewTicker(libSQLLockHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				heartbeatCtx, cancelHeartbeat := context.WithTimeout(ctx, 5*time.Second)
				now := time.Now().UTC().Truncate(time.Microsecond)
				tag, err := store.db.Exec(heartbeatCtx,
					`UPDATE runtime_lock SET expires_at = $3, updated_at = $4 WHERE name = $1 AND owner = $2`,
					l.name, l.owner, now.Add(libSQLLockLease), now)
				cancelHeartbeat()
				if err != nil {
					continue
				}
				if tag.RowsAffected() == 0 {
					return
				}
			}
		}
	}()
}

// AcquireConsumerLock takes the consumer lock. wait polls until the active Drain
// or admin operation releases it; without wait it fails with ErrConsumerLocked.
func (s *Store) AcquireConsumerLock(ctx context.Context, name string, wait bool) (*ConsumerLock, error) {
	switch s.db.Dialect() {
	case database.DialectPostgres:
		return s.acquirePostgresConsumerLock(ctx, name, wait)
	case database.DialectLibSQL:
		return s.acquireLibSQLConsumerLock(ctx, name, wait)
	default:
		return nil, fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

// Release unlocks the advisory lock and returns or discards the connection. For
// libSQL it stops the lease heartbeat and removes the lease row.
func (l *ConsumerLock) Release() {
	if l == nil || l.released {
		return
	}
	l.released = true
	if l.dialect == database.DialectPostgres {
		if l.conn != nil {
			unlockConsumerConn(l.conn, l.name)
			l.conn = nil
		}
		return
	}
	if l.cancel != nil {
		l.cancel()
		<-l.done
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := l.store.db.Exec(ctx,
		`DELETE FROM runtime_lock WHERE name = $1 AND owner = $2`, l.name, l.owner); err != nil {
		if l.store.log != nil {
			l.store.log.Warn("store: release consumer lock failed; lease will expire", "error", err)
		}
	}
}

// InConsumerLockTx holds the consumer lock and runs fn in a transaction, so
// admin mutations neither race Drain nor consume an extra pool slot.
func (s *Store) InConsumerLockTx(ctx context.Context, name string, wait bool, fn func(tx *Store) error) error {
	switch s.db.Dialect() {
	case database.DialectPostgres:
		return s.inPostgresConsumerLockTx(ctx, name, wait, fn)
	case database.DialectLibSQL:
		return s.inLibSQLConsumerLockTx(ctx, name, wait, fn)
	default:
		return fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

func (s *Store) inPostgresConsumerLockTx(ctx context.Context, name string, wait bool, fn func(tx *Store) error) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire consumer lock connection: %w", err)
	}
	if err := lockConsumerConn(ctx, conn, name, wait); err != nil {
		_ = conn.Close()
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
	if err := fn(s.txStore(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit locked transaction: %w", err)
	}
	committed = true
	return nil
}

func (s *Store) inLibSQLConsumerLockTx(ctx context.Context, name string, wait bool, fn func(tx *Store) error) error {
	lock, err := s.acquireLibSQLConsumerLock(ctx, name, wait)
	if err != nil {
		return err
	}
	defer lock.Release()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin locked transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if err := fn(s.txStore(tx)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit locked transaction: %w", err)
	}
	committed = true
	return nil
}
