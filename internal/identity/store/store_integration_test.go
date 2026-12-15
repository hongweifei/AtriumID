//go:build integration

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/audit"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/database/dbtest"
	"github.com/atrium-platform/atrium/migrations"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	cfg := dbtest.Config(t)
	st, err := store.Open(ctx, cfg, testLogger())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.For(st.Dialect())); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func TestIdentityLifecycle(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "test-" + uuid.NewString()[:8], Name: "测试租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "alice-" + uuid.NewString()[:8],
		Email: "alice@example.test", DisplayName: "Alice", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	role, err := st.RoleByKey(ctx, tenant.ID, "tenant.admin")
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	binding := &store.Binding{
		ID: uuid.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: user.ID, ScopeKind: "tenant", CreatedAt: now,
	}
	if err := st.CreateBinding(ctx, binding); err != nil {
		t.Fatalf("binding: %v", err)
	}
	permissions, err := st.EffectivePermissions(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("permissions: %v", err)
	}
	if !permissions.Has("policy.e2ee.write") || !permissions.Has("audit.read") {
		t.Fatalf("unexpected permissions: %v", permissions.Sorted())
	}
	if permissions.Has("platform.tenant.manage") {
		t.Fatal("tenant administrator inherited platform permission")
	}

	session := &store.Session{
		ID: uuid.New(), TenantID: tenant.ID, UserID: user.ID, ClientID: "matrix",
		AuthTime: now, AMR: []string{"pwd", "otp"}, ACR: "urn:atrium:acr:mfa",
		SourceIP: "203.0.113.9", UserAgent: "test", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(30 * time.Minute), AbsoluteExpiresAt: now.Add(12 * time.Hour),
	}
	if err := st.CreateSession(ctx, session); err != nil {
		t.Fatalf("session: %v", err)
	}
	firstHash := []byte("hash-" + uuid.NewString())
	secondHash := []byte("hash-" + uuid.NewString())
	thirdHash := []byte("hash-" + uuid.NewString())
	refresh := &store.RefreshToken{
		TokenHash: firstHash, ID: uuid.New(), FamilyID: uuid.New(), ClientID: "matrix",
		TenantID: tenant.ID, UserID: user.ID, SessionID: session.ID, Scopes: []string{"openid", "offline_access"},
		AMR: []string{"pwd", "otp"}, AuthTime: now, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := st.CreateRefreshToken(ctx, refresh); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if err := st.RotateRefreshToken(ctx, refresh.TokenHash, secondHash, now); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if err := st.RotateRefreshToken(ctx, refresh.TokenHash, thirdHash, now); !errors.Is(err, store.ErrRefreshReuse) {
		t.Fatalf("reuse error = %v", err)
	}
	revoked, err := st.RevokeUserSessions(ctx, tenant.ID, user.ID, "test", now)
	if err != nil || len(revoked) != 1 {
		t.Fatalf("revoke sessions = %v, %v", revoked, err)
	}
	loaded, err := st.SessionByID(ctx, session.ID)
	if err != nil || loaded.RevokedAt == nil {
		t.Fatalf("session not revoked: %v", err)
	}
}

func TestAuditChainPersists(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenantID := uuid.New()
	if err := st.InTx(ctx, func(tx *store.Store) error {
		return tx.AppendAudit(ctx, &store.AuditEntry{
			ID: uuid.New(), OccurredAt: now, TenantID: &tenantID,
			ActorType: "user", ActorID: "actor", Action: "test.action",
			TargetType: "user", TargetID: "target", Outcome: "success",
			SourceIP: "203.0.113.9", RequestID: "req", Detail: []byte(`{"k":"v"}`),
		})
	}); err != nil {
		t.Fatalf("append audit: %v", err)
	}
	entries, err := st.AuditWindow(ctx, 1, 1000)
	if err != nil {
		t.Fatalf("window: %v", err)
	}
	predecessor, err := st.AuditHashBefore(ctx, entries[0].Seq)
	if err != nil {
		t.Fatalf("predecessor: %v", err)
	}
	if predecessor == nil {
		predecessor = audit.GenesisHash[:]
	}
	if err := audit.VerifyFrom(entries, predecessor); err != nil {
		t.Fatalf("verify: %v", err)
	}
}

func TestE2EEPolicyAtCreation(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "policy-" + uuid.NewString()[:8], Name: "策略租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	level, err := st.E2EEPolicy(ctx, tenant.ID, nil)
	if err != nil || level != policy.LevelRequired {
		t.Fatalf("default level = %v, %v", level, err)
	}
	if _, err := st.SetE2EEPolicy(ctx, tenant.ID, "tenant", nil, policy.LevelForbidden, nil, now); err != nil {
		t.Fatalf("set policy: %v", err)
	}
	level, err = st.E2EEPolicy(ctx, tenant.ID, nil)
	if err != nil || level != policy.LevelForbidden {
		t.Fatalf("level = %v, %v", level, err)
	}
	if _, err := policy.EncryptionContent(level, true); !errors.Is(err, policy.ErrEncryptionForbidden) {
		t.Fatalf("error = %v", err)
	}
}

func TestChangeStreamCursor(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "events-" + uuid.NewString()[:8], Name: "事件租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	event := &store.DomainEvent{
		ID: uuid.New(), Kind: events.KindUserCreated, TenantID: &tenant.ID,
		AggregateType: events.AggregateUser, AggregateID: uuid.New(),
		Payload: []byte(`{"user_id":"` + uuid.NewString() + `"}`), OccurredAt: now,
	}
	if err := st.AppendEvent(ctx, event); err != nil {
		t.Fatalf("append event: %v", err)
	}
	head, err := st.LatestEventSequence(ctx)
	if err != nil {
		t.Fatalf("head: %v", err)
	}
	list, err := st.EventsAfter(ctx, event.Seq-1, 10)
	if err != nil || len(list) == 0 {
		t.Fatalf("events = %d, %v", len(list), err)
	}
	if list[0].ID != event.ID {
		t.Fatalf("event id mismatch")
	}
	if err := st.AdvanceConsumer(ctx, "test-consumer", head, now); err != nil {
		t.Fatalf("advance: %v", err)
	}
	cursor, err := st.ConsumerCursor(ctx, "test-consumer")
	if err != nil || cursor != head {
		t.Fatalf("cursor = %d, %v", cursor, err)
	}
	applied, err := st.MarkMatrixApplied(ctx, event.ID, "test-handler", now)
	if err != nil || !applied {
		t.Fatalf("mark applied = %v, %v", applied, err)
	}
	applied, err = st.MarkMatrixApplied(ctx, event.ID, "test-handler", now)
	if err != nil || applied {
		t.Fatalf("second mark applied = %v, %v", applied, err)
	}
}

