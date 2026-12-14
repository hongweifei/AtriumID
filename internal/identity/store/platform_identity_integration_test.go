//go:build integration

package store_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/migrations"
)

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

func TestPlatformCredentialOwnerLifecycle(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := &store.Tenant{ID: uuid.New(), Slug: "credential-a-" + uuid.NewString()[:8], Name: "凭据 A", Status: "active", CreatedAt: now, UpdatedAt: now}
	tenantB := &store.Tenant{ID: uuid.New(), Slug: "credential-b-" + uuid.NewString()[:8], Name: "凭据 B", Status: "active", CreatedAt: now, UpdatedAt: now}
	for _, tenant := range []*store.Tenant{tenantA, tenantB} {
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}
	email := "credential-" + uuid.NewString()[:8] + "@example.test"
	first := createPlatformTestUser(t, st, tenantA.ID, email, now)
	second := createPlatformTestUser(t, st, tenantB.ID, email, now.Add(time.Minute))
	identity, err := st.PlatformIdentityByEmail(ctx, email)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}

	owner, err := st.PlatformCredentialUser(ctx, identity.ID)
	if err != nil || owner.ID != first.ID {
		t.Fatalf("default owner = %+v, %v; want oldest account %s", owner, err, first.ID)
	}
	linked, err := st.LinkedUserIDs(ctx, identity.ID)
	if err != nil || len(linked) != 2 {
		t.Fatalf("linked ids = %v, %v", linked, err)
	}
	if err := st.SetPlatformCredentialUser(ctx, identity.ID, second.ID); err != nil {
		t.Fatalf("set owner: %v", err)
	}
	if owner, err = st.PlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != second.ID {
		t.Fatalf("selected owner = %+v, %v", owner, err)
	}
	unlinked := createPlatformTestUser(t, st, tenantA.ID, "other-"+uuid.NewString()[:8]+"@example.test", now)
	if err := st.SetPlatformCredentialUser(ctx, identity.ID, unlinked.ID); !errors.Is(err, store.ErrPlatformCredentialUserInvalid) {
		t.Fatalf("unlinked owner accepted: %v", err)
	}
	otherIdentity, err := st.PlatformIdentityForUser(ctx, tenantA.ID, unlinked.ID)
	if err != nil {
		t.Fatalf("other identity: %v", err)
	}
	if err := st.SetPlatformCredentialUser(ctx, otherIdentity.ID, first.ID); !errors.Is(err, store.ErrPlatformCredentialUserInvalid) {
		t.Fatalf("cross-identity owner accepted: %v", err)
	}

	// Disabling the owner hands ownership to the next deterministic active account.
	if err := st.SetUserStatus(ctx, second.ID, "disabled", now.Add(2*time.Minute), nil); err != nil {
		t.Fatalf("disable owner: %v", err)
	}
	if owner, err = st.PlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != first.ID {
		t.Fatalf("owner after disable = %+v, %v", owner, err)
	}
	if err := st.SetUserStatus(ctx, first.ID, "archived", now.Add(3*time.Minute), nil); err != nil {
		t.Fatalf("archive owner: %v", err)
	}
	if _, err := st.PlatformCredentialUser(ctx, identity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("credential owner not cleared: %v", err)
	}
	if _, err := st.EnsurePlatformCredentialUser(ctx, identity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("ensure returned an inactive identity owner: %v", err)
	}
	if err := st.SetUserStatus(ctx, first.ID, "active", now.Add(4*time.Minute), nil); err != nil {
		t.Fatalf("reactivate: %v", err)
	}
	if owner, err = st.EnsurePlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != first.ID {
		t.Fatalf("ensure after reactivation = %+v, %v", owner, err)
	}

	// Unlinking the owner picks the surviving active account, and the last unlink clears.
	if removed, err := st.UnlinkPlatformIdentityMember(ctx, identity.ID, tenantA.ID, first.ID); err != nil || !removed {
		t.Fatalf("unlink owner: %v, %v", removed, err)
	}
	if _, err := st.PlatformCredentialUser(ctx, identity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("owner after unlink should be gone: %v", err)
	}
	third := createPlatformTestUser(t, st, tenantB.ID, email, now.Add(6*time.Minute))
	if owner, err = st.PlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != third.ID {
		t.Fatalf("relinked owner = %+v, %v", owner, err)
	}
	if removed, err := st.UnlinkPlatformIdentityMember(ctx, identity.ID, tenantB.ID, third.ID); err != nil || !removed {
		t.Fatalf("unlink last member: %v, %v", removed, err)
	}
	if _, err := st.PlatformCredentialUser(ctx, identity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("last unlink did not clear ownership: %v", err)
	}
}

func createPasswordlessPlatformTestUser(t *testing.T, st *store.Store, tenantID uuid.UUID, email string, at time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "passwordless-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Passwordless Account", Status: "active",
		PasswordHash: "", PasswordUpdatedAt: at, CreatedAt: at, UpdatedAt: at,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create passwordless user: %v", err)
	}
	return user
}

