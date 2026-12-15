package database

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
)

// ErrNoRows reports a query that matched no row.
var ErrNoRows = errors.New("database: no rows")

// IsUniqueViolation reports a duplicate key error on either backend.
func IsUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() {
		case 1555, 2067, 2579:
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique constraint failed") ||
		strings.Contains(message, "primary key constraint failed") ||
		strings.Contains(message, "sqlite_constraint_unique") ||
		strings.Contains(message, "sqlite_constraint_primarykey") ||
		strings.Contains(message, "duplicate key value violates unique constraint")
}

// IsForeignKeyViolation reports a reference to a missing row on either backend.
func IsForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23503"
	}
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		if sqliteErr.Code() == 787 {
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "foreign key constraint failed") ||
		strings.Contains(message, "sqlite_constraint_foreignkey") ||
		strings.Contains(message, "violates foreign key constraint")
}