func TestSpacePowerSubjectsStayInsideTenant(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	createTenant := func(label string) (*store.Tenant, *store.User, *store.OrgUnit) {
		tenant := &store.Tenant{ID: uuid.New(), Slug: label + "-" + uuid.NewString()[:8], Name: label, Status: "active", CreatedAt: now, UpdatedAt: now}
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
		unit := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, Key: "eng", Name: "Engineering", Path: "/eng", CreatedAt: now}
		if err := st.CreateOrgUnit(ctx, unit); err != nil {
			t.Fatalf("org unit: %v", err)
		}
		user := &store.User{
			ID: uuid.New(), TenantID: tenant.ID, Username: label, Email: label + "@example.test",
			DisplayName: label, Status: "active", PasswordHash: "hash",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateUser(ctx, user); err != nil {
			t.Fatalf("user: %v", err)
		}
		if err := st.AddMembership(ctx, user.ID, unit.ID, true, now); err != nil {
			t.Fatalf("membership: %v", err)
		}
		return tenant, user, unit
	}

	ownerTenant, ownerUser, ownerUnit := createTenant("owner")
	_, otherUser, _ := createTenant("other")
	space := &store.Space{
		ID: uuid.New(), TenantID: ownerTenant.ID, Key: "general", Name: "General",
		Status: "pending", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSpace(ctx, space); err != nil {
		t.Fatalf("space: %v", err)
	}
	role, err := st.RoleByKey(ctx, ownerTenant.ID, "space.admin")
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	if err := st.CreateBinding(ctx, &store.Binding{
		ID: uuid.New(), TenantID: ownerTenant.ID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: ownerUser.ID, ScopeKind: "tenant", CreatedAt: now,
	}); err != nil {
		t.Fatalf("role binding: %v", err)
	}
	bindings := []store.SpaceBinding{
		{SpaceID: space.ID, SubjectKind: "org_unit", SubjectID: ownerUnit.ID, PowerLevel: 50},
		{SpaceID: space.ID, SubjectKind: "role", SubjectID: role.ID, PowerLevel: 100},
	}
	if err := st.ReplaceSpaceBindings(ctx, space.ID, bindings); err != nil {
		t.Fatalf("bindings: %v", err)
	}
	subjects, err := st.SpacePowerSubjects(ctx, ownerTenant.ID, space.ID)
	if err != nil {
		t.Fatalf("subjects: %v", err)
	}
	levels := map[uuid.UUID]int{}
	for _, subject := range subjects {
		levels[subject.UserID] = subject.Level
	}
	if levels[ownerUser.ID] != 100 {
		t.Fatalf("owner level = %d, want 100", levels[ownerUser.ID])
	}
	if _, leaked := levels[otherUser.ID]; leaked {
		t.Fatal("power level subjects leaked across tenants")
	}
}

func TestScopedPermissionsFollowTheOrgTree(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "scope-" + uuid.NewString()[:8], Name: "范围租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	root := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, Key: "eng", Name: "Engineering", Path: "/eng", CreatedAt: now}
	if err := st.CreateOrgUnit(ctx, root); err != nil {
		t.Fatalf("root unit: %v", err)
	}
	platform := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, ParentID: &root.ID, Key: "platform", Name: "Platform", Path: "/eng/platform", CreatedAt: now}
	if err := st.CreateOrgUnit(ctx, platform); err != nil {
		t.Fatalf("unit: %v", err)
	}
	runtime := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, ParentID: &platform.ID, Key: "runtime", Name: "Runtime", Path: "/eng/platform/runtime", CreatedAt: now}
	if err := st.CreateOrgUnit(ctx, runtime); err != nil {
		t.Fatalf("child unit: %v", err)
	}
	sibling := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, ParentID: &root.ID, Key: "platform2", Name: "Platform 2", Path: "/eng/platform2", CreatedAt: now}
	if err := st.CreateOrgUnit(ctx, sibling); err != nil {
		t.Fatalf("sibling unit: %v", err)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "scope-user", Email: "scope@example.test",
		DisplayName: "Scope", Status: "active", PasswordHash: "hash",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("user: %v", err)
	}
	if err := st.AddMembership(ctx, user.ID, root.ID, true, now); err != nil {
		t.Fatalf("membership: %v", err)
	}
	role, err := st.RoleByKey(ctx, tenant.ID, "org.manager")
	if err != nil {
		t.Fatalf("role: %v", err)
	}
	if err := st.CreateBinding(ctx, &store.Binding{
		ID: uuid.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: user.ID, ScopeKind: policy.ScopeOrgUnit,
		ScopeID: &platform.ID, CreatedAt: now,
	}); err != nil {
		t.Fatalf("binding: %v", err)
	}

	tenantPermissions, err := st.EffectivePermissions(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("tenant permissions: %v", err)
	}
	if tenantPermissions.Has("directory.org_unit.manage") {
		t.Fatal("organisation-scoped grant leaked into tenant scope")
	}

	own, err := st.EffectivePermissionsInScope(ctx, tenant.ID, user.ID, policy.ScopeOrgUnit, &platform.ID)
	if err != nil {
		t.Fatalf("own scope: %v", err)
	}
	if !own.Has("directory.org_unit.manage") || !own.Has("identity.user.read") {
		t.Fatalf("own scope permissions = %v", own.Sorted())
	}

	ancestor, err := st.EffectivePermissionsInScope(ctx, tenant.ID, user.ID, policy.ScopeOrgUnit, &root.ID)
	if err != nil {
		t.Fatalf("ancestor scope: %v", err)
	}
	if ancestor.Has("directory.org_unit.manage") {
		t.Fatal("ancestor unit inherited a descendant grant")
	}

	descendant, err := st.EffectivePermissionsInScope(ctx, tenant.ID, user.ID, policy.ScopeOrgUnit, &runtime.ID)
	if err != nil {
		t.Fatalf("descendant scope: %v", err)
	}
	if !descendant.Has("directory.org_unit.manage") {
		t.Fatal("descendant unit did not inherit the grant")
	}

	neighbour, err := st.EffectivePermissionsInScope(ctx, tenant.ID, user.ID, policy.ScopeOrgUnit, &sibling.ID)
	if err != nil {
		t.Fatalf("sibling scope: %v", err)
	}
	if neighbour.Has("directory.org_unit.manage") {
		t.Fatal("sibling unit inherited the grant")
	}
}

