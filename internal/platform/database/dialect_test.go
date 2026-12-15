package database

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestParseConfigDetectsBackends(t *testing.T) {
	cases := []struct {
		name      string
		url       string
		token     string
		dialect   Dialect
		local     bool
		localPath string
		err       error
	}{
		{"postgres", "postgres://atrium:pw@127.0.0.1:5432/atrium?sslmode=disable", "", DialectPostgres, false, "", nil},
		{"postgresql", "postgresql://atrium:pw@127.0.0.1:5432/atrium", "", DialectPostgres, false, "", nil},
		{"invalid postgres", "postgres://%zz", "", "", false, "", ErrInvalidURL},
		{"remote libsql", "libsql://demo-org.turso.io", "secret-token", DialectLibSQL, false, "", nil},
		{"remote missing token", "libsql://demo-org.turso.io", "", "", false, "", ErrAuthTokenRequired},
		{"remote query rejected", "libsql://demo-org.turso.io?auth_token=x", "secret-token", "", false, "", ErrInvalidURL},
		{"file url", "file:.tmp/atrium.db", "", DialectLibSQL, true, ".tmp/atrium.db", nil},
		{"file absolute url", "file:///C:/data/atrium.db", "", DialectLibSQL, true, "C:/data/atrium.db", nil},
		{"plain path", ".tmp/plain/atrium.db", "", DialectLibSQL, true, ".tmp/plain/atrium.db", nil},
		{"windows drive", `C:\data\atrium.db`, "", DialectLibSQL, true, `C:\data\atrium.db`, nil},
		{"unsupported scheme", "mysql://root@localhost/atrium", "", "", false, "", ErrUnsupportedScheme},
		{"empty", "   ", "", "", false, "", ErrInvalidURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfig(tc.url, tc.token)
			if tc.err != nil {
				if !errors.Is(err, tc.err) {
					t.Fatalf("error = %v, want %v", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.Dialect != tc.dialect || cfg.Local() != tc.local || cfg.LocalPath != tc.localPath {
				t.Fatalf("config = %+v", cfg)
			}
		})
	}
}

func TestTranslateLibSQLRewritesPostgresConstructs(t *testing.T) {
	source := `SELECT id::text, COALESCE(host(source_ip), ''), strpos(lower(name), lower($1)) > 0
		FROM t WHERE name ILIKE $2 AND created_at < now() AND updated_at > $3::timestamptz
		AND id = $4::uuid FOR UPDATE`
	translated, err := translateLibSQL(source)
	if err != nil {
		t.Fatalf("translate: %v", err)
	}
	for _, forbidden := range []string{"::", "host(", "strpos(", "ILIKE", "now()", "FOR UPDATE"} {
		if strings.Contains(translated, forbidden) {
			t.Fatalf("translated SQL still contains %q: %s", forbidden, translated)
		}
	}
	for _, required := range []string{"instr(", "strftime('%Y-%m-%dT%H:%M:%f000Z','now')", "LIKE $2", "source_ip"} {
		if !strings.Contains(translated, required) {
			t.Fatalf("translated SQL missing %q: %s", required, translated)
		}
	}

	// String literals and comments must be left untouched.
	preserved, err := translateLibSQL(`SELECT 'now() ::uuid host(x)' -- ILIKE $1
		/* btrim( */, 1`)
	if err != nil {
		t.Fatalf("translate literal: %v", err)
	}
	if !strings.Contains(preserved, `'now() ::uuid host(x)'`) || !strings.Contains(preserved, "-- ILIKE $1") || !strings.Contains(preserved, "/* btrim( */") {
		t.Fatalf("literal was rewritten: %s", preserved)
	}
}

func TestTranslateLibSQLRejectsUnsupportedConstructs(t *testing.T) {
	for _, source := range []string{
		`SELECT id FROM t FOR SHARE`,
		`SELECT id FROM t FOR UPDATE SKIP LOCKED`,
		`SELECT id::hstore FROM t`,
		`SELECT unnest($1)`,
		`SELECT to_regclass('public.schema_migration')`,
		`SELECT ARRAY(SELECT 1)`,
		`SELECT DISTINCT ON (id) id FROM t`,
		`SELECT $1$$dollar$$`,
	} {
		if _, err := translateLibSQL(source); err == nil {
			t.Fatalf("expected rejection for %q", source)
		}
	}
}

func TestCompileLibSQLPlaceholdersRepeatAndReorder(t *testing.T) {
	compiled, err := compileLibSQL(`SELECT $1::uuid, $1::uuid, $2::text, $3`)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if compiled.sql != `SELECT ?, ?, ?, ?` {
		t.Fatalf("sql = %q", compiled.sql)
	}
	if compiled.arity != 3 {
		t.Fatalf("arity = %d", compiled.arity)
	}
	wantOrder := []int{0, 0, 1, 2}
	if len(compiled.argOrder) != len(wantOrder) {
		t.Fatalf("argOrder = %v", compiled.argOrder)
	}
	for index := range wantOrder {
		if compiled.argOrder[index] != wantOrder[index] {
			t.Fatalf("argOrder = %v", compiled.argOrder)
		}
	}
	if _, err := compileLibSQL(`SELECT $1, 'literal $2', -- $3
		$2`); err != nil {
		t.Fatalf("placeholder in literal/comment should be ignored: %v", err)
	}
	if _, err := compileLibSQL(`SELECT $2`); err == nil {
		t.Fatal("sparse placeholder accepted")
	}
	if _, _, err := prepareLibSQL(`SELECT $1, $2`, []any{1}); err == nil {
		t.Fatal("arity mismatch accepted")
	}
}

func TestCoerceArgForLibSQL(t *testing.T) {
	id := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.UTC)
	text := "label"
	_, values, err := prepareLibSQL(`SELECT $1, $2, $3, $4, $5, $6, $7`,
		[]any{id, &id, at, &at, true, []string{"a", "b"}, &text})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := []any{
		id.String(), id.String(), "2026-01-02T03:04:05.678901Z", "2026-01-02T03:04:05.678901Z",
		int64(1), `["a","b"]`, "label",
	}
	if len(values) != len(want) {
		t.Fatalf("values = %v", values)
	}
	for index := range want {
		if values[index] != want[index] {
			t.Fatalf("value %d = %#v, want %#v", index, values[index], want[index])
		}
	}
	var nilTime *time.Time
	_, values, err = prepareLibSQL(`SELECT $1, $2`, []any{nilTime, []byte(nil)})
	if err != nil || values[0] != nil || values[1] != nil {
		t.Fatalf("nil coercion = %#v, %v", values, err)
	}
	if _, err := coerceArg(map[string]string{"a": "b"}); err == nil {
		t.Fatal("unsupported argument type accepted")
	}
}

func TestSplitStatementsHandlesTriggersAndComments(t *testing.T) {
	script := `-- leading comment
CREATE TABLE a (id INTEGER PRIMARY KEY, body TEXT DEFAULT 'semi;colon');
/* block; comment */
CREATE TRIGGER a_guard BEFORE UPDATE ON a
BEGIN
    SELECT RAISE(ABORT, 'no; updates');
END;
INSERT INTO a (id, body) VALUES (1, 'x;y');`
	statements, err := SplitStatements(script)
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	if len(statements) != 3 {
		t.Fatalf("statements = %d: %#v", len(statements), statements)
	}
	if !strings.Contains(statements[1], "RAISE(ABORT, 'no; updates')") || !strings.HasSuffix(strings.TrimSpace(statements[1]), "END;") {
		t.Fatalf("trigger statement = %q", statements[1])
	}
	if _, err := SplitStatements(`CREATE TRIGGER broken AFTER INSERT ON a BEGIN SELECT 1;`); err == nil {
		t.Fatal("unterminated trigger accepted")
	}
	if statements, err := SplitStatements("-- only a comment\n"); err != nil || len(statements) != 0 {
		t.Fatalf("comment-only script = %#v, %v", statements, err)
	}
}
