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
	"github.com/atrium-platform/atrium/internal/platform/schemadiff"
	rootschema "github.com/atrium-platform/atrium/schema"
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

func postgresSchemaHash(t *testing.T) string {
	t.Helper()
	script, err := rootschema.SQL(database.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	return schemadiff.SchemaHash(script)
}

func execPostgresIntegrationSQL(t *testing.T, cfg database.Config, statements ...string) {
	t.Helper()
	ctx := context.Background()
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(ctx, statement); err != nil {
			t.Fatalf("exec %q: %v", statement, err)
		}
	}
}

func TestEnsureSchemaPostgresReconciliation(t *testing.T) {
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
		var storedHash string
		if err := db.QueryRow(ctx, `SELECT initialized_at, schema_hash FROM schema_state WHERE singleton = TRUE`).
			Scan(&initializedAt, &storedHash); err != nil || initializedAt.IsZero() {
			t.Fatalf("schema_state initialized_at=%v hash=%q err=%v", initializedAt, storedHash, err)
		}
		if storedHash != postgresSchemaHash(t) {
			t.Fatalf("schema_hash = %q, want %q", storedHash, postgresSchemaHash(t))
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("second ensure schema: %v", err)
		}
		var again time.Time
		var againHash string
		if err := db.QueryRow(ctx, `SELECT initialized_at, schema_hash FROM schema_state WHERE singleton = TRUE`).
			Scan(&again, &againHash); err != nil {
			t.Fatal(err)
		}
		if !again.Equal(initializedAt) || againHash != storedHash {
			t.Fatalf("marker changed: %v/%q -> %v/%q", initializedAt, storedHash, again, againHash)
		}
		plan, err := st.PlanSchema(ctx)
		if err != nil || !plan.UpToDate || plan.HasChanges() || plan.HasRequired() {
			t.Fatalf("plan after initialized = %+v, %v", plan, err)
		}
	})

	t.Run("additive reconciliation", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('11111111-1111-1111-1111-111111111111','acme','Acme','active',now(),now())`,
			`ALTER TABLE app_tenant DROP COLUMN brand_name`,
			`ALTER TABLE app_user DROP COLUMN locale`,
			`ALTER TABLE app_user DROP COLUMN email_verified_at`,
			`DROP INDEX auth_request_expiry_ix`,
			`DROP TRIGGER platform_identity_member_tenant_follow ON app_user`,
			`DROP TABLE saml_service_provider`,
			`CREATE OR REPLACE FUNCTION platform_identity_member_follow_user() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END; $$`,
			`CREATE TRIGGER platform_identity_member_tenant_follow BEFORE UPDATE ON app_user FOR EACH ROW WHEN (OLD.tenant_id IS DISTINCT FROM NEW.tenant_id) EXECUTE FUNCTION platform_identity_member_follow_user()`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		var initializedBefore time.Time
		if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state WHERE singleton = TRUE`).Scan(&initializedBefore); err != nil {
			t.Fatal(err)
		}
		db.Close()

		plan, err := st.PlanSchema(ctx)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("plan = %+v", plan)
		}
		want := []struct {
			kind   schemadiff.ActionKind
			object string
		}{
			{schemadiff.ActionCreateTable, "saml_service_provider"},
			{schemadiff.ActionAddColumn, "app_tenant.brand_name"},
			{schemadiff.ActionAddColumn, "app_user.locale"},
			{schemadiff.ActionAddColumn, "app_user.email_verified_at"},
			{schemadiff.ActionCreateIndex, "auth_request_expiry_ix"},
			{schemadiff.ActionReplaceFunction, "platform_identity_member_follow_user"},
			{schemadiff.ActionReplaceTrigger, "platform_identity_member_tenant_follow"},
		}
		present := map[string]bool{}
		for _, action := range plan.Actions {
			present[string(action.Kind)+"|"+action.Object] = true
		}
		for _, wanted := range want {
			if !present[string(wanted.kind)+"|"+wanted.object] {
				t.Fatalf("missing action %s %s; actions=%+v", wanted.kind, wanted.object, plan.Actions)
			}
		}
		if len(plan.Seeds) == 0 {
			t.Fatal("plan has no idempotent seed statements")
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("reconcile additive schema: %v", err)
		}
		db, err = database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var tenantName, brandName, storedHash string
		if err := db.QueryRow(ctx,
			`SELECT t.name, t.brand_name, s.schema_hash FROM app_tenant t, schema_state s
			  WHERE t.id = '11111111-1111-1111-1111-111111111111' AND s.singleton = TRUE`).
			Scan(&tenantName, &brandName, &storedHash); err != nil {
			t.Fatalf("existing tenant after reconcile: %v", err)
		}
		if tenantName != "Acme" || brandName != "" {
			t.Fatalf("tenant = %q brand_name = %q", tenantName, brandName)
		}
		if storedHash != postgresSchemaHash(t) {
			t.Fatalf("schema_hash = %q, want %q", storedHash, postgresSchemaHash(t))
		}
		var initializedAfter time.Time
		if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state WHERE singleton = TRUE`).Scan(&initializedAfter); err != nil {
			t.Fatal(err)
		}
		if !initializedAfter.Equal(initializedBefore) {
			t.Fatalf("initialized_at changed: %v -> %v", initializedBefore, initializedAfter)
		}
		var appUserColumns int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='app_user' AND column_name IN ('locale','email_verified_at')`).Scan(&appUserColumns); err != nil || appUserColumns != 2 {
			t.Fatalf("app_user restored columns = %d, %v", appUserColumns, err)
		}
		var localeCheck int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conrelid='app_user'::regclass AND contype='c' AND pg_get_constraintdef(oid) LIKE '%locale%'`).Scan(&localeCheck); err != nil || localeCheck != 1 {
			t.Fatalf("app_user locale check constraints = %d, %v", localeCheck, err)
		}
		var hasTable bool
		if err := db.QueryRow(ctx, `SELECT to_regclass('saml_service_provider') IS NOT NULL`).Scan(&hasTable); err != nil || !hasTable {
			t.Fatalf("saml_service_provider exists = %v, %v", hasTable, err)
		}
		var indexCount int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='auth_request_expiry_ix'`).Scan(&indexCount); err != nil || indexCount != 1 {
			t.Fatalf("auth_request_expiry_ix count = %d, %v", indexCount, err)
		}
		var triggerDef, functionDef string
		if err := db.QueryRow(ctx, `SELECT pg_get_triggerdef(tg.oid) FROM pg_trigger tg JOIN pg_class c ON c.oid=tg.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND tg.tgname='platform_identity_member_tenant_follow' AND c.relname='app_user'`).Scan(&triggerDef); err != nil || !strings.Contains(triggerDef, "AFTER UPDATE OF tenant_id") {
			t.Fatalf("trigger def = %q, %v", triggerDef, err)
		}
		if err := db.QueryRow(ctx, `SELECT p.prosrc FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=current_schema() AND p.proname='platform_identity_member_follow_user'`).Scan(&functionDef); err != nil || !strings.Contains(functionDef, "UPDATE platform_identity_member") {
			t.Fatalf("function body = %q, %v", functionDef, err)
		}
		plan, err = st.PlanSchema(ctx)
		if err != nil || !plan.UpToDate {
			t.Fatalf("plan after reconcile = %+v, %v", plan, err)
		}
	})

	t.Run("missing function and trigger", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`DROP TRIGGER platform_identity_member_tenant_follow ON app_user`,
			`DROP FUNCTION platform_identity_member_follow_user()`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		plan, err := st.PlanSchema(ctx)
		if err != nil || plan.HasRequired() {
			t.Fatalf("missing function plan = %+v, %v", plan, err)
		}
		present := map[string]bool{}
		for _, action := range plan.Actions {
			present[string(action.Kind)+"|"+action.Object] = true
		}
		if !present[string(schemadiff.ActionCreateFunction)+"|platform_identity_member_follow_user"] {
			t.Fatalf("missing function not planned: %+v", plan.Actions)
		}
		if !present[string(schemadiff.ActionCreateTrigger)+"|platform_identity_member_tenant_follow"] {
			t.Fatalf("missing trigger not planned: %+v", plan.Actions)
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("recreate missing function and trigger: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var functions, triggers int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=current_schema() AND p.proname='platform_identity_member_follow_user'`).Scan(&functions); err != nil || functions != 1 {
			t.Fatalf("function count = %d, %v", functions, err)
		}
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_trigger tg JOIN pg_class c ON c.oid=tg.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND tg.tgname='platform_identity_member_tenant_follow'`).Scan(&triggers); err != nil || triggers != 1 {
			t.Fatalf("trigger count = %d, %v", triggers, err)
		}
		plan, err = st.PlanSchema(ctx)
		if err != nil || !plan.UpToDate {
			t.Fatalf("plan after function recreation = %+v, %v", plan, err)
		}
	})

	t.Run("older schema without marker", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('22222222-2222-2222-2222-222222222222','older','Older','active',now(),now())`,
			`ALTER TABLE app_tenant DROP COLUMN brand_name`,
			`DROP INDEX auth_request_expiry_ix`,
			`DROP TRIGGER platform_identity_member_tenant_follow ON app_user`,
			`DROP TABLE saml_service_provider`,
			`DROP TABLE schema_state`,
		)
		plan, err := st.PlanSchema(ctx)
		if err != nil || plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("older schema plan = %+v, %v", plan, err)
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("reconcile older schema: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var storedHash, name string
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&storedHash); err != nil || storedHash != postgresSchemaHash(t) {
			t.Fatalf("marker hash = %q, %v", storedHash, err)
		}
		if err := db.QueryRow(ctx, `SELECT name FROM app_tenant WHERE id = '22222222-2222-2222-2222-222222222222'`).Scan(&name); err != nil || name != "Older" {
			t.Fatalf("older tenant = %q, %v", name, err)
		}
		var permissions int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
			t.Fatalf("permissions = %d, %v", permissions, err)
		}
		plan, err = st.PlanSchema(ctx)
		if err != nil || !plan.UpToDate {
			t.Fatalf("plan after older reconcile = %+v, %v", plan, err)
		}
	})

	t.Run("current marker without hash column", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('66666666-6666-6666-6666-666666666666','marked','Marked','active',now(),now())`,
			`ALTER TABLE schema_state DROP COLUMN schema_hash`,
		)
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		var initializedBefore time.Time
		if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state WHERE singleton = TRUE`).Scan(&initializedBefore); err != nil {
			t.Fatal(err)
		}
		db.Close()
		plan, err := st.PlanSchema(ctx)
		if err != nil || plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("marked schema plan = %+v, %v", plan, err)
		}
		found := false
		for _, action := range plan.Actions {
			if action.Kind == schemadiff.ActionAddColumn && action.Object == "schema_state.schema_hash" {
				found = true
			}
		}
		if !found {
			t.Fatalf("plan did not add schema_state.schema_hash: %+v", plan.Actions)
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("reconcile marked schema: %v", err)
		}
		db, err = database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var initializedAfter time.Time
		var hash, name string
		if err := db.QueryRow(ctx, `SELECT s.initialized_at, s.schema_hash, t.name FROM schema_state s, app_tenant t WHERE s.singleton = TRUE AND t.id = '66666666-6666-6666-6666-666666666666'`).
			Scan(&initializedAfter, &hash, &name); err != nil {
			t.Fatal(err)
		}
		if !initializedAfter.Equal(initializedBefore) || hash != postgresSchemaHash(t) || name != "Marked" {
			t.Fatalf("marked state after reconcile: initialized=%v hash=%q name=%q", initializedAfter, hash, name)
		}
	})

	t.Run("unrelated non-empty schema", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		execPostgresIntegrationSQL(t, cfg,
			`CREATE TABLE legacy_unrelated (id integer PRIMARY KEY, note text)`,
			`INSERT INTO legacy_unrelated (id, note) VALUES (1, 'keep me')`)
		st := openIntegratedStore(t, cfg)
		plan, err := st.PlanSchema(ctx)
		if err != nil || plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("unrelated plan = %+v, %v", plan, err)
		}
		if !strings.Contains(strings.Join(plan.Notes, "\n"), "legacy_unrelated") {
			t.Fatalf("extra table note missing: %+v", plan.Notes)
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("adopt unrelated schema: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var note string
		if err := db.QueryRow(ctx, `SELECT note FROM legacy_unrelated WHERE id = 1`).Scan(&note); err != nil || note != "keep me" {
			t.Fatalf("legacy row = %q, %v", note, err)
		}
		var permissions, roles int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
			t.Fatalf("permissions = %d, %v", permissions, err)
		}
		if err := db.QueryRow(ctx, `SELECT count(*) FROM iam_role`).Scan(&roles); err != nil || roles != 6 {
			t.Fatalf("roles = %d, %v", roles, err)
		}
		var marker string
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&marker); err != nil || marker != postgresSchemaHash(t) {
			t.Fatalf("marker = %q, %v", marker, err)
		}
		plan, err = st.PlanSchema(ctx)
		if err != nil || !plan.UpToDate {
			t.Fatalf("plan after unrelated reconcile = %+v, %v", plan, err)
		}
	})
}

