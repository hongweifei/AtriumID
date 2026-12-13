//go:build integration

package store_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/migrations"
)

func migrationNames(t *testing.T, upTo string) []string {
	t.Helper()
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		t.Fatalf("read migrations: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") && entry.Name() <= upTo {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names
}

func applyMigrationFile(t *testing.T, conn *pgx.Conn, ctx context.Context, name string) {
	t.Helper()
	body, err := fs.ReadFile(migrations.FS, name)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if _, err := conn.PgConn().Exec(ctx, "BEGIN;\n"+string(body)+"\nCOMMIT;").ReadAll(); err != nil {
		t.Fatalf("apply %s: %v", name, err)
	}
}

func deterministicPlatformIdentityID(email string) uuid.UUID {
	sum := md5.Sum([]byte(store.NormalizeEmail(email)))
	h := hex.EncodeToString(sum[:])
	return uuid.MustParse(fmt.Sprintf("%s-%s-5%s-8%s-%s", h[0:8], h[8:12], h[12:15], h[16:19], h[19:31]))
}

// TestPlatformIdentityBackfill applies the pre-directory schema, inserts the same person in
// two tenants plus archived rows, then applies 0020 and verifies the deterministic backfill.
func TestPlatformIdentityBackfill(t *testing.T) {
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	schema := "platform_identity_backfill_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "SET search_path TO public")
		_, _ = conn.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	})
	if _, err := conn.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatalf("set search path: %v", err)
	}
	for _, name := range migrationNames(t, "0019_upstream_identity_tenant.sql") {
		applyMigrationFile(t, conn, ctx, name)
	}

	tenantA, tenantB := uuid.New(), uuid.New()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, tenant := range []struct {
		id   uuid.UUID
		slug string
	}{{tenantA, "backfill-a-" + uuid.NewString()[:8]}, {tenantB, "backfill-b-" + uuid.NewString()[:8]}} {
		if _, err := conn.Exec(ctx,
			`INSERT INTO app_tenant (id, slug, name, status, created_at, updated_at)
			 VALUES ($1, $2, 'Backfill', 'active', $3, $3)`, tenant.id, tenant.slug, now); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}
	insertUser := func(tenantID uuid.UUID, email, status string) uuid.UUID {
		id := uuid.New()
		if _, err := conn.Exec(ctx,
			`INSERT INTO app_user (id, tenant_id, username, email, display_name, status, password_hash,
			                       password_updated_at, created_at, updated_at, archived_at)
			 VALUES ($1, $2, $3, $4, 'Backfill User', $5, '!', now(), now(), now(),
			         CASE WHEN $5 = 'archived' THEN now() ELSE NULL END)`,
			id, tenantID, "backfill-"+uuid.NewString()[:8], email, status); err != nil {
			t.Fatalf("user %s: %v", email, err)
		}
		return id
	}
	first := insertUser(tenantA, " Alice@Example.TEST ", "active")
	second := insertUser(tenantB, "alice@example.test", "active")
	archived := insertUser(tenantA, "carol@example.test", "archived")
	placeholder := insertUser(tenantB, "ARCHIVED-deadbeef@invalid", "active")
	applyMigrationFile(t, conn, ctx, "0020_platform_identity.sql")

	var identityID uuid.UUID
	var email, status string
	if err := conn.QueryRow(ctx,
		`SELECT id, primary_email, status FROM platform_identity
		  WHERE primary_email = 'alice@example.test'`).Scan(&identityID, &email, &status); err != nil {
		t.Fatalf("identity row: %v", err)
	}
	if want := deterministicPlatformIdentityID("alice@example.test"); identityID != want {
		t.Fatalf("identity id = %s, want deterministic %s", identityID, want)
	}
	if email != "alice@example.test" || status != "active" {
		t.Fatalf("identity = %q %q", email, status)
	}
	var members int
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1`, identityID).
		Scan(&members); err != nil || members != 2 {
		t.Fatalf("live members = %d, %v", members, err)
	}
	var sources int
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1 AND link_source = 'backfill'`,
		identityID).Scan(&sources); err != nil || sources != 2 {
		t.Fatalf("backfill link sources = %d, %v", sources, err)
	}
	for _, userID := range []uuid.UUID{first, second} {
		var linked bool
		if err := conn.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM platform_identity_member WHERE platform_identity_id = $1 AND user_id = $2)`,
			identityID, userID).Scan(&linked); err != nil || !linked {
			t.Fatalf("live user %s link = %v, %v", userID, linked, err)
		}
	}
	for label, userID := range map[string]uuid.UUID{"archived": archived, "placeholder": placeholder} {
		var linked bool
		if err := conn.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM platform_identity_member WHERE user_id = $1)`, userID).Scan(&linked); err != nil {
			t.Fatalf("%s link: %v", label, err)
		}
		if linked {
			t.Fatalf("%s user was auto-linked", label)
		}
	}
	var count int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM platform_identity`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("identities = %d, %v", count, err)
	}
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM role_permission WHERE role_id = '00000000-0000-0000-0000-0000000000a1'
		    AND permission_key IN ('platform.identity.read', 'platform.identity.manage')`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("platform administrator grants = %d, %v", count, err)
	}
	if err := conn.QueryRow(ctx,
		`SELECT count(*) FROM role_permission WHERE role_id = '00000000-0000-0000-0000-0000000000a2'
		    AND permission_key LIKE 'platform.identity.%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("tenant administrator grants = %d, %v", count, err)
	}
}

func createPlatformTestUser(t *testing.T, st *store.Store, tenantID uuid.UUID, email string, at time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "platform-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Platform User", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: at, CreatedAt: at, UpdatedAt: at,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	return user
}

func TestPlatformIdentityDirectoryLifecycle(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newTenant := func(label string) *store.Tenant {
		tenant := &store.Tenant{
			ID: uuid.New(), Slug: label + "-" + uuid.NewString()[:8], Name: "平台身份测试",
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
		return tenant
	}
	tenantA, tenantB := newTenant("platform-a"), newTenant("platform-b")
	suffix := uuid.NewString()[:8]
	email := "person-" + suffix + "@example.test"
	first := createPlatformTestUser(t, st, tenantA.ID, " "+strings.ToUpper(email)+" ", now)
	second := createPlatformTestUser(t, st, tenantB.ID, email, now)

	identity, err := st.PlatformIdentityByEmail(ctx, email)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	members, err := st.PlatformIdentityMemberships(ctx, identity.ID)
	if err != nil || len(members) != 2 {
		t.Fatalf("memberships = %+v, %v", members, err)
	}
	for _, member := range members {
		if member.TenantSlug == "" || member.TenantName == "" || member.Username == "" ||
			member.Email == "" || member.UserStatus != "active" || member.LinkSource != "email" {
			t.Fatalf("membership not enriched = %+v", member)
		}
	}
	for _, user := range []*store.User{first, second} {
		linked, err := st.PlatformIdentityForUser(ctx, user.TenantID, user.ID)
		if err != nil || linked.ID != identity.ID {
			t.Fatalf("user lookup = %+v, %v", linked, err)
		}
	}

	// Pagination is ordered by identity ID and carries no tenant.
	createPlatformTestUser(t, st, tenantA.ID, "page-"+suffix+"-a@example.test", now)
	createPlatformTestUser(t, st, tenantB.ID, "page-"+suffix+"-b@example.test", now)
	seen := map[uuid.UUID]bool{}
	var after *uuid.UUID
	for pageIndex := range 4 {
		page, err := st.ListPlatformIdentities(ctx, "page-"+suffix, "active", after, 1)
		if err != nil {
			t.Fatalf("page %d: %v", pageIndex, err)
		}
		if len(page) == 0 {
			break
		}
		if seen[page[0].ID] {
			t.Fatalf("cursor repeated identity %s", page[0].ID)
		}
		seen[page[0].ID] = true
		cursor := page[0].ID
		after = &cursor
	}
	if len(seen) != 2 {
		t.Fatalf("cursor pagination saw %d identities, want 2", len(seen))
	}

	// A rename follows the canonical email only when every live member agrees.
	newEmail := "renamed-" + suffix + "@example.test"
	if err := st.UpdateUserProfile(ctx, first.ID, "第一", newEmail, now); err != nil {
		t.Fatalf("rename first: %v", err)
	}
	identity, err = st.PlatformIdentityByEmail(ctx, newEmail)
	if err == nil {
		t.Fatalf("canonical email moved while another tenant still uses the old address: %+v", identity)
	}
	identity, err = st.PlatformIdentityByEmail(ctx, email)
	if err != nil {
		t.Fatalf("canonical email lost: %v", err)
	}
	if err := st.UpdateUserProfile(ctx, second.ID, "第二", newEmail, now); err != nil {
		t.Fatalf("rename second: %v", err)
	}
	identity, err = st.PlatformIdentityByEmail(ctx, newEmail)
	if err != nil {
		t.Fatalf("canonical email did not converge: %v", err)
	}

	// A future tenant transfer must move the membership in the same statement.
	movedTenant := &store.Tenant{ID: uuid.New(), Slug: "platform-move-" + uuid.NewString()[:8], Name: "平台身份测试", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, movedTenant); err != nil {
		t.Fatalf("move tenant: %v", err)
	}
	if err := st.MoveUserTenant(ctx, second.ID, movedTenant.ID, now); err != nil {
		t.Fatalf("move user: %v", err)
	}
	members, err = st.PlatformIdentityMemberships(ctx, identity.ID)
	if err != nil {
		t.Fatalf("memberships after move: %v", err)
	}
	found := false
	for _, member := range members {
		if member.UserID == second.ID {
			found = member.TenantID == movedTenant.ID
		}
	}
	if !found {
		t.Fatalf("membership did not follow tenant move: %+v", members)
	}

	// Archiving keeps the durable directory row and the audit-relevant link.
	if err := st.SetUserStatus(ctx, first.ID, "archived", now, &now); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := st.PlatformIdentityByID(ctx, identity.ID); err != nil {
		t.Fatalf("identity removed on archive: %v", err)
	}
}

func TestPlatformIdentityMergeAndManualLinks(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "platform-merge-" + uuid.NewString()[:8], Name: "合并测试", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	suffix := uuid.NewString()[:8]
	sourceUser := createPlatformTestUser(t, st, tenant.ID, "source-"+suffix+"@example.test", now)
	targetUser := createPlatformTestUser(t, st, tenant.ID, "target-"+suffix+"@example.test", now)
	source, err := st.PlatformIdentityForUser(ctx, tenant.ID, sourceUser.ID)
	if err != nil {
		t.Fatalf("source: %v", err)
	}
	target, err := st.PlatformIdentityForUser(ctx, tenant.ID, targetUser.ID)
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	result, err := st.MergePlatformIdentities(ctx, source.ID, target.ID, now)
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	if result.MovedMembers != 1 || result.Conflicts != 0 || result.CanonicalEmail != target.PrimaryEmail {
		t.Fatalf("merge result = %+v", result)
	}
	merged, err := st.PlatformIdentityByID(ctx, source.ID)
	if err != nil || merged.Status != "merged" || merged.MergedInto == nil || *merged.MergedInto != target.ID {
		t.Fatalf("source after merge = %+v, %v", merged, err)
	}
	if _, err := st.PlatformIdentityByEmail(ctx, source.PrimaryEmail); err == nil {
		t.Fatal("merged email still resolves to a live directory row")
	}
	relinked, err := st.PlatformIdentityForUser(ctx, tenant.ID, sourceUser.ID)
	if err != nil || relinked.ID != target.ID {
		t.Fatalf("membership after merge = %+v, %v", relinked, err)
	}
	if _, err := st.MergePlatformIdentities(ctx, source.ID, target.ID, now); err != nil && err != store.ErrPlatformIdentityMerged {
		t.Fatalf("repeat merge error = %v", err)
	}

	// A manually linkable account needs a placeholder email, because directory emails are
	// auto-linked at creation. The placeholder proves link/unlink idempotency and conflict.
	manual := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "manual-" + suffix,
		Email: "archived-" + suffix + "@invalid", DisplayName: "Manual", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, manual); err != nil {
		t.Fatalf("manual user: %v", err)
	}
	linked, err := st.LinkPlatformIdentityMember(ctx, target.ID, tenant.ID, manual.ID, "manual", now)
	if err != nil || !linked {
		t.Fatalf("link = %v, %v", linked, err)
	}
	if linked, err := st.LinkPlatformIdentityMember(ctx, target.ID, tenant.ID, manual.ID, "manual", now); err != nil || linked {
		t.Fatalf("idempotent link = %v, %v", linked, err)
	}
	if _, err := st.LinkPlatformIdentityMember(ctx, source.ID, tenant.ID, manual.ID, "manual", now); err != store.ErrPlatformIdentityMembershipConflict {
		t.Fatalf("conflicting link error = %v", err)
	}
	if removed, err := st.UnlinkPlatformIdentityMember(ctx, target.ID, tenant.ID, manual.ID); err != nil || !removed {
		t.Fatalf("unlink = %v, %v", removed, err)
	}
}

func TestPlatformIdentityPermissionCatalogue(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "platform-perm-" + uuid.NewString()[:8], Name: "权限测试", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	platformAdmin := createPlatformTestUser(t, st, tenant.ID, "platform-admin-"+uuid.NewString()[:8]+"@example.test", now)
	tenantAdmin := createPlatformTestUser(t, st, tenant.ID, "tenant-admin-"+uuid.NewString()[:8]+"@example.test", now)
	for _, grant := range []struct {
		user *store.User
		key  string
	}{{platformAdmin, "platform.admin"}, {tenantAdmin, "tenant.admin"}} {
		role, err := st.RoleByKey(ctx, tenant.ID, grant.key)
		if err != nil {
			t.Fatalf("role %s: %v", grant.key, err)
		}
		if err := st.CreateBinding(ctx, &store.Binding{
			ID: uuid.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
			SubjectKind: "user", SubjectID: grant.user.ID, ScopeKind: "tenant", CreatedAt: now,
		}); err != nil {
			t.Fatalf("binding %s: %v", grant.key, err)
		}
	}
	platformPermissions, err := st.EffectivePermissions(ctx, tenant.ID, platformAdmin.ID)
	if err != nil {
		t.Fatalf("platform permissions: %v", err)
	}
	if !platformPermissions.Has("platform.identity.read") || !platformPermissions.Has("platform.identity.manage") {
		t.Fatalf("platform administrator permissions = %v", platformPermissions.Sorted())
	}
	tenantPermissions, err := st.EffectivePermissions(ctx, tenant.ID, tenantAdmin.ID)
	if err != nil {
		t.Fatalf("tenant permissions: %v", err)
	}
	for _, key := range []string{"platform.identity.read", "platform.identity.manage"} {
		if tenantPermissions.Has(key) {
			t.Fatalf("tenant administrator inherited %s", key)
		}
	}
}
