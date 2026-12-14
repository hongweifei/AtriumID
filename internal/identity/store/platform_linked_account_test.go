package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func linkedTestUser(t *testing.T, st *store.Store, tenantID uuid.UUID, username, email string, now time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: username, Email: email,
		DisplayName: "Linked Account", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func TestActivePlatformLinkedAccounts(t *testing.T) {
	st := clientPlatformStore(t)
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenantA := testTenant(t, st, now)
	tenantB := testTenant(t, st, now)
	tenantC := testTenant(t, st, now)
	email := "linked-" + uuid.NewString()[:8] + "@example.test"
	userA := linkedTestUser(t, st, tenantA.ID, "a-"+uuid.NewString()[:8], email, now)
	userB := linkedTestUser(t, st, tenantB.ID, "b-"+uuid.NewString()[:8], email, now)
	userC := linkedTestUser(t, st, tenantC.ID, "c-"+uuid.NewString()[:8], "other-"+uuid.NewString()[:8]+"@example.test", now)

	identityA, err := st.PlatformIdentityForUser(ctx, tenantA.ID, userA.ID)
	if err != nil {
		t.Fatalf("identity A: %v", err)
	}
	identityB, err := st.PlatformIdentityForUser(ctx, tenantB.ID, userB.ID)
	if err != nil {
		t.Fatalf("identity B: %v", err)
	}
	if identityA.ID != identityB.ID {
		t.Fatalf("same email linked to different identities: %s %s", identityA.ID, identityB.ID)
	}
	identityC, err := st.PlatformIdentityForUser(ctx, tenantC.ID, userC.ID)
	if err != nil {
		t.Fatalf("identity C: %v", err)
	}

	accounts, err := st.ActivePlatformLinkedAccounts(ctx, identityA.ID)
	if err != nil {
		t.Fatalf("list active accounts: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("accounts = %+v", accounts)
	}
	seen := map[uuid.UUID]bool{}
	for _, account := range accounts {
		seen[account.UserID] = true
		if account.TenantSlug == "" || account.TenantName == "" || account.TenantStatus != "active" ||
			account.Username == "" || account.UserStatus != "active" {
			t.Fatalf("account not enriched: %+v", account)
		}
	}
	if !seen[userA.ID] || !seen[userB.ID] {
		t.Fatalf("accounts = %+v", accounts)
	}

	exact, err := st.ActivePlatformLinkedAccount(ctx, identityA.ID, tenantB.ID, userB.ID)
	if err != nil || exact.UserID != userB.ID || exact.TenantID != tenantB.ID {
		t.Fatalf("exact account = %+v, %v", exact, err)
	}
	byTenant, err := st.ActivePlatformLinkedAccountForTenant(ctx, identityA.ID, tenantA.ID)
	if err != nil || byTenant.UserID != userA.ID {
		t.Fatalf("tenant account = %+v, %v", byTenant, err)
	}
	if _, err := st.ActivePlatformLinkedAccount(ctx, identityA.ID, tenantC.ID, userC.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unlinked account error = %v", err)
	}
	if _, err := st.ActivePlatformLinkedAccount(ctx, identityA.ID, tenantA.ID, userC.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("wrong-tenant account error = %v", err)
	}
	if identityC.ID == identityA.ID {
		t.Fatal("unlinked account shares the identity")
	}

	if err := st.SetUserStatus(ctx, userB.ID, "disabled", now, nil); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	accounts, err = st.ActivePlatformLinkedAccounts(ctx, identityA.ID)
	if err != nil || len(accounts) != 1 || accounts[0].UserID != userA.ID {
		t.Fatalf("accounts after disable = %+v, %v", accounts, err)
	}
	if _, err := st.ActivePlatformLinkedAccount(ctx, identityA.ID, tenantB.ID, userB.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled account error = %v", err)
	}
	if _, err := st.ActivePlatformLinkedAccountForTenant(ctx, identityA.ID, tenantB.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled tenant account error = %v", err)
	}
}
