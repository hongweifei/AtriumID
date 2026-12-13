//go:build integration

package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	atriumoidc "github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/migrations"
)

func openClaimsStore(t *testing.T) *store.Store {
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

func claimsTestIssuer(t *testing.T) *atriumoidc.Issuer {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	if err := os.WriteFile(filepath.Join(dir, "signing.pem"), pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	keyring, err := atriumoidc.LoadKeyring(dir)
	if err != nil {
		t.Fatalf("keyring: %v", err)
	}
	return atriumoidc.NewIssuer(keyring, "https://id.example.test", "atrium", 5*time.Second)
}

func TestUserinfoClaimsGatingAndTenantBinding(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenants := make([]*store.Tenant, 2)
	users := make([]*store.User, 2)
	for index := range tenants {
		tenants[index] = &store.Tenant{
			ID: uuid.New(), Slug: "claims-http-" + uuid.NewString()[:8], Name: "声明测试租户",
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTenant(ctx, tenants[index]); err != nil {
			t.Fatalf("tenant %d: %v", index, err)
		}
		users[index] = &store.User{
			ID: uuid.New(), TenantID: tenants[index].ID, Username: "claims-" + uuid.NewString()[:8],
			Email: "claims-" + uuid.NewString()[:8] + "@example.test", DisplayName: "Claims",
			Status: "active", PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
			PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateUser(ctx, users[index]); err != nil {
			t.Fatalf("user %d: %v", index, err)
		}
	}
	session := &store.Session{
		ID: uuid.New(), TenantID: tenants[1].ID, UserID: users[1].ID, ClientID: "matrix",
		AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:mfa", SourceIP: "203.0.113.9",
		UserAgent: "test", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(30 * time.Minute), AbsoluteExpiresAt: now.Add(12 * time.Hour),
	}
	if err := st.CreateSession(ctx, session); err != nil {
		t.Fatalf("session: %v", err)
	}

	server := &Server{st: st, issuer: claimsTestIssuer(t), now: time.Now, log: slog.New(slog.DiscardHandler)}
	call := func(mode string, subject, tenantID uuid.UUID, sessionID, scope string) (*httptest.ResponseRecorder, map[string]json.RawMessage) {
		server.cfg = &config.Config{Token: config.TokenConfig{AuthorizationClaims: mode}}
		access, err := server.issuer.SignAccess(atriumoidc.AccessClaims{
			Subject: subject.String(), Audience: []string{"atrium"}, Expiry: now.Add(time.Minute).Unix(),
			IssuedAt: now.Unix(), JTI: uuid.NewString(), TenantID: tenantID.String(), Scope: scope,
			SessionID: sessionID,
		})
		if err != nil {
			t.Fatalf("sign access: %v", err)
		}
		request := httptest.NewRequest(http.MethodGet, "/userinfo", nil)
		request.Header.Set("Authorization", "Bearer "+access)
		recorder := httptest.NewRecorder()
		server.userinfo(recorder, request)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return recorder, body
	}

	recorder, body := call(config.AuthorizationClaimsAlways, users[1].ID, tenants[0].ID, "", "openid")
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("cross-tenant status = %d", recorder.Code)
	}
	if detail := string(body["detail"]); detail != `"访问令牌与账号租户不匹配"` {
		t.Fatalf("cross-tenant detail = %s", detail)
	}

	recorder, body = call(config.AuthorizationClaimsAlways, users[0].ID, tenants[0].ID, "", "openid")
	if recorder.Code != http.StatusOK {
		t.Fatalf("always mode status = %d", recorder.Code)
	}
	for _, name := range []string{"roles", "groups", "org_units", "permissions"} {
		if _, ok := body[name]; !ok {
			t.Fatalf("always mode omitted %q: %s", name, recorder.Body.String())
		}
	}
	identity, err := st.PlatformIdentityForUser(ctx, tenants[0].ID, users[0].ID)
	if err != nil || identity == nil {
		t.Fatalf("platform identity: %v", err)
	}
	if got := string(body["platform_id"]); got != `"`+identity.ID.String()+`"` {
		t.Fatalf("userinfo platform_id = %s", got)
	}

	recorder, body = call(config.AuthorizationClaimsScope, users[0].ID, tenants[0].ID, "", "openid profile")
	if recorder.Code != http.StatusOK {
		t.Fatalf("scope mode status = %d", recorder.Code)
	}
	for _, name := range []string{"roles", "groups", "org_units", "permissions"} {
		if _, ok := body[name]; ok {
			t.Fatalf("scope mode included %q without authorization scope: %s", name, recorder.Body.String())
		}
	}

	recorder, body = call(config.AuthorizationClaimsScope, users[0].ID, tenants[0].ID, "", "openid authorization")
	if recorder.Code != http.StatusOK {
		t.Fatalf("authorized scope status = %d", recorder.Code)
	}
	for _, name := range []string{"roles", "groups", "org_units", "permissions"} {
		if _, ok := body[name]; !ok {
			t.Fatalf("authorized scope omitted %q: %s", name, recorder.Body.String())
		}
	}

	recorder, body = call(config.AuthorizationClaimsAlways, users[0].ID, tenants[0].ID, session.ID.String(), "openid")
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("cross-tenant session status = %d", recorder.Code)
	}
	if detail := string(body["detail"]); detail != `"登录会话与访问令牌租户不匹配"` {
		t.Fatalf("cross-tenant session detail = %s", detail)
	}
}