func TestPlatformCredentialOwnerPrefersPasswordCapableAccount(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := &store.Tenant{ID: uuid.New(), Slug: "pwd-a-" + uuid.NewString()[:8], Name: "口令 A", Status: "active", CreatedAt: now, UpdatedAt: now}
	tenantB := &store.Tenant{ID: uuid.New(), Slug: "pwd-b-" + uuid.NewString()[:8], Name: "口令 B", Status: "active", CreatedAt: now, UpdatedAt: now}
	for _, tenant := range []*store.Tenant{tenantA, tenantB} {
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
	}
	email := "pwd-owner-" + uuid.NewString()[:8] + "@example.test"
	oldest := createPasswordlessPlatformTestUser(t, st, tenantA.ID, email, now)
	capable := createPlatformTestUser(t, st, tenantB.ID, email, now.Add(time.Minute))
	identity, err := st.PlatformIdentityByEmail(ctx, email)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	owner, err := st.PlatformCredentialUser(ctx, identity.ID)
	if err != nil || owner.ID != capable.ID {
		t.Fatalf("owner = %+v, %v; want password-capable account %s", owner, err, capable.ID)
	}

	// Simulate the pre-repair state: an explicit passwordless owner must be repaired.
	if err := st.SetPlatformCredentialUser(ctx, identity.ID, oldest.ID); err != nil {
		t.Fatalf("force passwordless owner: %v", err)
	}
	if owner, err = st.EnsurePlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != capable.ID {
		t.Fatalf("ensure did not repair passwordless owner: %+v, %v", owner, err)
	}

	// Without any password-capable account, the oldest active account still owns the
	// credential so non-password factors remain usable; password login stays unavailable.
	if removed, err := st.UnlinkPlatformIdentityMember(ctx, identity.ID, tenantB.ID, capable.ID); err != nil || !removed {
		t.Fatalf("unlink capable account: %v, %v", removed, err)
	}
	if owner, err = st.PlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != oldest.ID {
		t.Fatalf("fallback owner = %+v, %v", owner, err)
	}
	if err := st.SetUserStatus(ctx, oldest.ID, "disabled", now.Add(2*time.Minute), nil); err != nil {
		t.Fatalf("disable passwordless owner: %v", err)
	}
	if _, err := st.PlatformCredentialUser(ctx, identity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled passwordless owner not cleared: %v", err)
	}
}

func applyPlatformCredentialRepair(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect repair database: %v", err)
	}
	defer conn.Close(ctx)
	body, err := fs.ReadFile(migrations.FS, "0027_platform_credential_repair.sql")
	if err != nil {
		t.Fatalf("read repair migration: %v", err)
	}
	if _, err := conn.PgConn().Exec(ctx, string(body)).ReadAll(); err != nil {
		t.Fatalf("apply repair migration: %v", err)
	}
}

func TestPlatformCredentialRepairMigration(t *testing.T) {
	st := openStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	newTenant := func(label string) *store.Tenant {
		tenant := &store.Tenant{ID: uuid.New(), Slug: label + "-" + uuid.NewString()[:8], Name: "修复 " + label, Status: "active", CreatedAt: now, UpdatedAt: now}
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
		return tenant
	}
	tenantA, tenantB, tenantC := newTenant("a"), newTenant("b"), newTenant("c")
	email := "repair-" + uuid.NewString()[:8] + "@example.test"
	passwordless := createPasswordlessPlatformTestUser(t, st, tenantA.ID, email, now)
	capable := createPlatformTestUser(t, st, tenantB.ID, email, now.Add(time.Minute))
	identity, err := st.PlatformIdentityByEmail(ctx, email)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if err := st.SetPlatformCredentialUser(ctx, identity.ID, passwordless.ID); err != nil {
		t.Fatalf("force broken owner: %v", err)
	}

	onlyPasswordlessEmail := "repair-only-" + uuid.NewString()[:8] + "@example.test"
	onlyPasswordless := createPasswordlessPlatformTestUser(t, st, tenantC.ID, onlyPasswordlessEmail, now)
	onlyIdentity, err := st.PlatformIdentityByEmail(ctx, onlyPasswordlessEmail)
	if err != nil {
		t.Fatalf("only identity: %v", err)
	}
	if owner, err := st.PlatformCredentialUser(ctx, onlyIdentity.ID); err != nil || owner.ID != onlyPasswordless.ID {
		t.Fatalf("only passwordless owner = %+v, %v", owner, err)
	}

	applyPlatformCredentialRepair(t)

	if owner, err := st.PlatformCredentialUser(ctx, identity.ID); err != nil || owner.ID != capable.ID {
		t.Fatalf("repair did not select password-capable owner: %+v, %v", owner, err)
	}
	if _, err := st.PlatformCredentialUser(ctx, onlyIdentity.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("repair did not clear a passwordless-only identity: %v", err)
	}
}
