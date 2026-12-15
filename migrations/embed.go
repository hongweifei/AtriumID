// Package migrations carries the forward-only SQL migrations of the account server.
package migrations

import (
	"embed"
	"io/fs"

	"github.com/atrium-platform/atrium/internal/platform/database"
)

// FS holds the PostgreSQL migrations in lexical order. Their filenames and
// contents are the deployed history and must not be changed.
//
//go:embed *.sql
var FS embed.FS

//go:embed libsql/*.sql
var libsqlRoot embed.FS

// LibSQL holds the libSQL/SQLite migration set with matching version filenames.
var LibSQL fs.FS = mustSub(libsqlRoot, "libsql")

func mustSub(root fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(root, dir)
	if err != nil {
		panic(err)
	}
	return sub
}

// For returns the migration filesystem for the given dialect.
func For(dialect database.Dialect) fs.FS {
	if dialect == database.DialectLibSQL {
		return LibSQL
	}
	return FS
}
