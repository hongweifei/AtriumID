// Package database is the unified storage layer shared by the PostgreSQL and
// libSQL/Turso backends. Store code issues one dialect-neutral SQL dialect with
// positional $n parameters; this package rewrites and coerces values for libSQL
// and keeps native pgx execution for PostgreSQL.
package database

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Dialect names one supported database backend.
type Dialect string

const (
	// DialectPostgres selects PostgreSQL through pgx.
	DialectPostgres Dialect = "postgres"
	// DialectLibSQL selects libSQL or SQLite through database/sql.
	DialectLibSQL Dialect = "libsql"
)

var (
	// ErrInvalidURL reports a database URL that cannot be parsed.
	ErrInvalidURL = errors.New("database: invalid URL")
	// ErrUnsupportedScheme reports a URL scheme outside postgres, postgresql,
	// libsql, file or a plain local path.
	ErrUnsupportedScheme = errors.New("database: unsupported URL scheme")
	// ErrAuthTokenRequired reports a remote libsql:// URL without a token.
	ErrAuthTokenRequired = errors.New("database: auth token required")
)

// Config is a validated database target.
type Config struct {
	URL       string
	AuthToken string
	Dialect   Dialect
	// LocalPath is the filesystem path of a local libSQL database. It is empty
	// for PostgreSQL and remote libSQL.
	LocalPath string
}

// Local reports whether the target is a local libSQL/SQLite file.
func (c Config) Local() bool {
	return c.Dialect == DialectLibSQL && c.LocalPath != ""
}

var drivePattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// ParseConfig detects the backend from the URL scheme and validates the
// combination eagerly. Remote libSQL requires an auth token.
func ParseConfig(rawURL, authToken string) (Config, error) {
	rawURL = strings.TrimSpace(rawURL)
	authToken = strings.TrimSpace(authToken)
	if rawURL == "" {
		return Config{}, fmt.Errorf("%w: empty URL", ErrInvalidURL)
	}
	if strings.HasPrefix(rawURL, "file:") {
		return Config{URL: rawURL, AuthToken: authToken, Dialect: DialectLibSQL, LocalPath: fileURLPath(rawURL)}, nil
	}
	if drivePattern.MatchString(rawURL) || rawURL == ":memory:" {
		return Config{URL: rawURL, AuthToken: authToken, Dialect: DialectLibSQL, LocalPath: rawURL}, nil
	}

	if scheme, _, ok := strings.Cut(rawURL, "://"); ok {
		switch strings.ToLower(scheme) {
		case "postgres", "postgresql":
			if _, err := pgxpool.ParseConfig(rawURL); err != nil {
				return Config{}, fmt.Errorf("%w: %v", ErrInvalidURL, err)
			}
			return Config{URL: rawURL, Dialect: DialectPostgres}, nil
		case "libsql":
			parsed, err := url.Parse(rawURL)
			if err != nil || parsed.Host == "" {
				return Config{}, fmt.Errorf("%w: libsql URL must include a host", ErrInvalidURL)
			}
			if parsed.RawQuery != "" || parsed.ForceQuery {
				return Config{}, fmt.Errorf("%w: libsql URL must not contain query parameters; use the auth token setting", ErrInvalidURL)
			}
			if authToken == "" {
				return Config{}, fmt.Errorf("%w: ATRIUM_DATABASE_AUTH_TOKEN is required for libsql:// URLs", ErrAuthTokenRequired)
			}
			return Config{URL: rawURL, AuthToken: authToken, Dialect: DialectLibSQL}, nil
		default:
			return Config{}, fmt.Errorf("%w: %s", ErrUnsupportedScheme, scheme)
		}
	}

	// A scheme-like prefix without // is a malformed URL, except for plain file
	// paths that contain no colon before the first separator.
	if i := strings.IndexByte(rawURL, ':'); i > 0 {
		prefix := rawURL[:i]
		if isScheme(prefix) {
			return Config{}, fmt.Errorf("%w: %s", ErrUnsupportedScheme, prefix)
		}
	}
	return Config{URL: rawURL, AuthToken: authToken, Dialect: DialectLibSQL, LocalPath: rawURL}, nil
}

func isScheme(value string) bool {
	for index, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' {
			continue
		}
		if index > 0 && (char >= '0' && char <= '9' || char == '+' || char == '-' || char == '.') {
			continue
		}
		return false
	}
	return value != ""
}

func fileURLPath(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return strings.TrimPrefix(raw, "file:")
	}
	var path string
	if parsed.Opaque != "" {
		path = parsed.Opaque
	} else {
		path = parsed.Path
	}
	if index := strings.IndexAny(path, "?#"); index >= 0 {
		path = path[:index]
	}
	if len(path) > 2 && path[0] == '/' && path[2] == ':' && path[1] >= 'A' && path[1] <= 'Z' {
		path = path[1:]
	}
	if path == "" {
		return strings.TrimPrefix(raw, "file:")
	}
	return path
}