func TestDetectionStateLivesInPostgres(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "detect-" + uuid.NewString()[:8], Name: "检测租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "detect-user", Email: "detect@example.test",
		DisplayName: "Detect", Status: "active", PasswordHash: "hash",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("user: %v", err)
	}
	key := "fail:user:" + tenant.ID.String() + ":" + user.Username
	first, err := st.IncrementCounter(ctx, key, time.Minute, now)
	if err != nil || first != 1 {
		t.Fatalf("first counter = %d, %v", first, err)
	}
	second, err := st.IncrementCounter(ctx, key, time.Minute, now.Add(10*time.Second))
	if err != nil || second != 2 {
		t.Fatalf("second counter = %d, %v", second, err)
	}
	afterWindow, err := st.IncrementCounter(ctx, key, time.Minute, now.Add(2*time.Minute))
	if err != nil || afterWindow != 1 {
		t.Fatalf("expired counter = %d, %v", afterWindow, err)
	}

	added, err := st.AddDevice(ctx, user.ID, "device-a", now)
	if err != nil || !added {
		t.Fatalf("add device = %v, %v", added, err)
	}
	added, err = st.AddDevice(ctx, user.ID, "device-a", now)
	if err != nil || added {
		t.Fatalf("duplicate device = %v, %v", added, err)
	}
	count, err := st.CountDevices(ctx, user.ID)
	if err != nil || count != 1 {
		t.Fatalf("device count = %d, %v", count, err)
	}
	if country, known, err := st.LastCountry(ctx, user.ID); err != nil || known || country != "" {
		t.Fatalf("initial country = %q, %v, %v", country, known, err)
	}
	if err := st.SetCountry(ctx, user.ID, "CN", now); err != nil {
		t.Fatalf("set country: %v", err)
	}
	if country, known, err := st.LastCountry(ctx, user.ID); err != nil || !known || country != "CN" {
		t.Fatalf("stored country = %q, %v, %v", country, known, err)
	}
	if err := st.PurgeDetectionState(ctx, now.Add(10*time.Minute), now.Add(time.Hour)); err != nil {
		t.Fatalf("purge detection: %v", err)
	}
	if _, err := st.IncrementCounter(ctx, key, time.Minute, now.Add(20*time.Minute)); err != nil {
		t.Fatalf("counter after purge: %v", err)
	}
}

