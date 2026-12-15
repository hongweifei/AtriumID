package store_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/audit"
	"github.com/atrium-platform/atrium/internal/platform/database"
)

func schemaTestConfig(t *testing.T) database.Config {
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
	base := filepath.Join(dir, ".tmp", "store-schema-tests")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, strings.ReplaceAll(t.Name(), "/", "-")+"-"+uuid.NewString()[:8]+".db")
	t.Cleanup(func() {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
			_ = os.Remove(path + suffix)
		}
	})
	cfg, err := database.ParseConfig("file:"+filepath.ToSlash(path), "")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func openSchemaStore(t *testing.T, cfg database.Config) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func TestEnsureSchemaFreshIdempotentAndSeeds(t *testing.T) {
	cfg := schemaTestConfig(t)
	ctx := context.Background()
	st := openSchemaStore(t, cfg)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var markerCount int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM schema_state`).Scan(&markerCount); err != nil || markerCount != 1 {
		t.Fatalf("schema_state rows = %d, %v", markerCount, err)
	}
	var initializedAt time.Time
	if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state`).Scan(&initializedAt); err != nil || initializedAt.IsZero() {
		t.Fatalf("initialized_at = %v, %v", initializedAt, err)
	}
	var permissions, roles, platformAdminPerms, tenantAdminPerms, orgManagerPerms int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
		t.Fatalf("permission count = %d, %v", permissions, err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM iam_role`).Scan(&roles); err != nil || roles != 6 {
		t.Fatalf("role count = %d, %v", roles, err)
	}
	for _, check := range []struct {
		roleID string
		want   int
		target *int
	}{
		{"00000000-0000-0000-0000-0000000000a1", 29, &platformAdminPerms},
		{"00000000-0000-0000-0000-0000000000a2", 25, &tenantAdminPerms},
		{"00000000-0000-0000-0000-0000000000a3", 5, &orgManagerPerms},
	} {
		if err := db.QueryRow(ctx, `SELECT count(*) FROM role_permission WHERE role_id = $1`, check.roleID).Scan(check.target); err != nil {
			t.Fatal(err)
		}
		if *check.target != check.want {
			t.Fatalf("role %s permissions = %d, want %d", check.roleID, *check.target, check.want)
		}
	}
	var headSeq int64
	var headHash []byte
	if err := db.QueryRow(ctx, `SELECT seq, hash FROM audit_head WHERE singleton = TRUE`).Scan(&headSeq, &headHash); err != nil {
		t.Fatal(err)
	}
	if headSeq != 0 || string(headHash) != string(audit.GenesisHash[:]) {
		t.Fatalf("audit head = %d %x", headSeq, headHash)
	}

	// The audit append-only trigger and prune permit are part of the current schema.
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := st.InTx(ctx, func(tx *store.Store) error {
		return tx.AppendAudit(ctx, &store.AuditEntry{
			ID: uuid.New(), OccurredAt: now, ActorType: "user", ActorID: "tester",
			Action: "test.append", TargetType: "test", TargetID: "one", Outcome: "success", RequestID: "req",
		})
	}); err != nil {
		t.Fatalf("append audit: %v", err)
	}
	if _, err := db.Exec(ctx, `UPDATE audit_log SET action = 'tampered'`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("audit update error = %v", err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM audit_log`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("audit delete error = %v", err)
	}
	if pruned, err := st.PruneAudit(ctx, now.Add(time.Hour)); err != nil || pruned.Count != 1 {
		t.Fatalf("prune audit = %+v, %v", pruned, err)
	}

	// A second call must not reapply the schema, change the marker or duplicate seeds.
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("second ensure schema: %v", err)
	}
	var again time.Time
	if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state`).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if !again.Equal(initializedAt) {
		t.Fatalf("initialized_at changed: %v -> %v", initializedAt, again)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
		t.Fatalf("permission count after second call = %d, %v", permissions, err)
	}
}

func TestEnsureSchemaRejectsNonEmptyLibSQLDatabase(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		ddl  string
	}{
		{"unrelated table", `CREATE TABLE legacy_unrelated (id INTEGER PRIMARY KEY)`},
		{"partial application table", `CREATE TABLE app_tenant (id TEXT PRIMARY KEY)`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := schemaTestConfig(t)
			db, err := database.Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, tc.ddl); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			st := openSchemaStore(t, cfg)
			err = st.EnsureSchema(ctx)
			if !errors.Is(err, store.ErrIncompatibleSchema) {
				t.Fatalf("ensure schema error = %v, want ErrIncompatibleSchema", err)
			}
			if !strings.Contains(err.Error(), "数据库结构不兼容") || !strings.Contains(err.Error(), "全新的空数据库") {
				t.Fatalf("error text = %q", err)
			}
			check, err := database.Open(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer check.Close()
			var stateTables int
			if err := check.QueryRow(ctx,
				`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_state'`).Scan(&stateTables); err != nil {
				t.Fatal(err)
			}
			if stateTables != 0 {
				t.Fatal("schema_state was created despite incompatible database")
			}
			if tc.name == "unrelated table" {
				var appTables int
				if err := check.QueryRow(ctx,
					`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'app_tenant'`).Scan(&appTables); err != nil {
					t.Fatal(err)
				}
				if appTables != 0 {
					t.Fatal("schema was partially applied to incompatible database")
				}
			}
		})
	}
}

func TestEnsureSchemaConcurrentLibSQLInitialization(t *testing.T) {
	cfg := schemaTestConfig(t)
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	left, err := store.Open(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := store.Open(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, st := range []*store.Store{left, right} {
		wg.Add(1)
		go func(st *store.Store) {
			defer wg.Done()
			<-start
			errs <- st.EnsureSchema(ctx)
		}(st)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ensure schema: %v", err)
		}
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var markers, permissions, roles int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM schema_state`).Scan(&markers); err != nil || markers != 1 {
		t.Fatalf("schema_state rows = %d, %v", markers, err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
		t.Fatalf("permission count = %d, %v", permissions, err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM iam_role`).Scan(&roles); err != nil || roles != 6 {
		t.Fatalf("role count = %d, %v", roles, err)
	}
}