func TestEnsureSchemaPostgresDestructiveAndConcurrent(t *testing.T) {
	ctx := context.Background()
	t.Run("extra column fail fast without partial apply", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('33333333-3333-3333-3333-333333333333','extra','Extra','active',now(),now())`,
			`ALTER TABLE app_tenant ADD COLUMN legacy_extra text`,
			`DROP INDEX auth_request_expiry_ix`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		plan, err := st.PlanSchema(ctx)
		if err != nil || !plan.HasRequired() {
			t.Fatalf("plan = %+v, %v", plan, err)
		}
		err = st.EnsureSchema(ctx)
		if !errors.Is(err, store.ErrSchemaConflict) {
			t.Fatalf("error = %v, want ErrSchemaConflict", err)
		}
		if !strings.Contains(err.Error(), "DROP COLUMN") || !strings.Contains(err.Error(), "legacy_extra") {
			t.Fatalf("error lacks concrete drop operation: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var hash, name string
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash); err != nil || hash != "stale" {
			t.Fatalf("schema_hash = %q, %v", hash, err)
		}
		if err := db.QueryRow(ctx, `SELECT name FROM app_tenant WHERE id = '33333333-3333-3333-3333-333333333333'`).Scan(&name); err != nil || name != "Extra" {
			t.Fatalf("tenant = %q, %v", name, err)
		}
		var legacyColumns int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='app_tenant' AND column_name='legacy_extra'`).Scan(&legacyColumns); err != nil || legacyColumns != 1 {
			t.Fatalf("legacy_extra columns = %d, %v", legacyColumns, err)
		}
		var indexCount int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND c.relname='auth_request_expiry_ix'`).Scan(&indexCount); err != nil || indexCount != 0 {
			t.Fatalf("safe index action was partially applied: count=%d, %v", indexCount, err)
		}
	})

	t.Run("incompatible column type fail fast", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		st := openIntegratedStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`ALTER TABLE app_tenant ALTER COLUMN brand_color DROP DEFAULT, ALTER COLUMN brand_color TYPE integer USING 0`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		err := st.EnsureSchema(ctx)
		if !errors.Is(err, store.ErrSchemaConflict) {
			t.Fatalf("error = %v, want ErrSchemaConflict", err)
		}
		if !strings.Contains(err.Error(), "brand_color") || !strings.Contains(err.Error(), "TYPE text") {
			t.Fatalf("error lacks type change detail: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var dataType, hash string
		if err := db.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='app_tenant' AND column_name='brand_color'`).Scan(&dataType); err != nil || dataType != "integer" {
			t.Fatalf("brand_color type = %q, %v", dataType, err)
		}
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash); err != nil || hash != "stale" {
			t.Fatalf("schema_hash = %q, %v", hash, err)
		}
	})

	t.Run("concurrent fresh initialization", func(t *testing.T) {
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

	t.Run("concurrent reconciliation", func(t *testing.T) {
		cfg := isolatedPostgresSchema(t)
		setup := openIntegratedStore(t, cfg)
		if err := setup.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execPostgresIntegrationSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('55555555-5555-5555-5555-555555555555','concurrent','Concurrent','active',now(),now())`,
			`ALTER TABLE app_tenant DROP COLUMN brand_name`,
			`DROP TRIGGER platform_identity_member_tenant_follow ON app_user`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		setup.Close()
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
				t.Fatalf("concurrent reconciliation: %v", err)
			}
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var hash, brandName, tenantName string
		if err := db.QueryRow(ctx,
			`SELECT s.schema_hash, t.brand_name, t.name FROM schema_state s, app_tenant t
			  WHERE s.singleton = TRUE AND t.id = '55555555-5555-5555-5555-555555555555'`).
			Scan(&hash, &brandName, &tenantName); err != nil {
			t.Fatal(err)
		}
		if hash != postgresSchemaHash(t) || brandName != "" || tenantName != "Concurrent" {
			t.Fatalf("reconciled state hash=%q brand=%q name=%q", hash, brandName, tenantName)
		}
		var triggerCount int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pg_trigger tg JOIN pg_class c ON c.oid=tg.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=current_schema() AND tg.tgname='platform_identity_member_tenant_follow'`).Scan(&triggerCount); err != nil || triggerCount != 1 {
			t.Fatalf("trigger count = %d, %v", triggerCount, err)
		}
	})
}