func TestAuditRetentionKeepsChainVerifiable(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	if _, err := st.PruneAudit(ctx, now); err != nil {
		t.Fatalf("reset audit log: %v", err)
	}
	append := func(at time.Time, action string) {
		err := st.InTx(ctx, func(tx *store.Store) error {
			return tx.AppendAudit(ctx, &store.AuditEntry{
				ID: uuid.New(), OccurredAt: at, ActorType: "user", ActorID: "tester",
				Action: action, TargetType: "test", TargetID: action, Outcome: "success", RequestID: "retention-test",
			})
		})
		if err != nil {
			t.Fatalf("append audit: %v", err)
		}
	}
	append(now.Add(-72*time.Hour), "old.one")
	append(now.Add(-48*time.Hour), "old.two")
	append(now.Add(-1*time.Hour), "fresh.one")

	result, err := st.PruneAudit(ctx, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("prune audit: %v", err)
	}
	if result.Count != 2 || len(result.CutoffHash) == 0 {
		t.Fatalf("unexpected prune result: %+v", result)
	}
	window, err := st.AuditWindow(ctx, 1, 100)
	if err != nil {
		t.Fatalf("audit window: %v", err)
	}
	if len(window) != 1 || window[0].Record.Action != "fresh.one" {
		t.Fatalf("unexpected retained entries: %+v", window)
	}
	predecessor, err := st.AuditHashBefore(ctx, window[0].Seq)
	if err != nil {
		t.Fatalf("audit predecessor: %v", err)
	}
	if err := audit.VerifyFrom(window, predecessor); err != nil {
		t.Fatalf("retained chain broken: %v", err)
	}
	again, err := st.PruneAudit(ctx, now.Add(-24*time.Hour))
	if err != nil || again.Count != 0 {
		t.Fatalf("idempotent prune failed: %+v %v", again, err)
	}
}

