package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Executor is implemented by a database, a dedicated connection and a
// transaction. Store code depends only on this interface.
type Executor interface {
	Exec(ctx context.Context, query string, args ...any) (Result, error)
	Query(ctx context.Context, query string, args ...any) (Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) Row
}

// Tx is a transaction bound to one connection.
type Tx interface {
	Executor
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// Conn is a dedicated connection from the pool.
type Conn interface {
	Executor
	Begin(ctx context.Context) (Tx, error)
	ExecScript(ctx context.Context, script string) error
	Close() error
	// Discard closes the underlying session instead of returning it to the pool.
	Discard(ctx context.Context) error
}

// Result reports the row count of an Exec.
type Result interface {
	RowsAffected() int64
}

// Row is a single result row.
type Row interface {
	Scan(dest ...any) error
}

// Rows iterates a query result.
type Rows interface {
	Next() bool
	Scan(dest ...any) error
	Close()
	Err() error
}

// DB is one opened database backend.
type DB struct {
	dialect Dialect
	pg      *pgxpool.Pool
	sql     *sql.DB
	cfg     Config
}

// Open connects to the configured backend and verifies connectivity.
func Open(ctx context.Context, cfg Config) (*DB, error) {
	if cfg.Dialect == "" {
		parsed, err := ParseConfig(cfg.URL, cfg.AuthToken)
		if err != nil {
			return nil, err
		}
		cfg = parsed
	}
	switch cfg.Dialect {
	case DialectPostgres:
		poolConfig, err := pgxpool.ParseConfig(cfg.URL)
		if err != nil {
			return nil, fmt.Errorf("database: parse PostgreSQL URL: %w", err)
		}
		pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
		if err != nil {
			return nil, fmt.Errorf("database: connect PostgreSQL: %w", err)
		}
		if err := pool.Ping(ctx); err != nil {
			pool.Close()
			return nil, fmt.Errorf("database: ping PostgreSQL: %w", err)
		}
		return &DB{dialect: DialectPostgres, pg: pool, cfg: cfg}, nil
	case DialectLibSQL:
		sqlDB, err := openLibSQL(ctx, cfg)
		if err != nil {
			return nil, err
		}
		db := &DB{dialect: DialectLibSQL, sql: sqlDB, cfg: cfg}
		if err := db.Ping(ctx); err != nil {
			db.Close()
			return nil, fmt.Errorf("database: ping libSQL: %w", err)
		}
		return db, nil
	default:
		return nil, fmt.Errorf("database: unsupported dialect %q", cfg.Dialect)
	}
}

// Dialect reports the backend of this database.
func (db *DB) Dialect() Dialect { return db.dialect }

// Config returns the validated configuration this database was opened with.
func (db *DB) Config() Config { return db.cfg }

// Close releases the pool.
func (db *DB) Close() error {
	if db.pg != nil {
		db.pg.Close()
		return nil
	}
	if db.sql != nil {
		return db.sql.Close()
	}
	return nil
}

// Ping verifies that the database is reachable.
func (db *DB) Ping(ctx context.Context) error {
	switch db.dialect {
	case DialectPostgres:
		return db.pg.Ping(ctx)
	case DialectLibSQL:
		var one int
		if err := db.libSQLQueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
			return err
		}
		return nil
	default:
		return fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

// Exec runs a statement on the pool.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	switch db.dialect {
	case DialectPostgres:
		tag, err := db.pg.Exec(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return tag, nil
	case DialectLibSQL:
		return libSQLQuerier{ex: db.sql}.Exec(ctx, query, args...)
	default:
		return nil, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

// Query runs a query on the pool.
func (db *DB) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	switch db.dialect {
	case DialectPostgres:
		rows, err := db.pg.Query(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		return rows, nil
	case DialectLibSQL:
		return libSQLQuerier{ex: db.sql}.Query(ctx, query, args...)
	default:
		return nil, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

// QueryRow runs a query expected to return one row.
func (db *DB) QueryRow(ctx context.Context, query string, args ...any) Row {
	switch db.dialect {
	case DialectPostgres:
		return pgRow{row: db.pg.QueryRow(ctx, query, args...)}
	case DialectLibSQL:
		return libSQLQuerier{ex: db.sql}.QueryRow(ctx, query, args...)
	default:
		return errorRow{err: fmt.Errorf("database: unsupported dialect %q", db.dialect)}
	}
}

// Begin starts a transaction. libSQL transactions start with BEGIN IMMEDIATE so
// writer serialisation is acquired before the first statement, matching the
// row-locking behaviour PostgreSQL gets from FOR UPDATE.
func (db *DB) Begin(ctx context.Context) (Tx, error) {
	switch db.dialect {
	case DialectPostgres:
		conn, err := db.pg.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			conn.Release()
			return nil, err
		}
		return &pgTx{tx: tx, conn: conn, release: true}, nil
	case DialectLibSQL:
		conn, err := db.sql.Conn(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			_ = conn.Close()
			return nil, err
		}
		return &libSQLTx{libSQLQuerier: libSQLQuerier{ex: conn}, conn: conn, own: true}, nil
	default:
		return nil, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

// Acquire reserves a dedicated connection.
func (db *DB) Acquire(ctx context.Context) (Conn, error) {
	switch db.dialect {
	case DialectPostgres:
		conn, err := db.pg.Acquire(ctx)
		if err != nil {
			return nil, err
		}
		return &pgConn{conn: conn}, nil
	case DialectLibSQL:
		conn, err := db.sql.Conn(ctx)
		if err != nil {
			return nil, err
		}
		return &libSQLConn{libSQLQuerier: libSQLQuerier{ex: conn}, conn: conn}, nil
	default:
		return nil, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
}

func (db *DB) libSQLQueryRow(ctx context.Context, query string, args ...any) Row {
	return libSQLQuerier{ex: db.sql}.QueryRow(ctx, query, args...)
}

// TableExists reports whether a table is present in the current schema.
func (db *DB) TableExists(ctx context.Context, schema, table string) (bool, error) {
	var exists bool
	switch db.dialect {
	case DialectPostgres:
		var name string
		if schema != "" {
			name = schema + "." + table
		} else {
			name = table
		}
		if err := db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
			return false, err
		}
	case DialectLibSQL:
		if err := db.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = $1)`, table).
			Scan(&exists); err != nil {
			return false, err
		}
	default:
		return false, fmt.Errorf("database: unsupported dialect %q", db.dialect)
	}
	return exists, nil
}

type errorRow struct{ err error }

func (r errorRow) Scan(dest ...any) error { return r.err }

type pgRow struct {
	row interface{ Scan(dest ...any) error }
}

func (r pgRow) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	if errors.Is(err, pgxNoRows) {
		return ErrNoRows
	}
	return err
}
