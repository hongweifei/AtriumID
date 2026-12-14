//go:build integration

package httpapi

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/identity/upstream"
	"github.com/atrium-platform/atrium/migrations"
)

func openUpstreamStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func TestUpstreamUserTenantIsolation(t *testing.T) {
	st := openUpstreamStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	const provider, subject = "github", "cross-tenant-subject"
	tenants := make([]*store.Tenant, 2)
	users := make([]*store.User, 2)
	for i := range tenants {
		tenants[i] = &store.Tenant{
			ID: uuid.New(), Slug: "upstream-http-" + uuid.NewString()[:8], Name: "外部登录租户",
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTenant(ctx, tenants[i]); err != nil {
			t.Fatalf("tenant %d: %v", i, err)
		}
		users[i] = &store.User{
			ID: uuid.New(), TenantID: tenants[i].ID, Username: "upstream-" + uuid.NewString()[:8],
			Email: "upstream-" + uuid.NewString()[:8] + "@example.test", DisplayName: "Upstream",
			Status: "active", PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateUser(ctx, users[i]); err != nil {
			t.Fatalf("user %d: %v", i, err)
		}
	}
	if err := st.LinkUpstreamIdentity(ctx, &store.UpstreamIdentity{
		TenantID: tenants[0].ID, Provider: provider, Subject: subject, UserID: users[0].ID,
		Email: users[0].Email, CreatedAt: now, LastLoginAt: now,
	}); err != nil {
		t.Fatalf("link tenant A: %v", err)
	}

	s := &Server{st: st, now: time.Now}
	request := &store.AuthRequest{TenantID: tenants[1].ID}
	identity := upstream.Identity{Subject: subject, Email: users[1].Email, EmailVerified: true}
	user, err := s.upstreamUser(ctx, request, provider, identity)
	if err != nil {
		t.Fatalf("tenant B upstream user: %v", err)
	}
	if user.ID != users[1].ID {
		t.Fatalf("tenant B resolved user %s, want %s", user.ID, users[1].ID)
	}
	gotA, err := st.UpstreamIdentity(ctx, tenants[0].ID, provider, subject)
	if err != nil || gotA.UserID != users[0].ID {
		t.Fatalf("tenant A link was modified: %+v, %v", gotA, err)
	}
	gotB, err := st.UpstreamIdentity(ctx, tenants[1].ID, provider, subject)
	if err != nil || gotB.UserID != users[1].ID {
		t.Fatalf("tenant B link = %+v, %v", gotB, err)
	}

	userA, err := s.upstreamUser(ctx, &store.AuthRequest{TenantID: tenants[0].ID}, provider,
		upstream.Identity{Subject: subject, Email: users[0].Email, EmailVerified: true})
	if err != nil || userA.ID != users[0].ID {
		t.Fatalf("tenant A upstream user = %+v, %v", userA, err)
	}
}

func TestUpstreamVerifiedEmailStampsVerification(t *testing.T) {
	st := openUpstreamStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "upstream-verify-" + uuid.NewString()[:8], Name: "外部验证租户",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	s := &Server{st: st, now: time.Now}
	verifiedEmail := "external-verified-" + uuid.NewString()[:8] + "@example.test"
	verifiedUser, err := s.upstreamUser(ctx, &store.AuthRequest{TenantID: tenant.ID}, "github",
		upstream.Identity{Subject: "verified-" + uuid.NewString(), Email: verifiedEmail, EmailVerified: true})
	if err != nil {
		t.Fatalf("verified upstream user: %v", err)
	}
	storedVerified, err := st.UserByID(ctx, verifiedUser.ID)
	if err != nil || storedVerified.EmailVerifiedAt == nil {
		t.Fatalf("verified creation = %+v, %v", storedVerified, err)
	}
	unverifiedUser, err := s.upstreamUser(ctx, &store.AuthRequest{TenantID: tenant.ID}, "qq",
		upstream.Identity{Subject: "unverified-" + uuid.NewString(), Email: "external-unverified-" + uuid.NewString()[:8] + "@example.test"})
	if err != nil {
		t.Fatalf("unverified upstream user: %v", err)
	}
	storedUnverified, err := st.UserByID(ctx, unverifiedUser.ID)
	if err != nil || storedUnverified.EmailVerifiedAt != nil {
		t.Fatalf("unverified creation = %+v, %v", storedUnverified, err)
	}
	// The verified creation carries the directory link its email policy requires.
	if _, err := st.PlatformIdentityForUser(ctx, tenant.ID, verifiedUser.ID); err != nil {
		t.Fatalf("verified upstream account has no platform identity: %v", err)
	}
	if _, err := st.PlatformIdentityForUser(ctx, tenant.ID, unverifiedUser.ID); err != nil {
		t.Fatalf("unverified upstream account has no platform identity: %v", err)
	}
}
