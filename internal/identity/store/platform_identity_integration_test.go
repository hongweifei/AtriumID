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
	st.SetEmailLinkPolicy(store.EmailLinkAll)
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

func createPlatformTestUserState(t *testing.T, st *store.Store, tenantID uuid.UUID, email string, verified bool, at time.Time) *store.User {
	t.Helper()
	var verifiedAt *time.Time
	if verified {
		verifiedAt = &at
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "policy-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Policy User", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: at, CreatedAt: at, UpdatedAt: at, EmailVerifiedAt: verifiedAt,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user %s: %v", email, err)
	}
	return user
}

func platformPolicyTenant(t *testing.T, st *store.Store, label string, at time.Time) *store.Tenant {
	t.Helper()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: label + "-" + uuid.NewString()[:8], Name: "策略测试",
		Status: "active", CreatedAt: at, UpdatedAt: at,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	return tenant
}

func TestPlatformEmailLinkPolicies(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := platformPolicyTenant(t, st, "policy-a", now)
	tenantB := platformPolicyTenant(t, st, "policy-b", now)
	suffix := uuid.NewString()[:8]

	// all links both accounts to one row even when neither email is verified.
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	allEmail := "all-" + suffix + "@example.test"
	allA := createPlatformTestUserState(t, st, tenantA.ID, allEmail, false, now)
	allB := createPlatformTestUserState(t, st, tenantB.ID, allEmail, false, now)
	allIdentity, err := st.PlatformIdentityForUser(ctx, tenantA.ID, allA.ID)
	if err != nil {
		t.Fatalf("all identity: %v", err)
	}
	otherAll, err := st.PlatformIdentityForUser(ctx, tenantB.ID, allB.ID)
	if err != nil || otherAll.ID != allIdentity.ID {
		t.Fatalf("all policy identities = %+v, %v; want shared %s", otherAll, err, allIdentity.ID)
	}

	// verified leaves unverified accounts on separate placeholder rows even with the same
	// email, so an unverified account is never left without an identity.
	st.SetEmailLinkPolicy(store.EmailLinkVerified)
	pendingEmail := "pending-" + suffix + "@example.test"
	pendingA := createPlatformTestUserState(t, st, tenantA.ID, pendingEmail, false, now)
	pendingB := createPlatformTestUserState(t, st, tenantB.ID, pendingEmail, false, now)
	pendingIdentityA, err := st.PlatformIdentityForUser(ctx, tenantA.ID, pendingA.ID)
	if err != nil {
		t.Fatalf("pending identity A: %v", err)
	}
	pendingIdentityB, err := st.PlatformIdentityForUser(ctx, tenantB.ID, pendingB.ID)
	if err != nil {
		t.Fatalf("pending identity B: %v", err)
	}
	if pendingIdentityA.ID == pendingIdentityB.ID {
		t.Fatalf("unverified accounts shared one identity: %s", pendingIdentityA.ID)
	}
	duplicates, err := st.PlatformIdentitiesByEmail(ctx, pendingEmail)
	if err != nil || len(duplicates) != 2 {
		t.Fatalf("duplicate email rows = %d, %v; want 2", len(duplicates), err)
	}

	// A verified account joins the established row for its email.
	verifiedEmail := "verified-" + suffix + "@example.test"
	verifiedA := createPlatformTestUserState(t, st, tenantA.ID, verifiedEmail, true, now)
	verifiedB := createPlatformTestUserState(t, st, tenantB.ID, verifiedEmail, true, now)
	verifiedIdentity, err := st.PlatformIdentityForUser(ctx, tenantA.ID, verifiedA.ID)
	if err != nil {
		t.Fatalf("verified identity: %v", err)
	}
	joined, err := st.PlatformIdentityForUser(ctx, tenantB.ID, verifiedB.ID)
	if err != nil || joined.ID != verifiedIdentity.ID {
		t.Fatalf("verified policy identity = %+v, %v; want %s", joined, err, verifiedIdentity.ID)
	}

	// manual never joins by email: every account owns a fresh row.
	st.SetEmailLinkPolicy(store.EmailLinkManual)
	manualEmail := "manual-" + suffix + "@example.test"
	manualA := createPlatformTestUserState(t, st, tenantA.ID, manualEmail, true, now)
	manualB := createPlatformTestUserState(t, st, tenantB.ID, manualEmail, true, now)
	manualIdentityA, err := st.PlatformIdentityForUser(ctx, tenantA.ID, manualA.ID)
	if err != nil {
		t.Fatalf("manual identity A: %v", err)
	}
	manualIdentityB, err := st.PlatformIdentityForUser(ctx, tenantB.ID, manualB.ID)
	if err != nil || manualIdentityB.ID == manualIdentityA.ID {
		t.Fatalf("manual policy identities = %+v, %v", manualIdentityB, err)
	}
}

