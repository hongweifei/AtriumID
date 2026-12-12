// Package migrations carries the forward-only SQL migrations of the account server.
package migrations

import "embed"

// FS holds every migration in lexical order.
//
//go:embed *.sql
var FS embed.FS
