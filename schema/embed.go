// Package schema embeds the latest PostgreSQL and libSQL schemas. They are applied to
// empty databases and used as the desired catalog for reconciling existing databases;
// there is no versioned migration history.
package schema

import (
	"embed"
	"fmt"
	"io/fs"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

//go:embed postgres.sql libsql.sql
var files embed.FS

// Filename returns the embedded schema filename for dialect.
func Filename(dialect database.Dialect) (string, error) {
	switch dialect {
	case database.DialectPostgres:
		return "postgres.sql", nil
	case database.DialectLibSQL:
		return "libsql.sql", nil
	default:
		return "", fmt.Errorf("schema: unsupported dialect %q", dialect)
	}
}

// For returns a filesystem containing the current schema for dialect.
func For(dialect database.Dialect) fs.FS {
	name, err := Filename(dialect)
	if err != nil {
		return unsupportedFS{err: err}
	}
	return dialectFS{name: name}
}

// SQL returns the current schema DDL and seed statements for dialect.
func SQL(dialect database.Dialect) (string, error) {
	name, err := Filename(dialect)
	if err != nil {
		return "", err
	}
	body, err := files.ReadFile(name)
	if err != nil {
		return "", fmt.Errorf("schema: read %s: %w", name, err)
	}
	return string(body), nil
}

type dialectFS struct {
	name string
}

func (d dialectFS) Open(name string) (fs.File, error) {
	if name != d.name {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return files.Open(d.name)
}

func (d dialectFS) ReadFile(name string) ([]byte, error) {
	if name != d.name {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return files.ReadFile(d.name)
}

func (d dialectFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." && name != "" {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	info, err := fs.Stat(files, d.name)
	if err != nil {
		return nil, err
	}
	return []fs.DirEntry{fs.FileInfoToDirEntry(info)}, nil
}

type unsupportedFS struct{ err error }

func (u unsupportedFS) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: u.err}
}