func TestPlatformEmailVerificationMergeAndProfileChange(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkVerified)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := platformPolicyTenant(t, st, "verify-a", now)
	tenantB := platformPolicyTenant(t, st, "verify-b", now)
	suffix := uuid.NewString()[:8]
	email := "merge-" + suffix + "@example.test"

	established := createPlatformTestUserState(t, st, tenantA.ID, email, true, now)
	canonical, err := st.PlatformIdentityForUser(ctx, tenantA.ID, established.ID)
	if err != nil {
		t.Fatalf("established identity: %v", err)
	}
	pending := createPlatformTestUserState(t, st, tenantB.ID, email, false, now)
	placeholder, err := st.PlatformIdentityForUser(ctx, tenantB.ID, pending.ID)
	if err != nil {
		t.Fatalf("placeholder identity: %v", err)
	}
	if placeholder.ID == canonical.ID {
		t.Fatal("unverified account joined the established identity before verification")
	}

	if err := st.SetUserEmailVerified(ctx, pending.ID, now); err != nil {
		t.Fatalf("mark verified: %v", err)
	}
	confirmation, err := st.ConfirmPlatformIdentityEmail(ctx, pending.ID, email, now)
	if err != nil {
		t.Fatalf("confirm email: %v", err)
	}
	if !confirmation.Changed || confirmation.CanonicalID != canonical.ID || len(confirmation.MergedIDs) != 1 ||
		confirmation.MovedMemberships != 1 {
		t.Fatalf("confirmation = %+v", confirmation)
	}
	merged, err := st.PlatformIdentityByID(ctx, placeholder.ID)
	if err != nil || merged.Status != "merged" || merged.MergedInto == nil || *merged.MergedInto != canonical.ID {
		t.Fatalf("placeholder after merge = %+v, %v", merged, err)
	}
	members, err := st.PlatformIdentityMemberships(ctx, canonical.ID)
	if err != nil || len(members) != 2 {
		t.Fatalf("canonical memberships = %+v, %v", members, err)
	}
	linked, err := st.PlatformIdentityForUser(ctx, tenantB.ID, pending.ID)
	if err != nil || linked.ID != canonical.ID {
		t.Fatalf("verified membership = %+v, %v", linked, err)
	}

	// Changing the address clears verification and, under the verified policy, leaves the
	// canonical directory key alone until the new address is proven.
	newEmail := "changed-" + suffix + "@example.test"
	if err := st.UpdateUserProfile(ctx, established.ID, "改名", newEmail, now.Add(time.Minute)); err != nil {
		t.Fatalf("update profile: %v", err)
	}
	updated, err := st.UserByID(ctx, established.ID)
	if err != nil || updated.EmailVerifiedAt != nil || updated.Email != newEmail {
		t.Fatalf("profile after change = %+v, %v", updated, err)
	}
	if _, err := st.PlatformIdentityByEmail(ctx, newEmail); err == nil {
		t.Fatal("canonical email moved without verification")
	}
	kept, err := st.PlatformIdentityByEmail(ctx, email)
	if err != nil || kept.ID != canonical.ID {
		t.Fatalf("canonical identity = %+v, %v", kept, err)
	}
}