func TestTenantDefinedRoleLifecycle(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "roles-" + uuid.NewString()[:8], Name: "角色测试租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	catalogue, err := st.ListPermissions(ctx)
	if err != nil {
		t.Fatalf("list permissions: %v", err)
	}
	known := make(map[string]bool, len(catalogue))
	for _, permission := range catalogue {
		known[permission.Key] = true
	}
	for _, key := range []string{"identity.role.read", "identity.role.manage"} {
		if !known[key] {
			t.Fatalf("seeded permission %q missing", key)
		}
	}

	role := &store.Role{
		ID: uuid.New(), TenantID: &tenant.ID, Key: "billing.viewer",
		Name: "账单查看", Description: "只读账单", CreatedAt: now,
	}
	err = st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateRole(ctx, role); err != nil {
			return err
		}
		return tx.ReplaceRolePermissions(ctx, role.ID, []string{"identity.role.read", "identity.user.read"})
	})
	if err != nil {
		t.Fatalf("create role: %v", err)
	}
	roles, err := st.ListTenantRoles(ctx, tenant.ID)
	if err != nil || len(roles) != 1 || roles[0].Key != role.Key {
		t.Fatalf("list tenant roles: %+v %v", roles, err)
	}
	if !roles[0].TenantDefined() {
		t.Fatal("tenant role not reported as tenant-defined")
	}
	resolved, err := st.RoleByKey(ctx, tenant.ID, role.Key)
	if err != nil || resolved.ID != role.ID || resolved.TenantID == nil || *resolved.TenantID != tenant.ID {
		t.Fatalf("resolve tenant role: %+v %v", resolved, err)
	}
	permissions, err := st.RolePermissions(ctx, role.ID)
	if err != nil || len(permissions) != 2 || !permissions.Has("identity.role.read") {
		t.Fatalf("role permissions: %v %v", permissions.Sorted(), err)
	}
	index, err := st.RolePermissionIndex(ctx, tenant.ID)
	if err != nil || len(index[role.ID]) != 2 {
		t.Fatalf("permission index: %+v %v", index[role.ID], err)
	}

	err = st.InTx(ctx, func(tx *store.Store) error {
		return tx.ReplaceRolePermissions(ctx, role.ID, []string{"identity.role.read"})
	})
	if err != nil {
		t.Fatalf("replace permissions: %v", err)
	}
	permissions, err = st.RolePermissions(ctx, role.ID)
	if err != nil || len(permissions) != 1 || !permissions.Has("identity.role.read") {
		t.Fatalf("replaced permissions: %v %v", permissions.Sorted(), err)
	}
	if err := st.UpdateRoleAttributes(ctx, role.ID, "账单查看者", "更新描述"); err != nil {
		t.Fatalf("update role: %v", err)
	}
	updated, err := st.RoleByID(ctx, role.ID)
	if err != nil || updated.Name != "账单查看者" || updated.Description != "更新描述" {
		t.Fatalf("updated role: %+v %v", updated, err)
	}

	builtin, err := st.RoleByKey(ctx, tenant.ID, "member")
	if err != nil || builtin.TenantDefined() {
		t.Fatalf("builtin role resolution: %+v %v", builtin, err)
	}
	if err := st.UpdateRoleAttributes(ctx, builtin.ID, "篡改", ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("builtin update = %v, want ErrNotFound", err)
	}
	if err := st.DeleteRole(ctx, builtin.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("builtin delete = %v, want ErrNotFound", err)
	}

	if err := st.DeleteRole(ctx, role.ID); err != nil {
		t.Fatalf("delete role: %v", err)
	}
	if _, err := st.RoleByID(ctx, role.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted role lookup = %v, want ErrNotFound", err)
	}
}

