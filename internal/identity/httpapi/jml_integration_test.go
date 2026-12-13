//go:build integration

package httpapi

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/migrations"
)

func openJMLStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func TestJMLJoinerAssignsMemberRole(t *testing.T) {
	st := openJMLStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := uuid.NewString()[:8]
	tenant := &store.Tenant{ID: uuid.New(), Slug: "jml-join-" + suffix, Name: "JML Joiner", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	unit := &store.OrgUnit{ID: uuid.New(), TenantID: tenant.ID, Key: "eng-" + suffix, Name: "Engineering", Path: "eng-" + suffix, CreatedAt: now}
	if err := st.CreateOrgUnit(ctx, unit); err != nil {
		t.Fatalf("create org unit: %v", err)
	}
	group := &store.Group{ID: uuid.New(), TenantID: tenant.ID, Key: "staff-" + suffix, Name: "Staff", CreatedAt: now}
	if err := st.CreateGroup(ctx, group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "alice-" + suffix,
		Email: "alice-" + suffix + "@example.test", DisplayName: "Alice", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	server := &Server{now: func() time.Time { return now }}
	if err := server.jmlCreateJoiner(ctx, st, tenant.ID, user, []*store.OrgUnit{unit}, []*store.Group{group}, now); err != nil {
		t.Fatalf("create joiner: %v", err)
	}

	bindings, err := st.BindingsForUser(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("bindings: %v", err)
	}
	found := false
	for _, binding := range bindings {
		if binding.RoleKey == "member" && binding.SubjectKind == "user" && binding.ScopeKind == "tenant" {
			found = true
		}
	}
	if !found {
		t.Fatalf("member binding missing: %+v", bindings)
	}
	role, err := st.RoleByKey(ctx, tenant.ID, "member")
	if err != nil {
		t.Fatalf("member role: %v", err)
	}
	rolePermissions, err := st.RolePermissions(ctx, role.ID)
	if err != nil {
		t.Fatalf("member permissions: %v", err)
	}
	effective, err := st.EffectivePermissions(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("effective permissions: %v", err)
	}
	if !slices.Equal(rolePermissions.Sorted(), effective.Sorted()) {
		t.Fatalf("effective permissions %v do not match member role %v", effective.Sorted(), rolePermissions.Sorted())
	}
	units, err := st.OrgUnitsForUser(ctx, user.ID)
	if err != nil || len(units) != 1 || units[0].ID != unit.ID {
		t.Fatalf("org units = %+v, %v", units, err)
	}
	groups, err := st.GroupsForUser(ctx, user.ID)
	if err != nil || len(groups) != 1 || groups[0].ID != group.ID {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	eventLog, err := st.EventsAfter(ctx, 0, 1000)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	published := false
	for _, event := range eventLog {
		if event.Kind == events.KindUserCreated && event.AggregateID == user.ID {
			published = true
		}
	}
	if !published {
		t.Fatal("user.created event missing")
	}
}
