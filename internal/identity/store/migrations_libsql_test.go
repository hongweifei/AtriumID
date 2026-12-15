package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/audit"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/migrations"
)

// postgresHistoryDigest locks the deployed 0001..0025 PostgreSQL migration
// history. New migrations may be appended, but existing files must not change.
const postgresHistoryDigest = "5b8e183b1bd409d454927eddf9a69c421acfda980292956d2490e0742cd580be"

func migrationNames(t *testing.T, files fs.FS) []string {
	t.Helper()
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func TestMigrationSetsMatchAndPreservePostgresHistory(t *testing.T) {
	postgres := migrationNames(t, migrations.FS)
	libsql := migrationNames(t, migrations.LibSQL)
	if strings.Join(postgres, "\n") != strings.Join(libsql, "\n") {
		t.Fatalf("migration versions differ:\npostgres=%v\nlibsql=%v", postgres, libsql)
	}
	if len(postgres) != 25 {
		t.Fatalf("migration count = %d, want 25 (0001..0018, 0020..0026)", len(postgres))
	}

	hasher := sha256.New()
	for _, name := range postgres {
		if name == "0026_runtime_lock.sql" {
			continue
		}
		body, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		hasher.Write([]byte(name))
		hasher.Write([]byte("\n"))
		hasher.Write(body)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if digest != postgresHistoryDigest {
		t.Fatalf("PostgreSQL migration history changed: %s", digest)
	}
}

func libSQLTestConfig(t *testing.T) database.Config {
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
	base := filepath.Join(dir, ".tmp", "store-tests")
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

func TestLibSQLMigrationsStatusAndConcurrentLock(t *testing.T) {
	cfg := libSQLTestConfig(t)
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	first, err := store.Open(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := first.Migrate(ctx, migrations.For(first.Dialect())); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	status, err := first.MigrationStatus(ctx, migrations.For(first.Dialect()))
	if err != nil {
		t.Fatal(err)
	}
	if !status.SchemaInitialized || !status.UpToDate || len(status.Applied) != 25 || len(status.Pending) != 0 {
		t.Fatalf("status = %#v", status)
	}
	if err := first.Migrate(ctx, migrations.For(first.Dialect())); err != nil {
		t.Fatalf("re-migrate: %v", err)
	}

	// Two connections migrating the same fresh file must serialise on BEGIN IMMEDIATE.
	concurrentCfg := libSQLTestConfig(t)
	left, err := store.Open(ctx, concurrentCfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := store.Open(ctx, concurrentCfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	errs := make(chan error, 2)
	go func() { errs <- left.Migrate(ctx, migrations.For(left.Dialect())) }()
	go func() { errs <- right.Migrate(ctx, migrations.For(right.Dialect())) }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent migrate: %v", err)
		}
	}
	status, err = left.MigrationStatus(ctx, migrations.For(left.Dialect()))
	if err != nil || len(status.Applied) != 25 || !status.UpToDate {
		t.Fatalf("status after concurrent migrate = %#v, %v", status, err)
	}
}

func TestLibSQLSchemaSeedsConstraintsAndTriggers(t *testing.T) {
	cfg := libSQLTestConfig(t)
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	st, err := store.Open(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx, migrations.For(st.Dialect())); err != nil {
		t.Fatal(err)
	}
	db, err := database.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var roleCount, permissionCount int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM iam_role`).Scan(&roleCount); err != nil || roleCount != 6 {
		t.Fatalf("seeded roles = %d, %v", roleCount, err)
	}
	if err := db.QueryRow(ctx, `SELECT count(*) FROM permission`).Scan(&permissionCount); err != nil || permissionCount < 19 {
		t.Fatalf("seeded permissions = %d, %v", permissionCount, err)
	}
	var headSeq int64
	var headHash []byte
	if err := db.QueryRow(ctx, `SELECT seq, hash FROM audit_head WHERE singleton = TRUE`).Scan(&headSeq, &headHash); err != nil {
		t.Fatalf("audit head: %v", err)
	}
	if headSeq != 0 || string(headHash) != string(audit.GenesisHash[:]) {
		t.Fatalf("audit head = %d %x", headSeq, headHash)
	}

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
	pruned, err := st.PruneAudit(ctx, now.Add(time.Hour))
	if err != nil || pruned.Count != 1 {
		t.Fatalf("prune audit = %+v, %v", pruned, err)
	}
	if err := st.InTx(ctx, func(tx *store.Store) error {
		return tx.AppendAudit(ctx, &store.AuditEntry{
			ID: uuid.New(), OccurredAt: now, ActorType: "user", ActorID: "tester",
			Action: "test.append2", TargetType: "test", TargetID: "two", Outcome: "success", RequestID: "req",
		})
	}); err != nil {
		t.Fatalf("append audit after prune: %v", err)
	}
	if _, err := db.Exec(ctx, `DELETE FROM audit_log`); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("audit delete after prune error = %v", err)
	}

	// Moving a user's tenant must be followed by platform_identity_member.
	tenantA := &store.Tenant{ID: uuid.New(), Slug: "trigger-a-" + uuid.NewString()[:8], Name: "A", Status: "active", CreatedAt: now, UpdatedAt: now}
	tenantB := &store.Tenant{ID: uuid.New(), Slug: "trigger-b-" + uuid.NewString()[:8], Name: "B", Status: "active", CreatedAt: now, UpdatedAt: now}
	for _, tenant := range []*store.Tenant{tenantA, tenantB} {
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatal(err)
		}
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenantA.ID, Username: "move-" + uuid.NewString()[:8],
		Email: "move-" + uuid.NewString()[:8] + "@example.test", DisplayName: "Move", Status: "active",
		PasswordHash: "hash", PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE app_user SET tenant_id = $1 WHERE id = $2`, tenantB.ID, user.ID); err != nil {
		t.Fatalf("move tenant: %v", err)
	}
	var memberTenant uuid.UUID
	if err := db.QueryRow(ctx, `SELECT tenant_id FROM platform_identity_member WHERE user_id = $1`, user.ID).Scan(&memberTenant); err != nil {
		t.Fatalf("member tenant: %v", err)
	}
	if memberTenant != tenantB.ID {
		t.Fatalf("member tenant = %s, want %s", memberTenant, tenantB.ID)
	}

	// Partial unique index on the primary membership.
	unitA := &store.OrgUnit{ID: uuid.New(), TenantID: tenantB.ID, Key: "unit-a", Name: "Unit A", Path: "/a", CreatedAt: now}
	unitB := &store.OrgUnit{ID: uuid.New(), TenantID: tenantB.ID, Key: "unit-b", Name: "Unit B", Path: "/b", CreatedAt: now}
	for _, unit := range []*store.OrgUnit{unitA, unitB} {
		if err := st.CreateOrgUnit(ctx, unit); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AddMembership(ctx, user.ID, unitA.ID, true, now); err != nil {
		t.Fatal(err)
	}
	if err := st.AddMembership(ctx, user.ID, unitB.ID, true, now); !store.IsUniqueViolation(err) {
		t.Fatalf("second primary membership error = %v, want unique violation", err)
	}

	// Foreign keys are enforced on every connection.
	if _, err := db.Exec(ctx, `INSERT INTO org_unit (id, tenant_id, key, name, path, created_at)
		VALUES ($1, $2, 'orphan', 'Orphan', '/orphan', $3)`, uuid.New(), uuid.New(), now); !database.IsForeignKeyViolation(err) {
		t.Fatalf("orphan org unit error = %v, want foreign key violation", err)
	}

	// Generated search_vector keeps the case-folded body.
	if _, err := db.Exec(ctx, `INSERT INTO archive_message
		(tenant_id, room_id, event_id, sender, sent_at, body, message_type, received_at)
		VALUES ($1, '!room:test', 'event-generated', '@alice:test', $2, 'Hello Search', 'text', $2)`,
		tenantA.ID, now); err != nil {
		t.Fatalf("insert archive message: %v", err)
	}
	var searchVector string
	if err := db.QueryRow(ctx, `SELECT search_vector FROM archive_message WHERE event_id = 'event-generated'`).Scan(&searchVector); err != nil || searchVector != "hello search" {
		t.Fatalf("search_vector = %q, %v", searchVector, err)
	}

	// Consent merging exercises FOR UPDATE translation and JSON text arrays.
	client := &store.Client{
		ID: uuid.New(), TenantID: tenantB.ID, ClientID: "consent-" + uuid.NewString()[:8],
		Name: "Consent", IsPublic: true, RedirectURIs: []string{"https://example.test/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, RequirePKCE: true, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatal(err)
	}
	if err := st.GrantConsent(ctx, tenantB.ID, user.ID, client.ClientID, []string{"openid", "email"}, now); err != nil {
		t.Fatalf("grant consent: %v", err)
	}
	if err := st.GrantConsent(ctx, tenantB.ID, user.ID, client.ClientID, []string{"email", "profile"}, now.Add(time.Minute)); err != nil {
		t.Fatalf("merge consent: %v", err)
	}
	scopes, err := st.ConsentScopes(ctx, user.ID, client.ClientID)
	if err != nil || len(scopes) != 3 {
		t.Fatalf("consent scopes = %v, %v", scopes, err)
	}

	// Dead-letter upsert uses a table-qualified conflict expression and IN expansion.
	dead := &store.MatrixDeadLetter{
		EventSeq: 7, EventID: uuid.New(), TenantID: &tenantB.ID, Kind: "user.created",
		Handler: "user.provision", LastError: "first", LastFailedAt: now,
	}
	if err := st.RecordMatrixDeadLetter(ctx, dead); err != nil {
		t.Fatalf("record dead letter: %v", err)
	}
	dead.LastError = "second"
	if err := st.RecordMatrixDeadLetter(ctx, dead); err != nil {
		t.Fatalf("update dead letter: %v", err)
	}
	loaded, err := st.MatrixDeadLettersByIDs(ctx, []int64{dead.ID}, &tenantB.ID)
	if err != nil || len(loaded) != 1 || loaded[0].Attempts != 2 || loaded[0].LastError != "second" {
		t.Fatalf("dead letters = %+v, %v", loaded, err)
	}
	if empty, err := st.MatrixDeadLettersByIDs(ctx, nil, nil); err != nil || len(empty) != 0 {
		t.Fatalf("empty dead letters = %v, %v", empty, err)
	}
}

func TestLibSQLConsumerLockLease(t *testing.T) {
	cfg := libSQLTestConfig(t)
	ctx := context.Background()
	log := slog.New(slog.DiscardHandler)
	st, err := store.Open(ctx, cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Migrate(ctx, migrations.For(st.Dialect())); err != nil {
		t.Fatal(err)
	}
	name := "lease-" + uuid.NewString()[:8]
	lock, err := st.AcquireConsumerLock(ctx, name, false)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, err := st.AcquireConsumerLock(ctx, name, false); !errors.Is(err, store.ErrConsumerLocked) {
		t.Fatalf("second acquire = %v, want ErrConsumerLocked", err)
	}
	lock.Release()
	next, err := st.AcquireConsumerLock(ctx, name, false)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	next.Release()
	waitCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := st.InConsumerLockTx(waitCtx, name, true, func(tx *store.Store) error {
		_, err := tx.ConsumerCursor(ctx, name)
		return err
	}); err != nil {
		t.Fatalf("in consumer lock tx: %v", err)
	}
}
