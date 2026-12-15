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
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/schema"
)

// ErrNotFound reports a lookup without a matching row.
var ErrNotFound = errors.New("store: not found")

// ErrIncompatibleSchema reports a database that already contains tables but has no
// schema_state initialization marker. Such a database must be replaced with a fresh
// empty database because Atrium has no schema upgrade path.
var ErrIncompatibleSchema = errors.New("数据库结构不兼容：数据库不为空且缺少 schema_state 初始化标记，请使用全新的空数据库重新初始化")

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

// EnsureSchema initializes the current schema on an empty database. The dialect write
// lock serialises concurrent startups so exactly one process applies the schema. A
// second call on an initialized database returns nil. A non-empty database without the
// schema_state marker is rejected because Atrium has no schema upgrade path.
func (s *Store) EnsureSchema(ctx context.Context) error {
	script, err := schema.SQL(s.db.Dialect())
	if err != nil {
		return err
	}
	switch s.db.Dialect() {
	case database.DialectPostgres:
		return s.ensurePostgresSchema(ctx, script)
	case database.DialectLibSQL:
		return s.ensureLibSQLSchema(ctx, script)
	default:
		return fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

func (s *Store) ensurePostgresSchema(ctx context.Context, script string) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema connection: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('atrium.schema'))`); err != nil {
		return fmt.Errorf("store: acquire schema lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock(hashtext('atrium.schema'))`); err != nil {
			_ = conn.Discard(unlockCtx)
		}
	}()
	initialized, err := schemaInitialized(ctx, conn, database.DialectPostgres)
	if err != nil {
		return fmt.Errorf("store: inspect schema state: %w", err)
	}
	if initialized {
		return nil
	}
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		return fmt.Errorf("store: begin schema initialization: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = conn.ExecScript(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()
	tables, err := applicationTableCount(ctx, conn, database.DialectPostgres)
	if err != nil {
		return fmt.Errorf("store: inspect database tables: %w", err)
	}
	if tables > 0 {
		return ErrIncompatibleSchema
	}
	if err := conn.ExecScript(ctx, script); err != nil {
		return fmt.Errorf("store: apply schema: %w", err)
	}
	if _, err := conn.Exec(ctx,
		`INSERT INTO schema_state (singleton, initialized_at) VALUES (TRUE, now())`); err != nil {
		return fmt.Errorf("store: record schema initialization: %w", err)
	}
	if _, err := conn.Exec(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("store: commit schema initialization: %w", err)
	}
	committed = true
	if s.log != nil {
		s.log.InfoContext(ctx, "database schema initialized")
	}
	return nil
}

func (s *Store) ensureLibSQLSchema(ctx context.Context, script string) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema connection: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire schema lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	initialized, err := schemaInitialized(ctx, tx, database.DialectLibSQL)
	if err != nil {
		return fmt.Errorf("store: inspect schema state: %w", err)
	}
	if initialized {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("store: release schema lock: %w", err)
		}
		committed = true
		return nil
	}
	tables, err := applicationTableCount(ctx, tx, database.DialectLibSQL)
	if err != nil {
		return fmt.Errorf("store: inspect database tables: %w", err)
	}
	if tables > 0 {
		return ErrIncompatibleSchema
	}
	statements, err := database.SplitStatements(script)
	if err != nil {
		return fmt.Errorf("store: parse schema: %w", err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("store: apply schema: %w", err)
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_state (singleton, initialized_at) VALUES (TRUE, now())`); err != nil {
		return fmt.Errorf("store: record schema initialization: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit schema initialization: %w", err)
	}
	committed = true
	if s.log != nil {
		s.log.InfoContext(ctx, "database schema initialized")
	}
	return nil
}

func schemaInitialized(ctx context.Context, q DBTX, dialect database.Dialect) (bool, error) {
	var tableExists bool
	switch dialect {
	case database.DialectPostgres:
		if err := q.QueryRow(ctx, `SELECT to_regclass('schema_state') IS NOT NULL`).Scan(&tableExists); err != nil {
			return false, err
		}
	case database.DialectLibSQL:
		if err := q.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_state')`).
			Scan(&tableExists); err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("store: unsupported dialect %q", dialect)
	}
	if !tableExists {
		return false, nil
	}
	var initialized bool
	if err := q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM schema_state WHERE singleton = TRUE)`).Scan(&initialized); err != nil {
		return false, err
	}
	return initialized, nil
}

func applicationTableCount(ctx context.Context, q DBTX, dialect database.Dialect) (int, error) {
	var count int
	switch dialect {
	case database.DialectPostgres:
		if err := q.QueryRow(ctx,
			`SELECT count(*) FROM information_schema.tables
			  WHERE table_schema = current_schema()
			    AND table_type = 'BASE TABLE'`).Scan(&count); err != nil {
			return 0, err
		}
	case database.DialectLibSQL:
		if err := q.QueryRow(ctx,
			`SELECT count(*) FROM sqlite_master
			  WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&count); err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("store: unsupported dialect %q", dialect)
	}
	return count, nil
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
