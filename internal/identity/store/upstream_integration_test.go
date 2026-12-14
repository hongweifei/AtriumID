//go:build integration

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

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
