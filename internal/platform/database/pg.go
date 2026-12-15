package database

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var pgxNoRows = pgx.ErrNoRows

type pgTx struct {
	tx      pgx.Tx
	conn    *pgxpool.Conn
	release bool
	done    bool
}

func (t *pgTx) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	tag, err := t.tx.Exec(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return tag, nil
}

func (t *pgTx) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	rows, err := t.tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (t *pgTx) QueryRow(ctx context.Context, query string, args ...any) Row {
	return pgRow{row: t.tx.QueryRow(ctx, query, args...)}
}

func (t *pgTx) Commit(ctx context.Context) error {
	if t.done {
		return errors.New("database: transaction already finished")
	}
	t.done = true
	err := t.tx.Commit(ctx)
	t.finish()
	return err
}

func (t *pgTx) Rollback(ctx context.Context) error {
	if t.done {
		return nil
	}
	t.done = true
	err := t.tx.Rollback(ctx)
	t.finish()
	return err
}

func (t *pgTx) finish() {
	if t.release && t.conn != nil {
		t.conn.Release()
		t.conn = nil
	}
}

type pgConn struct {
	conn *pgxpool.Conn
}

func (c *pgConn) Exec(ctx context.Context, query string, args ...any) (Result, error) {
	if c.conn == nil {
		return nil, errors.New("database: connection is closed")
	}
	tag, err := c.conn.Exec(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return tag, nil
}

func (c *pgConn) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	if c.conn == nil {
		return nil, errors.New("database: connection is closed")
	}
	rows, err := c.conn.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (c *pgConn) QueryRow(ctx context.Context, query string, args ...any) Row {
	if c.conn == nil {
		return errorRow{err: errors.New("database: connection is closed")}
	}
	return pgRow{row: c.conn.QueryRow(ctx, query, args...)}
}

func (c *pgConn) Begin(ctx context.Context) (Tx, error) {
	if c.conn == nil {
		return nil, errors.New("database: connection is closed")
	}
	tx, err := c.conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &pgTx{tx: tx}, nil
}

// ExecScript runs a multi-statement migration script through the simple query
// protocol, matching the historical migration executor.
func (c *pgConn) ExecScript(ctx context.Context, script string) error {
	if c.conn == nil {
		return errors.New("database: connection is closed")
	}
	_, err := c.conn.Conn().PgConn().Exec(ctx, script).ReadAll()
	return err
}

func (c *pgConn) Close() error {
	if c.conn != nil {
		c.conn.Release()
		c.conn = nil
	}
	return nil
}

func (c *pgConn) Discard(ctx context.Context) error {
	if c.conn == nil {
		return nil
	}
	hijacked := c.conn.Hijack()
	c.conn = nil
	if hijacked == nil {
		return nil
	}
	return hijacked.Close(ctx)
}

func (r pgRow) wrap(err error) error {
	if errors.Is(err, pgxNoRows) {
		return ErrNoRows
	}
	return err
}

var _ Executor = (*DB)(nil)
var _ Executor = (*pgConn)(nil)
var _ Executor = (*pgTx)(nil)
