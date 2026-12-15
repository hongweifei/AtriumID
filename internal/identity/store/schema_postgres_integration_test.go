//go:build integration

package store_test

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/database/dbtest"
)

// isolatedPostgresSchema creates a fresh PostgreSQL schema for one test and returns a
// config whose connection search_path selects it. The base connection drops the schema
// during cleanup after all stores opened later in the test have closed.
func isolatedPostgresSchema(t *testing.T) database.Config {
	t.Helper()
	baseCfg := dbtest.Config(t)
	if baseCfg.Dialect != database.DialectPostgres {
		t.Skip("isolated schema test requires PostgreSQL")
	}
	ctx := context.Background()
	base, err := database.Open(ctx, baseCfg)
	if err != nil {
		t.Fatalf("open base PostgreSQL: %v", err)
	}
	name := "atrium_it_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := base.Exec(ctx, `CREATE SCHEMA `+name); err != nil {
		_ = base.Close()
		t.Fatalf("create isolated schema: %v", err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = base.Exec(dropCtx, `DROP SCHEMA IF EXISTS `+name+` CASCADE`)
		_ = base.Close()
	})
	parsed, err := url.Parse(baseCfg.URL)
	if err != nil {
		t.Fatalf("parse PostgreSQL URL: %v", err)
	}
	query := parsed.Query()
	query.Set("search_path", name)
	parsed.RawQuery = query.Encode()
	cfg := baseCfg
	cfg.URL = parsed.String()
	return cfg
}

func openIntegratedStore(t *testing.T, cfg database.Config) *store.Store {
	t.Helper()
	st, err := store.Open(context.Background(), cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func TestEnsureSchemaPostgresFreshIdempotentFailFastAndConcurrent(t *testing.T) {
	ctx := context.Background()
	t.Run("fresh and idempotent", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("ensure schema: %v", err)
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
		var initializedAt time.Time
		if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state`).Scan(&initializedAt); err != nil || initializedAt.IsZero() {
			t.Fatalf("initialized_at = %v, %v", initializedAt, err)
		}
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
	})

	for _, tc := range []struct {
		name string
		ddl  string
	}{
		{"fail fast on unrelated table", `CREATE TABLE legacy_unrelated (id integer PRIMARY KEY)`},
		{"fail fast on partial application table", `CREATE TABLE app_tenant (id uuid PRIMARY KEY)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := isolatedPostgresSchema(t)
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
			st := openIntegratedStore(t, cfg)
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
			var stateExists bool
			if err := check.QueryRow(ctx, `SELECT to_regclass('schema_state') IS NOT NULL`).Scan(&stateExists); err != nil {
				t.Fatal(err)
			}
			if stateExists {
				t.Fatal("schema_state was created despite incompatible database")
			}
		})
	}

	t.Run("concurrent initialization", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		left := openIntegratedStore(t, cfg)
		right := openIntegratedStore(t, cfg)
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
	})
}
