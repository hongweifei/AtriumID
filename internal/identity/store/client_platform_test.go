package store_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/migrations"
)

func clientPlatformStore(t *testing.T) *store.Store {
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

func testTenant(t *testing.T, st *store.Store, now time.Time) *store.Tenant {
	t.Helper()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "clients-" + uuid.NewString()[:8], Name: "客户端测试",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	return tenant
}

func testUser(t *testing.T, st *store.Store, tenantID uuid.UUID, now time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "user-" + uuid.NewString()[:8],
		Email: "client-test@example.test", DisplayName: "Client Test", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func testClient(t *testing.T, st *store.Store, tenantID uuid.UUID, clientID string, now time.Time) *store.Client {
	t.Helper()
	client := &store.Client{
		ID: uuid.New(), TenantID: tenantID, ClientID: clientID, Name: clientID, IsPublic: true,
		RedirectURIs: []string{"https://app.example.com/callback"},
		GrantTypes:   []string{"authorization_code", "refresh_token"},
		Scopes:       []string{"openid", "profile", "offline_access"},
		RequirePKCE:  true, CreatedAt: now,
	}
	if err := st.CreateClient(context.Background(), client); err != nil {
		t.Fatalf("create client: %v", err)
	}
	return client
}

func TestClientUpdateAndSecretRotation(t *testing.T) {
	st := clientPlatformStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := testTenant(t, st, now)
	client := testClient(t, st, tenant.ID, "app-"+uuid.NewString()[:8], now)

	updated := *client
	updated.Name = "Updated"
	updated.RedirectURIs = []string{"https://app.example.com/new-callback"}
	updated.PostLogoutRedirectURIs = []string{"https://app.example.com/"}
	updated.Scopes = []string{"openid", "email"}
	updated.BackchannelLogoutURI = "https://app.example.com/backchannel"
	oldHash := bytes.Repeat([]byte{1}, 32)
	updated.SecretHash = oldHash
	if err := st.UpdateClient(ctx, tenant.ID, &updated); err != nil {
		t.Fatalf("update client: %v", err)
	}
	loaded, err := st.ClientByClientID(ctx, client.ClientID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if loaded.Name != "Updated" || len(loaded.RedirectURIs) != 1 || loaded.RedirectURIs[0] != "https://app.example.com/new-callback" {
		t.Fatalf("client = %+v", loaded)
	}
	if loaded.BackchannelLogoutURI != "https://app.example.com/backchannel" || len(loaded.PostLogoutRedirectURIs) != 1 {
		t.Fatalf("client = %+v", loaded)
	}
	if !bytes.Equal(loaded.SecretHash, oldHash) {
		t.Fatal("secret hash was not persisted")
	}

	loaded.SecretHash = bytes.Repeat([]byte{2}, 32)
	if err := st.UpdateClient(ctx, tenant.ID, loaded); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	rotated, err := st.ClientByClientID(ctx, client.ClientID)
	if err != nil {
		t.Fatalf("reload rotated: %v", err)
	}
	if bytes.Equal(rotated.SecretHash, oldHash) {
		t.Fatal("old secret hash remained after rotation")
	}
	if !bytes.Equal(rotated.SecretHash, bytes.Repeat([]byte{2}, 32)) {
		t.Fatal("new secret hash not stored")
	}

	otherTenant := testTenant(t, st, now)
	if err := st.UpdateClient(ctx, otherTenant.ID, loaded); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant update error = %v", err)
	}
}

func TestRegistrationTokenLifecycle(t *testing.T) {
	st := clientPlatformStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := testTenant(t, st, now)
	record := &store.ClientRegistrationToken{
		ID: uuid.New(), TenantID: tenant.ID, Label: "CI", CreatedAt: now,
	}
	hash := []byte("registration-token-hash")
	if err := st.CreateClientRegistrationToken(ctx, record, hash); err != nil {
		t.Fatalf("create token: %v", err)
	}
	found, err := st.ClientRegistrationTokenByHash(ctx, hash)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if found.ID != record.ID || found.RevokedAt != nil || found.Label != "CI" {
		t.Fatalf("token = %+v", found)
	}
	tokens, err := st.ListClientRegistrationTokens(ctx, tenant.ID)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("list = %v, %v", tokens, err)
	}
	if err := st.RevokeClientRegistrationToken(ctx, tenant.ID, record.ID, now); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	found, err = st.ClientRegistrationTokenByHash(ctx, hash)
	if err != nil {
		t.Fatalf("lookup revoked: %v", err)
	}
	if found.RevokedAt == nil {
		t.Fatal("revoked token has no revoked_at")
	}
	otherTenant := testTenant(t, st, now)
	if err := st.RevokeClientRegistrationToken(ctx, otherTenant.ID, record.ID, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant revoke error = %v", err)
	}
}

func TestClientRoleIsolation(t *testing.T) {
	st := clientPlatformStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := testTenant(t, st, now)
	user := testUser(t, st, tenant.ID, now)
	first := testClient(t, st, tenant.ID, "first-"+uuid.NewString()[:8], now)
	second := testClient(t, st, tenant.ID, "second-"+uuid.NewString()[:8], now)

	createRole := func(clientID, key string) *store.ClientRole {
		role := &store.ClientRole{
			ID: uuid.New(), ClientID: clientID, Key: key, Name: key, CreatedAt: now,
		}
		if err := st.CreateClientRole(ctx, role); err != nil {
			t.Fatalf("create role: %v", err)
		}
		return role
	}
	firstRole := createRole(first.ClientID, "report.viewer")
	secondRole := createRole(second.ClientID, "billing.admin")
	duplicate := *firstRole
	duplicate.ID = uuid.New()
	if err := st.CreateClientRole(ctx, &duplicate); !store.IsUniqueViolation(err) {
		t.Fatalf("duplicate role error = %v", err)
	}
	for _, role := range []*store.ClientRole{firstRole, secondRole} {
		clientID := role.ClientID
		if err := st.CreateClientRoleBinding(ctx, tenant.ID, clientID, user.ID, role.ID, now); err != nil {
			t.Fatalf("bind: %v", err)
		}
	}
	if err := st.CreateClientRoleBinding(ctx, tenant.ID, first.ClientID, user.ID, firstRole.ID, now); err != nil {
		t.Fatalf("repeat bind should be idempotent: %v", err)
	}
	firstKeys, err := st.ClientRoleKeys(ctx, tenant.ID, user.ID, first.ClientID)
	if err != nil {
		t.Fatalf("first keys: %v", err)
	}
	if len(firstKeys) != 1 || firstKeys[0] != "report.viewer" {
		t.Fatalf("first app roles = %v", firstKeys)
	}
	secondKeys, err := st.ClientRoleKeys(ctx, tenant.ID, user.ID, second.ClientID)
	if err != nil {
		t.Fatalf("second keys: %v", err)
	}
	if len(secondKeys) != 1 || secondKeys[0] != "billing.admin" {
		t.Fatalf("second app roles = %v", secondKeys)
	}
	unknownKeys, err := st.ClientRoleKeys(ctx, tenant.ID, user.ID, "unknown-client")
	if err != nil {
		t.Fatalf("unknown keys: %v", err)
	}
	if len(unknownKeys) != 0 {
		t.Fatalf("unknown client app roles = %v", unknownKeys)
	}

	foreignTenant := testTenant(t, st, now)
	foreignUser := testUser(t, st, foreignTenant.ID, now)
	if err := st.CreateClientRoleBinding(ctx, foreignTenant.ID, first.ClientID, foreignUser.ID, firstRole.ID, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-tenant binding error = %v", err)
	}
	if err := st.CreateClientRoleBinding(ctx, tenant.ID, second.ClientID, user.ID, firstRole.ID, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-client binding error = %v", err)
	}

	if err := st.DeleteClientRoleBinding(ctx, first.ClientID, user.ID, firstRole.ID); err != nil {
		t.Fatalf("unbind: %v", err)
	}
	firstKeys, err = st.ClientRoleKeys(ctx, tenant.ID, user.ID, first.ClientID)
	if err != nil {
		t.Fatalf("keys after unbind: %v", err)
	}
	if len(firstKeys) != 0 {
		t.Fatalf("app roles after unbind = %v", firstKeys)
	}
}