func TestPlatformIdentitySuspensionRevokesAuthState(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := platformPolicyTenant(t, st, "revoke-a", now)
	tenantB := platformPolicyTenant(t, st, "revoke-b", now)
	email := "revoke-" + uuid.NewString()[:8] + "@example.test"
	first := createPlatformTestUserState(t, st, tenantA.ID, email, false, now)
	second := createPlatformTestUserState(t, st, tenantB.ID, email, false, now)
	identity, err := st.PlatformIdentityForUser(ctx, tenantA.ID, first.ID)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	create := func(user *store.User) (*store.Session, *store.RefreshToken) {
		t.Helper()
		session := &store.Session{
			ID: uuid.New(), TenantID: user.TenantID, UserID: user.ID, ClientID: "matrix",
			AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:password", CreatedAt: now,
			LastSeenAt: now, IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(2 * time.Hour),
		}
		if err := st.CreateSession(ctx, session); err != nil {
			t.Fatalf("session: %v", err)
		}
		record := &store.RefreshToken{
			TokenHash: []byte(uuid.NewString()), ID: uuid.New(), FamilyID: uuid.New(), ClientID: "matrix",
			TenantID: user.TenantID, UserID: user.ID, SessionID: session.ID,
			Scopes: []string{"openid"}, AMR: []string{"pwd"}, AuthTime: now,
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		if err := st.CreateRefreshToken(ctx, record); err != nil {
			t.Fatalf("refresh token: %v", err)
		}
		return session, record
	}
	firstSession, firstRefresh := create(first)
	create(second)
	revocation, err := st.RevokePlatformIdentityAccess(ctx, identity.ID, "platform_identity_suspended", now)
	if err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if revocation.Accounts != 2 || revocation.Sessions != 2 || revocation.RefreshTokens != 2 {
		t.Fatalf("revocation = %+v", revocation)
	}
	session, err := st.SessionByID(ctx, firstSession.ID)
	if err != nil || session.RevokedAt == nil || session.RevokeReason != "platform_identity_suspended" {
		t.Fatalf("session after revocation = %+v, %v", session, err)
	}
	refresh, err := st.RefreshTokenByHash(ctx, firstRefresh.TokenHash)
	if err != nil || refresh.RevokedAt == nil || refresh.RevokedReason != "platform_identity_suspended" {
		t.Fatalf("refresh after revocation = %+v, %v", refresh, err)
	}
	// Repeated revocation is idempotent and reports no new work.
	again, err := st.RevokePlatformIdentityAccess(ctx, identity.ID, "platform_identity_suspended", now.Add(time.Minute))
	if err != nil || again.Sessions != 0 || again.RefreshTokens != 0 {
		t.Fatalf("repeat revocation = %+v, %v", again, err)
	}
}

func TestPlatformEmailVerificationRelinkCases(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := platformPolicyTenant(t, st, "relink-a", now)
	tenantB := platformPolicyTenant(t, st, "relink-b", now)
	suffix := uuid.NewString()[:8]
	sharedEmail := "shared-" + suffix + "@example.test"
	first := createPlatformTestUserState(t, st, tenantA.ID, sharedEmail, false, now)
	second := createPlatformTestUserState(t, st, tenantB.ID, sharedEmail, false, now)
	shared, err := st.PlatformIdentityForUser(ctx, tenantA.ID, first.ID)
	if err != nil {
		t.Fatalf("shared identity: %v", err)
	}

	// A shared identity is not dragged to one member's new address: only that account is
	// relinked, the sibling keeps the original canonical row and no empty row is created.
	st.SetEmailLinkPolicy(store.EmailLinkVerified)
	movedEmail := "moved-" + suffix + "@example.test"
	if err := st.UpdateUserProfile(ctx, first.ID, "移动", movedEmail, now.Add(time.Minute)); err != nil {
		t.Fatalf("update profile: %v", err)
	}
	if err := st.SetUserEmailVerified(ctx, first.ID, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("mark verified: %v", err)
	}
	relinked, err := st.ConfirmPlatformIdentityEmail(ctx, first.ID, movedEmail, now.Add(2*time.Minute))
	if err != nil {
		t.Fatalf("confirm moved email: %v", err)
	}
	if !relinked.Changed || !relinked.Linked || relinked.CanonicalID == shared.ID || len(relinked.MergedIDs) != 0 {
		t.Fatalf("relink confirmation = %+v", relinked)
	}
	if members, err := st.PlatformIdentityMemberships(ctx, shared.ID); err != nil || len(members) != 1 || members[0].UserID != second.ID {
		t.Fatalf("shared memberships after relink = %+v, %v", members, err)
	}
	if members, err := st.PlatformIdentityMemberships(ctx, relinked.CanonicalID); err != nil || len(members) != 1 || members[0].UserID != first.ID {
		t.Fatalf("new memberships = %+v, %v", members, err)
	}
	if kept, err := st.PlatformIdentityByEmail(ctx, sharedEmail); err != nil || kept.ID != shared.ID {
		t.Fatalf("shared canonical row = %+v, %v", kept, err)
	}

	// A private placeholder follows a verified rename in place, without a second row.
	privateEmail := "private-" + suffix + "@example.test"
	private := createPlatformTestUserState(t, st, tenantA.ID, privateEmail, false, now)
	privateIdentity, err := st.PlatformIdentityForUser(ctx, tenantA.ID, private.ID)
	if err != nil {
		t.Fatalf("private identity: %v", err)
	}
	renamedEmail := "renamed-" + suffix + "@example.test"
	if err := st.UpdateUserProfile(ctx, private.ID, "改名", renamedEmail, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("rename private: %v", err)
	}
	if err := st.SetUserEmailVerified(ctx, private.ID, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("mark private verified: %v", err)
	}
	renamed, err := st.ConfirmPlatformIdentityEmail(ctx, private.ID, renamedEmail, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("confirm renamed email: %v", err)
	}
	if !renamed.Changed || renamed.CanonicalID != privateIdentity.ID {
		t.Fatalf("rename confirmation = %+v", renamed)
	}
	if kept, err := st.PlatformIdentityByID(ctx, privateIdentity.ID); err != nil || kept.PrimaryEmail != renamedEmail {
		t.Fatalf("private identity after rename = %+v, %v", kept, err)
	}
	if _, err := st.PlatformIdentityByEmail(ctx, privateEmail); err == nil {
		t.Fatal("old private email still resolves")
	}

	// An account whose directory link was removed is re-established on verification.
	orphanEmail := "orphan-" + suffix + "@example.test"
	orphan := createPlatformTestUserState(t, st, tenantB.ID, orphanEmail, false, now)
	orphanIdentity, err := st.PlatformIdentityForUser(ctx, tenantB.ID, orphan.ID)
	if err != nil {
		t.Fatalf("orphan identity: %v", err)
	}
	if _, err := st.UnlinkPlatformIdentityMember(ctx, orphanIdentity.ID, tenantB.ID, orphan.ID); err != nil {
		t.Fatalf("unlink orphan: %v", err)
	}
	if _, err := st.PlatformIdentityForUser(ctx, tenantB.ID, orphan.ID); err == nil {
		t.Fatal("orphan account still linked")
	}
	if _, err := st.ConfirmPlatformIdentityEmail(ctx, orphan.ID, orphanEmail, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("confirm orphan: %v", err)
	}
	restored, err := st.PlatformIdentityForUser(ctx, tenantB.ID, orphan.ID)
	if err != nil || restored.ID != orphanIdentity.ID {
		t.Fatalf("restored identity = %+v, %v", restored, err)
	}
}

func TestSCIMEmailUpdateClearsVerificationAndHonorsPolicy(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := platformPolicyTenant(t, st, "scim-email", now)
	tenantB := platformPolicyTenant(t, st, "scim-email-b", now)
	suffix := uuid.NewString()[:8]

	// all: an email change follows the directory because the policy allows every account,
	// but it only renames the existing row and never creates another membership.
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	allOldEmail := "scim-all-old-" + suffix + "@example.test"
	allUser := createPlatformTestUserState(t, st, tenant.ID, allOldEmail, false, now)
	allIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, allUser.ID)
	if err != nil {
		t.Fatalf("all identity: %v", err)
	}
	allNewEmail := "scim-all-new-" + suffix + "@example.test"
	if err := st.UpdateUserSCIMProfile(ctx, allUser.ID, "scim-all-"+suffix, allNewEmail, "SCIM All", now.Add(time.Minute)); err != nil {
		t.Fatalf("scim update under all: %v", err)
	}
	allUpdated, err := st.UserByID(ctx, allUser.ID)
	if err != nil || allUpdated.Email != allNewEmail || allUpdated.EmailVerifiedAt != nil {
		t.Fatalf("scim all user = %+v, %v", allUpdated, err)
	}
	allMoved, err := st.PlatformIdentityForUser(ctx, tenant.ID, allUser.ID)
	if err != nil || allMoved.ID != allIdentity.ID || allMoved.PrimaryEmail != allNewEmail {
		t.Fatalf("all identity after scim update = %+v, %v; want %s with %s", allMoved, err, allIdentity.ID, allNewEmail)
	}
	if count, err := st.PlatformIdentityMembershipCount(ctx, allIdentity.ID); err != nil || count != 1 {
		t.Fatalf("all membership count = %d, %v; want 1", count, err)
	}

	// A target address already owned by another directory row is not stolen; the account
	// keeps its own canonical email just as UpdateUserProfile does. The placeholder owner
	// is created under manual so the same address can exist on a second row.
	st.SetEmailLinkPolicy(store.EmailLinkManual)
	otherOldEmail := "scim-all-other-" + suffix + "@example.test"
	other := createPlatformTestUserState(t, st, tenantB.ID, otherOldEmail, false, now)
	otherIdentity, err := st.PlatformIdentityForUser(ctx, tenantB.ID, other.ID)
	if err != nil {
		t.Fatalf("other identity: %v", err)
	}
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	if err := st.UpdateUserSCIMProfile(ctx, other.ID, "scim-all-other-"+suffix, allNewEmail, "SCIM Other", now.Add(2*time.Minute)); err != nil {
		t.Fatalf("scim update to owned email: %v", err)
	}
	keptOther, err := st.PlatformIdentityForUser(ctx, tenantB.ID, other.ID)
	if err != nil || keptOther.ID != otherIdentity.ID || keptOther.PrimaryEmail != otherOldEmail {
		t.Fatalf("owned target changed canonical email = %+v, %v", keptOther, err)
	}

	// verified: a changed address is unverified, so it must not move or merge the directory.
	st.SetEmailLinkPolicy(store.EmailLinkVerified)
	verifiedOldEmail := "scim-verified-old-" + suffix + "@example.test"
	verifiedUser := createPlatformTestUserState(t, st, tenant.ID, verifiedOldEmail, true, now)
	verifiedIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, verifiedUser.ID)
	if err != nil {
		t.Fatalf("verified identity: %v", err)
	}
	verifiedNewEmail := "scim-verified-new-" + suffix + "@example.test"
	if err := st.UpdateUserSCIMProfile(ctx, verifiedUser.ID, "scim-verified-"+suffix, verifiedNewEmail, "SCIM Verified", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("scim update under verified: %v", err)
	}
	verifiedUpdated, err := st.UserByID(ctx, verifiedUser.ID)
	if err != nil || verifiedUpdated.Email != verifiedNewEmail || verifiedUpdated.EmailVerifiedAt != nil {
		t.Fatalf("scim verified user = %+v, %v", verifiedUpdated, err)
	}
	keptVerified, err := st.PlatformIdentityForUser(ctx, tenant.ID, verifiedUser.ID)
	if err != nil || keptVerified.ID != verifiedIdentity.ID || keptVerified.PrimaryEmail != verifiedOldEmail {
		t.Fatalf("verified identity after scim update = %+v, %v", keptVerified, err)
	}
	if _, err := st.PlatformIdentityByEmail(ctx, verifiedNewEmail); err == nil {
		t.Fatal("unverified SCIM email moved the canonical directory key")
	}

	// manual: the directory never follows an automatic email change.
	st.SetEmailLinkPolicy(store.EmailLinkManual)
	manualOldEmail := "scim-manual-old-" + suffix + "@example.test"
	manualUser := createPlatformTestUserState(t, st, tenant.ID, manualOldEmail, true, now)
	manualIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, manualUser.ID)
	if err != nil {
		t.Fatalf("manual identity: %v", err)
	}
	manualNewEmail := "scim-manual-new-" + suffix + "@example.test"
	if err := st.UpdateUserSCIMProfile(ctx, manualUser.ID, "scim-manual-"+suffix, manualNewEmail, "SCIM Manual", now.Add(4*time.Minute)); err != nil {
		t.Fatalf("scim update under manual: %v", err)
	}
	keptManual, err := st.PlatformIdentityForUser(ctx, tenant.ID, manualUser.ID)
	if err != nil || keptManual.ID != manualIdentity.ID || keptManual.PrimaryEmail != manualOldEmail {
		t.Fatalf("manual identity after scim update = %+v, %v", keptManual, err)
	}
}
