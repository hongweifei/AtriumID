// Package store is the PostgreSQL data access layer shared by the account server and the
// synchronisation service. Every write that must be atomic with its audit entry or change
// event runs through InTx.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound reports a lookup without a matching row.
var ErrNotFound = errors.New("store: not found")

// DBTX is satisfied by both a pool and a transaction.
type DBTX interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Store is a connection pool with optional transaction binding.
type Store struct {
	pool *pgxpool.Pool
	conn DBTX
	log  *slog.Logger
	// emailLinkPolicy decides how a new tenant account joins the platform directory by
	// email. The zero value behaves as EmailLinkVerified.
	emailLinkPolicy EmailLinkPolicy
}

// Open builds a pool and verifies connectivity.
func Open(ctx context.Context, dsn string, log *slog.Logger) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store: parse dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: ping: %w", err)
	}
	return &Store{pool: pool, log: log}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Ping verifies the database is reachable.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) q() DBTX {
	if s.conn != nil {
		return s.conn
	}
	return s.pool
}

// InTx runs fn inside a transaction, rolling back on error or panic.
func (s *Store) InTx(ctx context.Context, fn func(tx *Store) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			panic(recovered)
		}
	}()
	if err := fn(&Store{pool: s.pool, conn: tx, log: s.log, emailLinkPolicy: s.emailLinkPolicy}); err != nil {
		_ = tx.Rollback(context.WithoutCancel(ctx))
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return nil
}

// MigrationStatus is the forward-only migration state of one database. The account server
// never runs down migrations; a rollback restores a verified snapshot instead.
type MigrationStatus struct {
	CurrentVersion    string
	SchemaInitialized bool
	UpToDate          bool
	Applied           []AppliedMigration
	Pending           []string
	Drifted           []string
	Unknown           []string
}

// AppliedMigration is one recorded migration row.
type AppliedMigration struct {
	Version   string
	Checksum  string
	AppliedAt time.Time
}

// MigrationStatus compares the embedded migrations with schema_migration. Drifted lists
// migrations whose file changed after being applied; Unknown lists versions applied by a
// newer binary that this binary does not embed.
func (s *Store) MigrationStatus(ctx context.Context, migrations fs.FS) (MigrationStatus, error) {
	names, checksums, err := migrationContents(migrations)
	if err != nil {
		return MigrationStatus{}, err
	}
	status := MigrationStatus{Applied: []AppliedMigration{}}
	if err := s.q().QueryRow(ctx, `SELECT to_regclass('public.schema_migration') IS NOT NULL`).Scan(&status.SchemaInitialized); err != nil {
		return MigrationStatus{}, fmt.Errorf("store: migration state: %w", err)
	}
	if !status.SchemaInitialized {
		status.Pending = names
		return status, nil
	}
	rows, err := s.q().Query(ctx, `SELECT version, checksum, applied_at FROM schema_migration ORDER BY version`)
	if err != nil {
		return MigrationStatus{}, fmt.Errorf("store: migration rows: %w", err)
	}
	defer rows.Close()
	applied := map[string]AppliedMigration{}
	for rows.Next() {
		var row AppliedMigration
		if err := rows.Scan(&row.Version, &row.Checksum, &row.AppliedAt); err != nil {
			return MigrationStatus{}, fmt.Errorf("store: migration row: %w", err)
		}
		applied[row.Version] = row
	}
	if err := rows.Err(); err != nil {
		return MigrationStatus{}, fmt.Errorf("store: migration rows: %w", err)
	}
	for _, name := range names {
		row, ok := applied[name]
		if !ok {
			status.Pending = append(status.Pending, name)
			continue
		}
		status.Applied = append(status.Applied, row)
		if row.Checksum != checksums[name] {
			status.Drifted = append(status.Drifted, name)
		}
	}
	for version := range applied {
		if _, ok := checksums[version]; !ok {
			status.Unknown = append(status.Unknown, version)
		}
	}
	sort.Strings(status.Drifted)
	sort.Strings(status.Unknown)
	versions := make([]string, 0, len(applied))
	for version := range applied {
		versions = append(versions, version)
	}
	if len(versions) > 0 {
		sort.Strings(versions)
		status.CurrentVersion = versions[len(versions)-1]
	}
	status.UpToDate = len(status.Pending) == 0 && len(status.Drifted) == 0 && len(status.Unknown) == 0
	return status, nil
}

func migrationContents(migrations fs.FS) ([]string, map[string]string, error) {
	entries, err := fs.ReadDir(migrations, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("store: read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	checksums := make(map[string]string, len(names))
	for _, name := range names {
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return nil, nil, fmt.Errorf("store: read %s: %w", name, err)
		}
		sum := sha256.Sum256(body)
		checksums[name] = hex.EncodeToString(sum[:])
	}
	return names, checksums, nil
}

// Migrate applies every embedded migration in lexical order under an advisory lock. An
// already applied migration whose checksum changed aborts the whole run.
func (s *Store) Migrate(ctx context.Context, migrations fs.FS) error {
	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version text PRIMARY KEY,
			checksum text NOT NULL,
			applied_at timestamptz NOT NULL
		)`); err != nil {
		return fmt.Errorf("store: migration table: %w", err)
	}
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('atrium.migrations'))`); err != nil {
		return fmt.Errorf("store: migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('atrium.migrations'))`)
	}()
	names, checksums, err := migrationContents(migrations)
	if err != nil {
		return err
	}
	for _, name := range names {
		var stored string
		err = conn.QueryRow(ctx, `SELECT checksum FROM schema_migration WHERE version = $1`, name).Scan(&stored)
		switch {
		case err == nil:
			if stored != checksums[name] {
				return fmt.Errorf("store: migration %s checksum mismatch; refusing to continue", name)
			}
			continue
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("store: migration state: %w", err)
		}
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return fmt.Errorf("store: read %s: %w", name, err)
		}
		if name == "0019_upstream_identity_tenant.sql" {
			orphans, err := upstreamIdentityPreflight(ctx, conn)
			if err != nil {
				return fmt.Errorf("store: preflight %s: %w", name, err)
			}
			if len(orphans) > 0 {
				return fmt.Errorf("store: apply %s: %w", name, UpstreamIdentityOrphanError(orphans))
			}
		}
		reader := conn.Conn().PgConn().Exec(ctx, "BEGIN;\n"+string(body)+"\nCOMMIT;")
		if _, err := reader.ReadAll(); err != nil {
			_, _ = conn.Conn().PgConn().Exec(ctx, "ROLLBACK").ReadAll()
			return fmt.Errorf("store: apply %s: %w", name, err)
		}
		if _, err := conn.Exec(ctx,
			`INSERT INTO schema_migration (version, checksum, applied_at) VALUES ($1, $2, now())`,
			name, checksums[name]); err != nil {
			return fmt.Errorf("store: record %s: %w", name, err)
		}
		s.log.InfoContext(ctx, "migration applied", "version", name)
	}
	return nil
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// IsUniqueViolation reports a duplicate key error.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// IsForeignKeyViolation reports a reference to a missing row.
func IsForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
