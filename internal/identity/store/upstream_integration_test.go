//go:build integration

package store_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestUpstreamIdentityTenantIsolation(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)

	tenants := make([]*store.Tenant, 2)
	users := make([]*store.User, 2)
	for i := range tenants {
		tenants[i] = &store.Tenant{
			ID: uuid.New(), Slug: "upstream-" + uuid.NewString()[:8], Name: "外部登录租户",
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTenant(ctx, tenants[i]); err != nil {
			t.Fatalf("create tenant %d: %v", i, err)
		}
		users[i] = &store.User{
			ID: uuid.New(), TenantID: tenants[i].ID, Username: "upstream-" + uuid.NewString()[:8],
			Email: "upstream-" + uuid.NewString()[:8] + "@example.test", DisplayName: "Upstream",
			Status: "active", PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateUser(ctx, users[i]); err != nil {
			t.Fatalf("create user %d: %v", i, err)
		}
	}

	const provider, subject = "github", "same-external-subject"
	link := &store.UpstreamIdentity{
		TenantID: tenants[0].ID, Provider: provider, Subject: subject, UserID: users[0].ID,
		Email: users[0].Email, CreatedAt: now, LastLoginAt: now,
	}
	if err := st.LinkUpstreamIdentity(ctx, link); err != nil {
		t.Fatalf("link tenant A: %v", err)
	}
	got, err := st.UpstreamIdentity(ctx, tenants[0].ID, provider, subject)
	if err != nil || got.UserID != users[0].ID {
		t.Fatalf("tenant A lookup = %+v, %v", got, err)
	}
	if _, err := st.UpstreamIdentity(ctx, tenants[1].ID, provider, subject); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tenant B saw tenant A identity: %v", err)
	}

	linkB := &store.UpstreamIdentity{
		TenantID: tenants[1].ID, Provider: provider, Subject: subject, UserID: users[1].ID,
		Email: users[1].Email, CreatedAt: now, LastLoginAt: now,
	}
	if err := st.LinkUpstreamIdentity(ctx, linkB); err != nil {
		t.Fatalf("link tenant B: %v", err)
	}
	gotA, err := st.UpstreamIdentity(ctx, tenants[0].ID, provider, subject)
	if err != nil || gotA.UserID != users[0].ID {
		t.Fatalf("tenant A identity changed: %+v, %v", gotA, err)
	}
	gotB, err := st.UpstreamIdentity(ctx, tenants[1].ID, provider, subject)
	if err != nil || gotB.UserID != users[1].ID {
		t.Fatalf("tenant B lookup = %+v, %v", gotB, err)
	}

	// A later login refreshes only the matching tenant row.
	linkB.Email = "updated@example.test"
	if err := st.LinkUpstreamIdentity(ctx, linkB); err != nil {
		t.Fatalf("refresh tenant B: %v", err)
	}
	gotA, _ = st.UpstreamIdentity(ctx, tenants[0].ID, provider, subject)
	gotB, _ = st.UpstreamIdentity(ctx, tenants[1].ID, provider, subject)
	if gotA.Email == linkB.Email || gotB.Email != linkB.Email {
		t.Fatalf("refresh crossed tenants: A=%q B=%q", gotA.Email, gotB.Email)
	}
}

func TestUpstreamIdentityPreflightDetectsOrphans(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "preflight-" + uuid.NewString()[:8], Name: "预检租户",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "preflight-" + uuid.NewString()[:8],
		Email: "preflight-" + uuid.NewString()[:8] + "@example.test", DisplayName: "Preflight",
		Status: "active", PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("user: %v", err)
	}
	if err := st.LinkUpstreamIdentity(ctx, &store.UpstreamIdentity{
		TenantID: tenant.ID, Provider: "github", Subject: "valid-subject", UserID: user.ID,
		Email: user.Email, CreatedAt: now, LastLoginAt: now,
	}); err != nil {
		t.Fatalf("valid link: %v", err)
	}
	if orphans, err := st.UpstreamIdentityPreflight(ctx); err != nil || len(orphans) != 0 {
		t.Fatalf("valid rows flagged: %+v, %v", orphans, err)
	}

	conn, err := pgx.Connect(ctx, os.Getenv("ATRIUM_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatalf("connect fixture: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `ALTER TABLE upstream_identity DROP CONSTRAINT upstream_identity_user_id_fkey`); err != nil {
		t.Fatalf("drop FK: %v", err)
	}
	orphanID := uuid.New()
	if _, err := conn.Exec(ctx, `
		INSERT INTO upstream_identity (tenant_id, provider, subject, user_id, email, created_at, last_login_at)
		VALUES ($1, 'github', 'orphan-subject', $2, '', $3, $3)`, tenant.ID, orphanID, now); err != nil {
		t.Fatalf("insert orphan: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, `DELETE FROM upstream_identity WHERE user_id = $1`, orphanID)
		_, _ = conn.Exec(ctx, `ALTER TABLE upstream_identity ADD CONSTRAINT upstream_identity_user_id_fkey FOREIGN KEY (user_id) REFERENCES app_user (id) ON DELETE CASCADE`)
	})
	orphans, err := st.UpstreamIdentityPreflight(ctx)
	if err != nil {
		t.Fatalf("preflight: %v", err)
	}
	if len(orphans) != 1 || orphans[0].UserID != orphanID || orphans[0].Subject != "orphan-subject" {
		t.Fatalf("orphans = %+v", orphans)
	}
}
