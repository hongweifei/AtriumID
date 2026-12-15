package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func localTestConfig(t *testing.T) Config {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found")
		}
		dir = parent
	}
	base := filepath.Join(dir, ".tmp", "database-tests")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, strings.ReplaceAll(t.Name(), "/", "-")+"-"+uuid.NewString()[:8]+".db")
	t.Cleanup(func() {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(path + suffix)
		}
	})
	cfg, err := ParseConfig("file:"+filepath.ToSlash(path), "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestLibSQLLocalCRUDAndScanCoercion(t *testing.T) {
	cfg := localTestConfig(t)
	ctx := context.Background()
	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	if _, err := db.Exec(ctx, `
		CREATE TABLE sample (
			id TEXT PRIMARY KEY,
			ts TEXT NOT NULL,
			flag INTEGER NOT NULL CHECK (flag IN (0, 1)),
			blob BLOB NOT NULL,
			tags TEXT NOT NULL CHECK (json_valid(tags) AND json_type(tags) = 'array'),
			payload TEXT NOT NULL CHECK (json_valid(payload)),
			optional TEXT
		)`); err != nil {
		t.Fatalf("create: %v", err)
	}
	id := uuid.New()
	at := time.Date(2026, 5, 6, 7, 8, 9, 123456789, time.UTC)
	if _, err := db.Exec(ctx,
		`INSERT INTO sample (id, ts, flag, blob, tags, payload, optional)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		id, at, true, []byte{0x00, 0x01, 0xff}, []string{"one", "two"}, `{"k":"v"}`, nil); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var (
		gotID       uuid.UUID
		gotTS       time.Time
		gotFlag     bool
		gotBlob     []byte
		gotTags     []string
		gotPayload  []byte
		gotOptional *string
	)
	if err := db.QueryRow(ctx,
		`SELECT id, ts, flag, blob, tags, payload, optional FROM sample WHERE id = $1`, id).
		Scan(&gotID, &gotTS, &gotFlag, &gotBlob, &gotTags, &gotPayload, &gotOptional); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if gotID != id || !gotTS.Equal(at.Truncate(time.Microsecond)) || !gotFlag ||
		string(gotBlob) != string([]byte{0x00, 0x01, 0xff}) ||
		len(gotTags) != 2 || gotTags[0] != "one" || string(gotPayload) != `{"k":"v"}` ||
		gotOptional != nil {
		t.Fatalf("scanned row = %v %v %v %v %v %s %v", gotID, gotTS, gotFlag, gotBlob, gotTags, gotPayload, gotOptional)
	}

	var missing uuid.UUID
	if err := db.QueryRow(ctx, `SELECT id FROM sample WHERE id = $1`, uuid.New()).Scan(&missing); !errors.Is(err, ErrNoRows) {
		t.Fatalf("missing row error = %v, want ErrNoRows", err)
	}

	// Repeated placeholders and out-of-order arguments.
	var a, b string
	if err := db.QueryRow(ctx, `SELECT id, id FROM sample WHERE id = $1 AND ts = $2`, id, at).Scan(&a, &b); err != nil {
		t.Fatalf("repeated placeholder: %v", err)
	}
	if a != id.String() || b != id.String() {
		t.Fatalf("repeated placeholder values = %q %q", a, b)
	}

	// Transactions must roll back cleanly.
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO sample (id, ts, flag, blob, tags, payload) VALUES ($1,$2,$3,$4,$5,$6)`,
		uuid.New(), at, false, []byte{1}, []string{}, `{}`); err != nil {
		t.Fatalf("insert in tx: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	var count int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM sample`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("count after rollback = %d, %v", count, err)
	}
}

func TestLibSQLTransactionRollbackReleasesWrites(t *testing.T) {
	cfg := localTestConfig(t)
	ctx := context.Background()
	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, `CREATE TABLE t (id INTEGER PRIMARY KEY, v TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO t (id, v) VALUES ($1, $2)`, 1, "a"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO t (id, v) VALUES ($1, $2)`, 1, "b"); err != nil {
		t.Fatalf("write after rollback: %v", err)
	}
	var value string
	if err := db.QueryRow(ctx, `SELECT v FROM t WHERE id = $1`, 1).Scan(&value); err != nil || value != "b" {
		t.Fatalf("value = %q, %v", value, err)
	}
}

func TestLibSQLErrorClassification(t *testing.T) {
	cfg := localTestConfig(t)
	ctx := context.Background()
	db, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, `CREATE TABLE parent (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `CREATE TABLE child (
		id INTEGER PRIMARY KEY,
		parent_id TEXT NOT NULL REFERENCES parent (id)
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO parent (id) VALUES ($1)`, "p1"); err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(ctx, `INSERT INTO parent (id) VALUES ($1)`, "p1")
	if !IsUniqueViolation(err) {
		t.Fatalf("duplicate insert error = %v, want unique violation", err)
	}
	_, err = db.Exec(ctx, `INSERT INTO child (parent_id) VALUES ($1)`, "missing")
	if !IsForeignKeyViolation(err) {
		t.Fatalf("foreign key insert error = %v, want foreign key violation", err)
	}
}

func TestRemoteLibSQLConnectorConstruction(t *testing.T) {
	cfg, err := ParseConfig("libsql://example.turso.io", "secret-token")
	if err != nil {
		t.Fatalf("parse remote: %v", err)
	}
	db, err := openLibSQL(context.Background(), cfg)
	if err != nil {
		t.Fatalf("construct remote connector: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close remote connector: %v", err)
	}
}
