package database

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ServerVersion reports the engine name, version text and normalized numeric
// version of an open database.
type ServerVersion struct {
	Engine  string
	Version string
	Numeric int
}

// String renders the version as "PostgreSQL 16.2" or "libSQL 3.54.1".
func (v ServerVersion) String() string {
	return v.Engine + " " + v.Version
}

// ServerVersion queries the backend version.
func (db *DB) ServerVersion(ctx context.Context) (ServerVersion, error) {
	switch db.dialect {
	case DialectPostgres:
		var version string
		if err := db.QueryRow(ctx, `SHOW server_version`).Scan(&version); err != nil {
			return ServerVersion{}, err
		}
		var number int
		if err := db.QueryRow(ctx, `SHOW server_version_num`).Scan(&number); err != nil {
			number = 0
		}
		return ServerVersion{Engine: "PostgreSQL", Version: version, Numeric: number}, nil
	case DialectLibSQL:
		var version string
		if err := db.QueryRow(ctx, `SELECT sqlite_version()`).Scan(&version); err != nil {
			return ServerVersion{}, err
		}
		return ServerVersion{Engine: "libSQL", Version: version, Numeric: sqliteVersionNumber(version)}, nil
	default:
		return ServerVersion{}, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

func sqliteVersionNumber(version string) int {
	parts := strings.Split(version, ".")
	number := 0
	scale := []int{10000, 100, 1}
	for index, part := range parts {
		if index >= len(scale) {
			break
		}
		digits := 0
		for _, char := range part {
			if char < '0' || char > '9' {
				break
			}
			digits = digits*10 + int(char-'0')
		}
		number += digits * scale[index]
	}
	return number
}

// EnsureDatabase prepares a target that can be created automatically. PostgreSQL
// connects to the maintenance database and creates the named database; local
// libSQL creates its parent directory and file; remote libSQL only verifies
// connectivity.
func EnsureDatabase(ctx context.Context, cfg Config) error {
	if cfg.Dialect == "" {
		parsed, err := ParseConfig(cfg.URL, cfg.AuthToken)
		if err != nil {
			return err
		}
		cfg = parsed
	}
	switch cfg.Dialect {
	case DialectPostgres:
		return ensurePostgresDatabase(ctx, cfg.URL)
	case DialectLibSQL:
		if cfg.Local() && cfg.LocalPath != ":memory:" {
			dir := filepath.Dir(cfg.LocalPath)
			if dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o750); err != nil {
					return fmt.Errorf("database: create local directory: %w", err)
				}
			}
		}
		db, err := Open(ctx, cfg)
		if err != nil {
			return err
		}
		return db.Close()
	default:
		return fmt.Errorf("database: unsupported dialect %q", cfg.Dialect)
	}
}

func ensurePostgresDatabase(ctx context.Context, rawURL string) error {
	config, err := pgx.ParseConfig(rawURL)
	if err != nil {
		return err
	}
	if config.Database == "" {
		return nil
	}
	connection, err := pgx.ConnectConfig(ctx, config)
	if err == nil {
		return connection.Close(context.Background())
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "3D000" {
		return err
	}
	maintenance := config.Copy()
	maintenance.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, maintenance)
	if err != nil {
		return err
	}
	defer admin.Close(context.Background())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{config.Database}.Sanitize()); err != nil {
		var createErr *pgconn.PgError
		if errors.As(err, &createErr) && createErr.Code == "42P04" {
			return nil
		}
		return err
	}
	return nil
}
