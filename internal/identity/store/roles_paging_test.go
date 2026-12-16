package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestListRolesPageFiltersTenantRoles(t *testing.T) {
	cfg := schemaTestConfig(t)
	ctx := context.Background()
	st := openSchemaStore(t, cfg)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "roles-page-" + uuid.NewString()[:8], Name: "角色分页租户", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	for _, role := range []*store.Role{
		{ID: uuid.New(), TenantID: &tenant.ID, Key: "member.viewer", Name: "成员查看", CreatedAt: now},
		{ID: uuid.New(), TenantID: &tenant.ID, Key: "member.editor", Name: "成员编辑", CreatedAt: now},
		{ID: uuid.New(), TenantID: &tenant.ID, Key: "audit.reader", Name: "审计只读", CreatedAt: now},
	} {
		if err := st.CreateRole(ctx, role); err != nil {
			t.Fatalf("create role %q: %v", role.Key, err)
		}
	}

	roles, total, err := st.ListRolesPage(ctx, tenant.ID, "member", 20, 0)
	if err != nil {
		t.Fatalf("list roles page: %v", err)
	}
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	if len(roles) != 2 {
		t.Fatalf("roles = %d, want 2: %+v", len(roles), roles)
	}
	got := map[string]bool{}
	for _, role := range roles {
		if !role.TenantDefined() || role.TenantID == nil || *role.TenantID != tenant.ID {
			t.Fatalf("role %q is not a tenant-defined role of the tenant", role.Key)
		}
		got[role.Key] = true
	}
	for _, key := range []string{"member.editor", "member.viewer"} {
		if !got[key] {
			t.Fatalf("missing matching role %q: %+v", key, got)
		}
	}
	for _, role := range roles {
		if role.Key == "member" {
			t.Fatal("platform-wide built-in role appeared in tenant role page")
		}
	}
}