func TestJMLEventIdempotency(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "jml-" + uuid.NewString()[:8], Name: "JML", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	event := &store.JMLEvent{
		EventID: "event-" + uuid.NewString(), TenantID: tenant.ID, EventType: "joiner",
		OccurredAt: now, ReceivedAt: now, Payload: []byte(`{"tenant":"jml"}`),
		Result: []byte(`{"status":"accepted"}`),
	}
	if fresh, err := st.RecordJMLEvent(ctx, event); err != nil || !fresh {
		t.Fatalf("first record = %v, %v", fresh, err)
	}
	if fresh, err := st.RecordJMLEvent(ctx, event); err != nil || fresh {
		t.Fatalf("retry record = %v, %v", fresh, err)
	}
	stored, err := st.JMLEventByID(ctx, event.EventID)
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	var payload, result map[string]any
	if err := json.Unmarshal(stored.Payload, &payload); err != nil {
		t.Fatalf("payload: %v", err)
	}
	if err := json.Unmarshal(stored.Result, &result); err != nil {
		t.Fatalf("result: %v", err)
	}
	if stored.TenantID != tenant.ID || stored.EventType != "joiner" ||
		payload["tenant"] != "jml" || result["status"] != "accepted" {
		t.Fatalf("unexpected stored event: %+v", stored)
	}
}

