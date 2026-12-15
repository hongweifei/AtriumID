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
	"github.com/atrium-platform/atrium/internal/platform/schemadiff"
	rootSchema "github.com/atrium-platform/atrium/schema"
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

func execSchemaTestSQL(t *testing.T, cfg database.Config, statements ...string) {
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

func libSQLSchemaHash(t *testing.T) string {
	t.Helper()
	script, err := rootSchema.SQL(database.DialectLibSQL)
	if err != nil {
		t.Fatal(err)
	}
	return schemadiff.SchemaHash(script)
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
	var storedHash string
	if err := db.QueryRow(ctx, `SELECT initialized_at, schema_hash FROM schema_state`).Scan(&initializedAt, &storedHash); err != nil || initializedAt.IsZero() {
		t.Fatalf("schema_state = %v %q, %v", initializedAt, storedHash, err)
	}
	if storedHash != libSQLSchemaHash(t) {
		t.Fatalf("schema_hash = %q, want %q", storedHash, libSQLSchemaHash(t))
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
	var againHash string
	if err := db.QueryRow(ctx, `SELECT initialized_at, schema_hash FROM schema_state`).Scan(&again, &againHash); err != nil {
		t.Fatal(err)
	}
	if !again.Equal(initializedAt) || againHash != storedHash {
		t.Fatalf("marker changed: %v/%q -> %v/%q", initializedAt, storedHash, again, againHash)
	}
	plan, err := st.PlanSchema(ctx)
	if err != nil || !plan.UpToDate || plan.HasChanges() || plan.HasRequired() {
		t.Fatalf("plan after initialized = %+v, %v", plan, err)
	}
}

func TestEnsureSchemaReconcileAdditiveLibSQL(t *testing.T) {
	cfg := schemaTestConfig(t)
	ctx := context.Background()
	st := openSchemaStore(t, cfg)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	execSchemaTestSQL(t, cfg,
		`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('11111111-1111-1111-1111-111111111111','acme','Acme','active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
		`ALTER TABLE app_tenant DROP COLUMN brand_name`,
		`ALTER TABLE app_tenant DROP COLUMN locale`,
		`ALTER TABLE app_user DROP COLUMN email_verified_at`,
		`DROP INDEX auth_request_expiry_ix`,
		`DROP TRIGGER platform_identity_member_tenant_follow`,
		`DROP TABLE saml_service_provider`,
		`UPDATE schema_state SET schema_hash = 'stale'`,
	)
	var initializedBefore time.Time
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state`).Scan(&initializedBefore); err != nil {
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
	wantActions := []struct {
		kind   schemadiff.ActionKind
		object string
	}{
		{schemadiff.ActionCreateTable, "saml_service_provider"},
		{schemadiff.ActionAddColumn, "app_tenant.brand_name"},
		{schemadiff.ActionAddColumn, "app_tenant.locale"},
		{schemadiff.ActionAddColumn, "app_user.email_verified_at"},
		{schemadiff.ActionCreateIndex, "auth_request_expiry_ix"},
		{schemadiff.ActionCreateTrigger, "platform_identity_member_tenant_follow"},
	}
	present := map[string]bool{}
	for _, action := range plan.Actions {
		present[string(action.Kind)+"|"+action.Object] = true
	}
	for _, wanted := range wantActions {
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
	var brandName, tenantName, storedHash string
	if err := db.QueryRow(ctx,
		`SELECT t.name, t.brand_name, t.locale, s.schema_hash FROM app_tenant t, schema_state s WHERE t.id = '11111111-1111-1111-1111-111111111111' AND s.singleton = TRUE`).
		Scan(&tenantName, &brandName, new(string), &storedHash); err != nil {
		t.Fatalf("existing tenant after reconcile: %v", err)
	}
	if tenantName != "Acme" || brandName != "" {
		t.Fatalf("tenant = %q brand_name = %q", tenantName, brandName)
	}
	var locale string
	if err := db.QueryRow(ctx, `SELECT locale FROM app_tenant WHERE id = '11111111-1111-1111-1111-111111111111'`).Scan(&locale); err != nil || locale != "zh-CN" {
		t.Fatalf("locale = %q, %v", locale, err)
	}
	var nullableColumns int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM pragma_table_info('app_user') WHERE name = 'email_verified_at'`).Scan(&nullableColumns); err != nil || nullableColumns != 1 {
		t.Fatalf("email_verified_at column count = %d, %v", nullableColumns, err)
	}
	if storedHash != libSQLSchemaHash(t) {
		t.Fatalf("schema_hash = %q, want %q", storedHash, libSQLSchemaHash(t))
	}
	var initializedAfter time.Time
	if err := db.QueryRow(ctx, `SELECT initialized_at FROM schema_state WHERE singleton = TRUE`).Scan(&initializedAfter); err != nil {
		t.Fatal(err)
	}
	if !initializedAfter.Equal(initializedBefore) {
		t.Fatalf("initialized_at changed: %v -> %v", initializedBefore, initializedAfter)
	}
	for _, query := range []string{
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'saml_service_provider'`,
		`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'auth_request_expiry_ix'`,
		`SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'platform_identity_member_tenant_follow'`,
	} {
		var count int
		if err := db.QueryRow(ctx, query).Scan(&count); err != nil || count != 1 {
			t.Fatalf("%s = %d, %v", query, count, err)
		}
	}
	plan, err = st.PlanSchema(ctx)
	if err != nil || !plan.UpToDate {
		t.Fatalf("plan after reconcile = %+v, %v", plan, err)
	}
}

func TestEnsureSchemaAdoptsOlderAndUnknownLibSQLDatabases(t *testing.T) {
	t.Run("older schema without marker", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		ctx := context.Background()
		st := openSchemaStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execSchemaTestSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('22222222-2222-2222-2222-222222222222','older','Older','active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
			`ALTER TABLE app_tenant DROP COLUMN brand_name`,
			`DROP INDEX auth_request_expiry_ix`,
			`DROP TRIGGER platform_identity_member_tenant_follow`,
			`DROP TABLE saml_service_provider`,
			`DROP TABLE schema_state`,
		)
		plan, err := st.PlanSchema(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("older schema plan = %+v", plan)
		}
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatalf("reconcile older schema: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var hash string
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash); err != nil || hash != libSQLSchemaHash(t) {
			t.Fatalf("marker hash = %q, %v", hash, err)
		}
		var name string
		if err := db.QueryRow(ctx, `SELECT name FROM app_tenant WHERE id = '22222222-2222-2222-2222-222222222222'`).Scan(&name); err != nil || name != "Older" {
			t.Fatalf("older tenant = %q, %v", name, err)
		}
		// schema_state itself is a new table; the seed reconciliation must still restore
		// the idempotent built-in rows exactly once.
		var permissions int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
			t.Fatalf("permissions = %d, %v", permissions, err)
		}
	})

	t.Run("current marker without hash column", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		ctx := context.Background()
		st := openSchemaStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execSchemaTestSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('66666666-6666-6666-6666-666666666666','marked','Marked','active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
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
		if !initializedAfter.Equal(initializedBefore) || hash != libSQLSchemaHash(t) || name != "Marked" {
			t.Fatalf("marked state after reconcile: initialized=%v hash=%q name=%q", initializedAfter, hash, name)
		}
	})

	t.Run("unrelated non-empty database", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		ctx := context.Background()
		execSchemaTestSQL(t, cfg,
			`CREATE TABLE legacy_unrelated (id INTEGER PRIMARY KEY, note TEXT)`,
			`INSERT INTO legacy_unrelated (id, note) VALUES (1, 'keep me')`)
		st := openSchemaStore(t, cfg)
		plan, err := st.PlanSchema(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if plan.UpToDate || plan.Initialize || plan.HasRequired() {
			t.Fatalf("unrelated schema plan = %+v", plan)
		}
		if !strings.Contains(strings.Join(plan.Notes, "\n"), "legacy_unrelated") {
			t.Fatalf("extra table not reported: %+v", plan.Notes)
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
		var permissions int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissions); err != nil || permissions != 29 {
			t.Fatalf("permissions = %d, %v", permissions, err)
		}
	})
}

func TestEnsureSchemaReconcileChangedTriggerLibSQL(t *testing.T) {
	cfg := schemaTestConfig(t)
	ctx := context.Background()
	st := openSchemaStore(t, cfg)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	execSchemaTestSQL(t, cfg,
		`DROP TRIGGER platform_identity_member_tenant_follow`,
		`CREATE TRIGGER platform_identity_member_tenant_follow AFTER UPDATE OF tenant_id ON app_user FOR EACH ROW WHEN OLD.tenant_id IS NEW.tenant_id BEGIN SELECT 1; END`,
		`UPDATE schema_state SET schema_hash = 'stale'`,
	)
	plan, err := st.PlanSchema(ctx)
	if err != nil || plan.HasRequired() {
		t.Fatalf("changed trigger plan = %+v, %v", plan, err)
	}
	found := false
	for _, action := range plan.Actions {
		if action.Kind == schemadiff.ActionReplaceTrigger && action.Object == "platform_identity_member_tenant_follow" {
			found = true
		}
	}
	if !found {
		t.Fatalf("changed trigger was not planned for recreation: %+v", plan.Actions)
	}
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("recreate changed trigger: %v", err)
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var triggerSQL string
	if err := db.QueryRow(ctx, `SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'platform_identity_member_tenant_follow'`).Scan(&triggerSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(triggerSQL, "IS NOT NEW.tenant_id") || strings.Contains(triggerSQL, "IS NEW.tenant_id") {
		t.Fatalf("trigger was not restored: %s", triggerSQL)
	}
	plan, err = st.PlanSchema(ctx)
	if err != nil || !plan.UpToDate {
		t.Fatalf("plan after trigger recreation = %+v, %v", plan, err)
	}
}

func TestEnsureSchemaRejectsDestructiveLibSQLDifferences(t *testing.T) {
	t.Run("extra column", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		ctx := context.Background()
		st := openSchemaStore(t, cfg)
		if err := st.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execSchemaTestSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('33333333-3333-3333-3333-333333333333','extra','Extra','active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
			`ALTER TABLE app_tenant ADD COLUMN legacy_extra TEXT`,
			`DROP INDEX auth_request_expiry_ix`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		plan, err := st.PlanSchema(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !plan.HasRequired() {
			t.Fatalf("plan has no required ops: %+v", plan)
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
		var hash, tenantName string
		if err := db.QueryRow(ctx, `SELECT schema_hash FROM schema_state WHERE singleton = TRUE`).Scan(&hash); err != nil || hash != "stale" {
			t.Fatalf("schema_hash = %q, %v (must stay stale)", hash, err)
		}
		if err := db.QueryRow(ctx, `SELECT name FROM app_tenant WHERE id = '33333333-3333-3333-3333-333333333333'`).Scan(&tenantName); err != nil || tenantName != "Extra" {
			t.Fatalf("tenant = %q, %v", tenantName, err)
		}
		var extraColumns, missingIndex int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM pragma_table_info('app_tenant') WHERE name = 'legacy_extra'`).Scan(&extraColumns); err != nil || extraColumns != 1 {
			t.Fatalf("legacy_extra columns = %d, %v", extraColumns, err)
		}
		if err := db.QueryRow(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'auth_request_expiry_ix'`).Scan(&missingIndex); err != nil || missingIndex != 0 {
			t.Fatalf("safe index action was partially applied: count=%d, %v", missingIndex, err)
		}
	})

	t.Run("incompatible column type", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		ctx := context.Background()
		execSchemaTestSQL(t, cfg,
			`CREATE TABLE app_tenant (
				id TEXT PRIMARY KEY,
				slug TEXT NOT NULL UNIQUE,
				name INTEGER,
				status TEXT NOT NULL,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('44444444-4444-4444-4444-444444444444','badtype',42,'active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
		)
		st := openSchemaStore(t, cfg)
		err := st.EnsureSchema(ctx)
		if !errors.Is(err, store.ErrSchemaConflict) {
			t.Fatalf("error = %v, want ErrSchemaConflict", err)
		}
		if !strings.Contains(err.Error(), "类型不兼容") || !strings.Contains(err.Error(), "name") {
			t.Fatalf("error lacks type operation details: %v", err)
		}
		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var nameType string
		var rowCount, otherTables int
		if err := db.QueryRow(ctx, `SELECT type FROM pragma_table_info('app_tenant') WHERE name = 'name'`).Scan(&nameType); err != nil || !strings.EqualFold(nameType, "INTEGER") {
			t.Fatalf("name type = %q, %v", nameType, err)
		}
		if err := db.QueryRow(ctx, `SELECT count(*) FROM app_tenant`).Scan(&rowCount); err != nil || rowCount != 1 {
			t.Fatalf("row count = %d, %v", rowCount, err)
		}
		if err := db.QueryRow(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'saml_service_provider'`).Scan(&otherTables); err != nil || otherTables != 0 {
			t.Fatalf("safe table action partially applied: count=%d, %v", otherTables, err)
		}
	})
}

func TestEnsureSchemaConcurrentLibSQL(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	t.Run("fresh initialization", func(t *testing.T) {
		cfg := schemaTestConfig(t)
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
	})

	t.Run("reconciliation", func(t *testing.T) {
		cfg := schemaTestConfig(t)
		setup := openSchemaStore(t, cfg)
		if err := setup.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
		execSchemaTestSQL(t, cfg,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at) VALUES ('55555555-5555-5555-5555-555555555555','concurrent','Concurrent','active','2026-01-01T00:00:00.000000Z','2026-01-01T00:00:00.000000Z')`,
			`ALTER TABLE app_tenant DROP COLUMN brand_name`,
			`DROP TRIGGER platform_identity_member_tenant_follow`,
			`UPDATE schema_state SET schema_hash = 'stale'`,
		)
		// Close the setup store before opening the concurrent stores so the only writers
		// are the two reconcilers.
		setup.Close()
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
			`SELECT s.schema_hash, t.brand_name, t.name FROM schema_state s, app_tenant t WHERE s.singleton = TRUE AND t.id = '55555555-5555-5555-5555-555555555555'`).
			Scan(&hash, &brandName, &tenantName); err != nil {
			t.Fatal(err)
		}
		if hash != libSQLSchemaHash(t) || brandName != "" || tenantName != "Concurrent" {
			t.Fatalf("reconciled state hash=%q brand=%q name=%q", hash, brandName, tenantName)
		}
		var triggers int
		if err := db.QueryRow(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'platform_identity_member_tenant_follow'`).Scan(&triggers); err != nil || triggers != 1 {
			t.Fatalf("trigger count = %d, %v", triggers, err)
		}
	})
}
