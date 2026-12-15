// Package store is the unified data access layer shared by the account server and
// the synchronisation service. Every write that must be atomic with its audit entry
// or change event runs through InTx. The same methods run on PostgreSQL and
// libSQL/Turso through internal/platform/database.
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
	initialized, err := s.db.TableExists(ctx, "public", "schema_migration")
	if err != nil {
		return MigrationStatus{}, fmt.Errorf("store: migration state: %w", err)
	}
	status.SchemaInitialized = initialized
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

// Migrate applies every embedded migration in lexical order under a dialect lock.
// An already applied migration whose checksum changed aborts the whole run.
func (s *Store) Migrate(ctx context.Context, migrations fs.FS) error {
	names, checksums, err := migrationContents(migrations)
	if err != nil {
		return err
	}
	switch s.db.Dialect() {
	case database.DialectPostgres:
		return s.migratePostgres(ctx, migrations, names, checksums)
	case database.DialectLibSQL:
		return s.migrateLibSQL(ctx, migrations, names, checksums)
	default:
		return fmt.Errorf("store: unsupported dialect %q", s.db.Dialect())
	}
}

func (s *Store) migratePostgres(ctx context.Context, migrations fs.FS, names []string, checksums map[string]string) error {
	if _, err := s.db.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version text PRIMARY KEY,
			checksum text NOT NULL,
			applied_at timestamptz NOT NULL
		)`); err != nil {
		return fmt.Errorf("store: migration table: %w", err)
	}
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('atrium.migrations'))`); err != nil {
		return fmt.Errorf("store: migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('atrium.migrations'))`)
	}()
	for _, name := range names {
		var stored string
		err := conn.QueryRow(ctx, `SELECT checksum FROM schema_migration WHERE version = $1`, name).Scan(&stored)
		switch {
		case err == nil:
			if stored != checksums[name] {
				return fmt.Errorf("store: migration %s checksum mismatch; refusing to continue", name)
			}
			continue
		case !errors.Is(err, database.ErrNoRows):
			return fmt.Errorf("store: migration state: %w", err)
		}
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return fmt.Errorf("store: read %s: %w", name, err)
		}
		if err := conn.ExecScript(ctx, "BEGIN;\n"+string(body)+"\nCOMMIT;"); err != nil {
			_ = conn.ExecScript(context.WithoutCancel(ctx), "ROLLBACK")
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

func (s *Store) migrateLibSQL(ctx context.Context, migrations fs.FS, names []string, checksums map[string]string) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("store: acquire: %w", err)
	}
	defer conn.Close()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: migration lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if _, err := tx.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version TEXT PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TEXT NOT NULL
		)`); err != nil {
		return fmt.Errorf("store: migration table: %w", err)
	}
	for _, name := range names {
		var stored string
		err := tx.QueryRow(ctx, `SELECT checksum FROM schema_migration WHERE version = $1`, name).Scan(&stored)
		switch {
		case err == nil:
			if stored != checksums[name] {
				return fmt.Errorf("store: migration %s checksum mismatch; refusing to continue", name)
			}
			continue
		case !errors.Is(err, database.ErrNoRows):
			return fmt.Errorf("store: migration state: %w", err)
		}
		body, err := fs.ReadFile(migrations, name)
		if err != nil {
			return fmt.Errorf("store: read %s: %w", name, err)
		}
		statements, err := database.SplitStatements(string(body))
		if err != nil {
			return fmt.Errorf("store: split %s: %w", name, err)
		}
		for _, statement := range statements {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("store: apply %s: %w", name, err)
			}
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migration (version, checksum, applied_at) VALUES ($1, $2, now())`,
			name, checksums[name]); err != nil {
			return fmt.Errorf("store: record %s: %w", name, err)
		}
		s.log.InfoContext(ctx, "migration applied", "version", name)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store: commit migrations: %w", err)
	}
	committed = true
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