func TestLocalePreferences(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "locale-" + uuid.NewString()[:8], Name: "语言", Status: "active", Locale: "en-US", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	loaded, err := st.TenantByID(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("read tenant: %v", err)
	}
	if loaded.Locale != "en-US" {
		t.Fatalf("tenant locale = %q", loaded.Locale)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "locale-" + uuid.NewString()[:8],
		Email: "locale@example.test", DisplayName: "Locale", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	userLocale, tenantLocale, err := st.LocalePreferences(ctx, tenant.ID, user.ID)
	if err != nil || userLocale != "" || tenantLocale != "en-US" {
		t.Fatalf("preferences = %q, %q, %v", userLocale, tenantLocale, err)
	}
	if err := st.UpdateUserLocale(ctx, user.ID, "zh-CN", now); err != nil {
		t.Fatalf("update locale: %v", err)
	}
	userLocale, tenantLocale, err = st.LocalePreferences(ctx, tenant.ID, user.ID)
	if err != nil || userLocale != "zh-CN" || tenantLocale != "en-US" {
		t.Fatalf("preferences = %q, %q, %v", userLocale, tenantLocale, err)
	}
	if err := st.UpdateUserLocale(ctx, user.ID, "", now); err != nil {
		t.Fatalf("clear locale: %v", err)
	}
	userLocale, _, err = st.LocalePreferences(ctx, tenant.ID, user.ID)
	if err != nil || userLocale != "" {
		t.Fatalf("cleared preference = %q, %v", userLocale, err)
	}
}

func TestArchivePurgeHonoursLegalHold(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "hold-" + uuid.NewString()[:8], Name: "保留测试", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	free := &store.Tenant{ID: uuid.New(), Slug: "free-" + uuid.NewString()[:8], Name: "普通测试", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, free); err != nil {
		t.Fatalf("create free tenant: %v", err)
	}
	fixture, err := database.Open(ctx, dbtest.Config(t))
	if err != nil {
		t.Fatalf("connect fixture: %v", err)
	}
	defer fixture.Close()
	old := now.Add(-48 * time.Hour)
	for _, id := range []uuid.UUID{tenant.ID, free.ID} {
		if _, err := fixture.Exec(ctx,
			`INSERT INTO archive_message (tenant_id, room_id, event_id, sender, sent_at, body, message_type, received_at)
			 VALUES ($1, '!room:test', $2, '@alice:test', $3, '旧消息', 'text', $4)`,
			id, "$hold-"+id.String(), old, now); err != nil {
			t.Fatalf("insert archive message: %v", err)
		}
		if _, err := fixture.Exec(ctx,
			`INSERT INTO archive_attachment
			     (tenant_id, room_id, event_id, sender, sent_at, message_type, filename, content_type,
			      size_bytes, status, content, received_at)
			 VALUES ($1, '!room:test', $2, '@alice:test', $3, 'image', 'old.png', 'image/png', 3, 'stored', $4, $5)`,
			id, "$att-"+id.String(), old, []byte("old"), now); err != nil {
			t.Fatalf("insert archive attachment: %v", err)
		}
	}
	if err := st.SetArchiveLegalHold(ctx, &store.ArchiveLegalHold{
		TenantID: tenant.ID, Enabled: true, Reason: "诉讼取证", ActorType: "user",
		ActorID: uuid.NewString(), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("set hold: %v", err)
	}
	removed, err := st.PurgeArchiveMessages(ctx, now.Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	if removed < 1 {
		t.Fatalf("removed = %d, want the unheld tenant to be pruned", removed)
	}
	removedAttachments, err := st.PurgeArchiveAttachments(ctx, now.Add(-24*time.Hour), 100)
	if err != nil {
		t.Fatalf("purge attachments: %v", err)
	}
	if removedAttachments < 1 {
		t.Fatalf("removed attachments = %d, want the unheld tenant to be pruned", removedAttachments)
	}
	for id, want := range map[uuid.UUID]int{tenant.ID: 1, free.ID: 0} {
		for table, target := range map[string]string{"archive_message": "messages", "archive_attachment": "attachments"} {
			var count int
			if err := fixture.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id = $1`, id).Scan(&count); err != nil {
				t.Fatalf("count %s: %v", target, err)
			}
			if count != want {
				t.Fatalf("tenant %s retained %d %s, want %d", id, count, target, want)
			}
		}
	}
}

func TestConsumerCursorRewind(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	name := "rewind-" + uuid.NewString()[:8]
	if err := st.AdvanceConsumer(ctx, name, 20, time.Now().UTC()); err != nil {
		t.Fatalf("advance: %v", err)
	}
	cursor, err := st.RewindConsumer(ctx, name, 11, time.Now().UTC())
	if err != nil || cursor != 11 {
		t.Fatalf("rewind = %d, %v", cursor, err)
	}
	cursor, err = st.RewindConsumer(ctx, name, 15, time.Now().UTC())
	if err != nil || cursor != 11 {
		t.Fatalf("forward rewind = %d, %v", cursor, err)
	}
}

func TestConsumerAdvisoryLock(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	name := "lock-" + uuid.NewString()[:8]
	first, err := st.AcquireConsumerLock(ctx, name, false)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if _, err := st.AcquireConsumerLock(ctx, name, false); !errors.Is(err, store.ErrConsumerLocked) {
		t.Fatalf("second lock = %v, want busy", err)
	}
	first.Release()
	third, err := st.AcquireConsumerLock(ctx, name, false)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	third.Release()
}

func TestInConsumerLockTx(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	name := "locked-tx-" + uuid.NewString()[:8]
	err := st.InConsumerLockTx(ctx, name, false, func(tx *store.Store) error {
		if _, err := tx.ConsumerCursor(ctx, name); err != nil {
			return err
		}
		if _, err := st.AcquireConsumerLock(ctx, name, false); !errors.Is(err, store.ErrConsumerLocked) {
			t.Fatalf("concurrent lock = %v, want busy", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("locked tx: %v", err)
	}
	lock, err := st.AcquireConsumerLock(ctx, name, false)
	if err != nil {
		t.Fatalf("lock after commit: %v", err)
	}
	lock.Release()
}

func TestTenantStatsSecurityBoundaries(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	tenant := &store.Tenant{ID: uuid.New(), Slug: "stats-" + uuid.NewString()[:8], Name: "统计租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	newUser := func(name, status string) *store.User {
		u := &store.User{
			ID: uuid.New(), TenantID: tenant.ID, Username: name, Email: name + "@example.test",
			DisplayName: name, Status: status, PasswordHash: "hash",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if status == "disabled" {
			u.DisabledAt = &now
		}
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatalf("user %s: %v", name, err)
		}
		return u
	}
	locked := newUser("locked", "active")
	plain := newUser("plain", "active")
	newUser("disabled", "disabled")
	confirmed := newUser("confirmed", "active")
	unconfirmed := newUser("unconfirmed", "active")
	webauthn := newUser("webauthn", "active")
	if _, _, err := st.RecordLoginFailure(ctx, locked.ID, now, 1, time.Hour); err != nil {
		t.Fatalf("lock user: %v", err)
	}
	if err := st.UpsertTOTP(ctx, confirmed.ID, []byte("cipher"), now); err != nil {
		t.Fatalf("totp confirmed: %v", err)
	}
	if err := st.ConfirmTOTP(ctx, confirmed.ID, now); err != nil {
		t.Fatalf("confirm totp: %v", err)
	}
	if err := st.UpsertTOTP(ctx, unconfirmed.ID, []byte("cipher"), now); err != nil {
		t.Fatalf("totp unconfirmed: %v", err)
	}
	addCredential := func(userID uuid.UUID, name string) {
		c := &store.WebAuthnCredential{
			ID: uuid.New(), UserID: userID, CredentialID: []byte("cred-" + uuid.NewString()),
			PublicKey: []byte("key"), AttestationType: "none", Transports: []string{"usb"},
			AAGUID: make([]byte, 16), Attachment: "cross-platform", Name: name, CreatedAt: now,
		}
		if err := st.CreateWebAuthnCredential(ctx, c); err != nil {
			t.Fatalf("credential %s: %v", name, err)
		}
	}
	// A user with several authenticators still counts once, and a user holding both
	// TOTP and WebAuthn is also counted once.
	addCredential(webauthn.ID, "primary")
	addCredential(webauthn.ID, "backup")
	addCredential(confirmed.ID, "totp-and-webauthn")
	live := &store.Session{
		ID: uuid.New(), TenantID: tenant.ID, UserID: plain.ID, ClientID: "console",
		AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:mfa",
		SourceIP: "203.0.113.9", UserAgent: "test", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(30 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour),
	}
	expired := &store.Session{
		ID: uuid.New(), TenantID: tenant.ID, UserID: plain.ID, ClientID: "console",
		AuthTime: now.Add(-2 * time.Hour), AMR: []string{"pwd"}, ACR: "urn:atrium:acr:mfa",
		SourceIP: "203.0.113.9", UserAgent: "test", CreatedAt: now.Add(-2 * time.Hour), LastSeenAt: now.Add(-2 * time.Hour),
		IdleExpiresAt: now.Add(-time.Hour), AbsoluteExpiresAt: now.Add(-time.Hour),
	}
	revoked := &store.Session{
		ID: uuid.New(), TenantID: tenant.ID, UserID: plain.ID, ClientID: "console",
		AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:mfa",
		SourceIP: "203.0.113.9", UserAgent: "test", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(30 * time.Minute), AbsoluteExpiresAt: now.Add(time.Hour),
	}
	for _, session := range []*store.Session{live, expired, revoked} {
		if err := st.CreateSession(ctx, session); err != nil {
			t.Fatalf("session: %v", err)
		}
	}
	if err := st.RevokeSession(ctx, revoked.ID, "test", now); err != nil {
		t.Fatalf("revoke session: %v", err)
	}
	stats, err := st.TenantStats(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	for _, tc := range []struct {
		name string
		got  int
		want int
	}{
		{"users", stats.Users, 6},
		{"active users", stats.ActiveUsers, 5},
		{"locked users", stats.LockedUsers, 1},
		{"disabled users", stats.DisabledUsers, 1},
		{"mfa covered users", stats.MFACoveredUsers, 2},
		{"active sessions", stats.ActiveSessions, 1},
		{"org units", stats.OrgUnits, 0},
		{"groups", stats.Groups, 0},
		{"clients", stats.Clients, 0},
		{"spaces", stats.Spaces, 0},
	} {
		if tc.got != tc.want {
			t.Fatalf("%s = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}
