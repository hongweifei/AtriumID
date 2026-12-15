package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/tursodatabase/libsql-client-go/libsql"
)

type sqlExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type libSQLQuerier struct {
	ex sqlExecutor
}

func prepareLibSQL(query string, args []any) (*compiledQuery, []any, error) {
	compiled, err := compileLibSQL(query)
	if err != nil {
		return nil, nil, err
	}
	if len(args) != compiled.arity {
		if err := checkArity(compiled, args); err != nil {
			return nil, nil, err
		}
	}
	values := make([]any, len(compiled.argOrder))
	for index, argIndex := range compiled.argOrder {
		value, err := coerceArg(args[argIndex])
		if err != nil {
			return nil, nil, err
		}
		values[index] = value
	}
	return compiled, values, nil
}

func checkArity(compiled *compiledQuery, args []any) error {
	return fmt.Errorf("database: SQL expects %d arguments, got %d", compiled.arity, len(args))
}

func (q libSQLQuerier) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	compiled, values, err := prepareLibSQL(query, args)
	if err != nil {
		return nil, err
	}
	res, err := q.ex.ExecContext(ctx, compiled.sql, values...)
	if err != nil {
		return nil, err
	}
	return sqlResult{result: res}, nil
}

func (q libSQLQuerier) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	compiled, values, err := prepareLibSQL(query, args)
	if err != nil {
		return nil, err
	}
	rows, err := q.ex.QueryContext(ctx, compiled.sql, values...)
	if err != nil {
		return nil, err
	}
	return &sqlRows{rows: rows}, nil
}

func (q libSQLQuerier) QueryRow(ctx context.Context, query string, args ...any) Row {
	compiled, values, err := prepareLibSQL(query, args)
	if err != nil {
		return errorRow{err: err}
	}
	return &sqlRow{row: q.ex.QueryRowContext(ctx, compiled.sql, values...)}
}

type sqlResult struct {
	result sql.Result
}

func (r sqlResult) RowsAffected() int64 {
	affected, err := r.result.RowsAffected()
	if err != nil {
		return 0
	}
	return affected
}

type sqlRow struct {
	row *sql.Row
}

func (r *sqlRow) Scan(dest ...any) error {
	raws := make([]any, len(dest))
	pointers := make([]any, len(dest))
	for index := range raws {
		pointers[index] = &raws[index]
	}
	if err := r.row.Scan(pointers...); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNoRows
		}
		return err
	}
	return convertScan(raws, dest)
}

type sqlRows struct {
	rows *sql.Rows
}

func (r *sqlRows) Next() bool { return r.rows.Next() }
func (r *sqlRows) Close()     { _ = r.rows.Close() }
func (r *sqlRows) Err() error { return r.rows.Err() }

func (r *sqlRows) Scan(dest ...any) error {
	raws := make([]any, len(dest))
	pointers := make([]any, len(dest))
	for index := range raws {
		pointers[index] = &raws[index]
	}
	if err := r.rows.Scan(pointers...); err != nil {
		return err
	}
	return convertScan(raws, dest)
}

type libSQLConn struct {
	libSQLQuerier
	conn *sql.Conn
}

func (c *libSQLConn) Begin(ctx context.Context) (Tx, error) {
	if _, err := c.conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}
	return &libSQLTx{libSQLQuerier: libSQLQuerier{ex: c.conn}, conn: c.conn}, nil
}

func (c *libSQLConn) ExecScript(ctx context.Context, script string) error {
	statements, err := SplitStatements(script)
	if err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := c.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func (c *libSQLConn) Close() error {
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

func (c *libSQLConn) Discard(ctx context.Context) error {
	return c.Close()
}

type libSQLTx struct {
	libSQLQuerier
	conn *sql.Conn
	own  bool
	done bool
}

func (t *libSQLTx) Commit(ctx context.Context) error {
	if t.done {
		return errors.New("database: transaction already finished")
	}
	t.done = true
	_, err := t.conn.ExecContext(ctx, "COMMIT")
	if t.own {
		if closeErr := t.conn.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

func (t *libSQLTx) Rollback(ctx context.Context) error {
	if t.done {
		return nil
	}
	t.done = true
	_, err := t.conn.ExecContext(ctx, "ROLLBACK")
	if t.own {
		if closeErr := t.conn.Close(); err == nil {
			err = closeErr
		}
	}
	return err
}

func openLibSQL(ctx context.Context, cfg Config) (*sql.DB, error) {
	var (
		db  *sql.DB
		err error
	)
	if cfg.Local() {
		dsn, dsnErr := localDSN(cfg.URL)
		if dsnErr != nil {
			return nil, fmt.Errorf("database: local libSQL URL: %w", dsnErr)
		}
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return nil, fmt.Errorf("database: open local libSQL: %w", err)
		}
	} else {
		connector, connectorErr := libsql.NewConnector(cfg.URL, libsql.WithAuthToken(cfg.AuthToken))
		if connectorErr != nil {
			return nil, fmt.Errorf("database: connect libSQL: %w", connectorErr)
		}
		db = sql.OpenDB(connector)
	}
	// An in-memory database only exists for the lifetime of its connection.
	if cfg.Local() && (cfg.LocalPath == ":memory:" || strings.Contains(cfg.URL, ":memory:")) {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(16)
		db.SetMaxIdleConns(8)
	}
	return db, nil
}

func localDSN(raw string) (string, error) {
	base, query, _ := strings.Cut(raw, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return "", err
	}
	setDefault := func(primary, alias, value string) {
		if !values.Has(primary) && !values.Has(alias) {
			values.Set(primary, value)
		}
	}
	setDefault("_foreign_keys", "_fk", "on")
	setDefault("_busy_timeout", "_timeout", "5000")
	if values.Get("mode") != "ro" {
		setDefault("_journal_mode", "_journal", "WAL")
	}
	encoded := values.Encode()
	if encoded == "" {
		return base, nil
	}
	return base + "?" + encoded, nil
}

var _ Executor = libSQLQuerier{}
var _ Conn = (*libSQLConn)(nil)
var _ Tx = (*libSQLTx)(nil)
