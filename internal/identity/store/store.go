// Package store is the unified data access layer shared by the account server and
// the synchronisation service. Every write that must be atomic with its audit entry
// or change event runs through InTx. The same methods run on PostgreSQL and
// libSQL/Turso through internal/platform/database.
package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// ErrNotFound reports a lookup without a matching row.
var ErrNotFound = errors.New("store: not found")

// DBTX is satisfied by a database, a transaction or a dedicated connection.
type DBTX = database.Executor

// Store is a connection pool with optional transaction binding.
type Store struct {
	db   *database.DB
	conn database.Executor
	log  *slog.Logger
	// emailLinkPolicy decides how a new tenant account joins the platform directory by
	// email. The zero value behaves as EmailLinkVerified.
	emailLinkPolicy EmailLinkPolicy
}

// Open connects to the configured backend and verifies connectivity.
func Open(ctx context.Context, cfg database.Config, log *slog.Logger) (*Store, error) {
	db, err := database.Open(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if log == nil {
		log = slog.Default()
	}
	return &Store{db: db, log: log}, nil
}

// Close releases the pool.
func (s *Store) Close() { _ = s.db.Close() }

// Ping verifies the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.db.Ping(ctx) }

// Dialect reports the active database backend.
func (s *Store) Dialect() database.Dialect { return s.db.Dialect() }

func (s *Store) q() DBTX {
	if s.conn != nil {
		return s.conn
	}
	return s.db
}

func (s *Store) txStore(conn database.Executor) *Store {
	return &Store{db: s.db, conn: conn, log: s.log, emailLinkPolicy: s.emailLinkPolicy}
}

// InTx runs fn inside a transaction, rolling back on error or panic.
func (s *Store) InTx(ctx context.Context, fn func(tx *Store) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(recovered)
		}
	}()
	if err := fn(s.txStore(tx)); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

func notFound(err error) error {
	if errors.Is(err, database.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// IsUniqueViolation reports a duplicate key error.
func IsUniqueViolation(err error) bool { return database.IsUniqueViolation(err) }

// IsForeignKeyViolation reports a reference to a missing row.
func IsForeignKeyViolation(err error) bool { return database.IsForeignKeyViolation(err) }
