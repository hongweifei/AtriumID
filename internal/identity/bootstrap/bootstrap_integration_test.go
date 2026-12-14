//go:build integration

package bootstrap_test

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/bootstrap"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/migrations"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	st, err := store.Open(ctx, dsn, log)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st
}

func testConfig(t *testing.T) *config.Config {
	t.Helper()
	issuer, err := url.Parse("https://id.example.test")
	if err != nil {
		t.Fatalf("issuer: %v", err)
	}
	return &config.Config{
		Issuer: issuer,
		Password: config.PasswordConfig{
			MinLength: 12, MaxLength: 256, ReuseDepth: 5, MinClasses: 3,
			MaxAge: 180 * 24 * time.Hour,
		},
	}
}

func TestBootstrapCreatesAndRepeats(t *testing.T) {
	st := openStore(t)
	cfg := testConfig(t)
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	ctx := context.Background()
	slug := "boot-" + uuid.NewString()[:8]
	params := bootstrap.Params{
		TenantSlug:    slug,
		AdminUsername: "admin",
		ClientID:      "matrix-" + uuid.NewString()[:6],
		RedirectURIs:  []string{"https://matrix.example.test/oidc/callback"},
	}

	first, err := bootstrap.Run(ctx, st, cfg, params, log)
	if err != nil {
		t.Fatalf("first bootstrap: %v", err)
	}
	if !first.CreatedTenant || !first.CreatedAdmin || !first.CreatedClient {
		t.Fatalf("first run did not create everything: %+v", first)
	}
	if first.AdminPassword == "" || first.ClientSecret == "" {
		t.Fatal("first run withheld generated credentials")
	}
	tenant, err := st.TenantBySlug(ctx, slug)
	if err != nil {
		t.Fatalf("tenant: %v", err)
	}
	user, err := st.UserByID(ctx, first.AdminUserID)
	if err != nil {
		t.Fatalf("admin: %v", err)
	}
	ok, err := auth.VerifyPassword(user.PasswordHash, first.AdminPassword)
	if err != nil || !ok {
		t.Fatalf("generated password does not verify: %v", err)
	}
	client, err := st.ClientByClientID(ctx, params.ClientID)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	digest := sha256.Sum256([]byte(first.ClientSecret))
	if subtle.ConstantTimeCompare(digest[:], client.SecretHash) != 1 {
		t.Fatal("client secret hash mismatch")
	}
	bindings, err := st.BindingsForUser(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("bindings: %v", err)
	}
	if len(bindings) != 1 || bindings[0].RoleKey != "tenant.admin" {
		t.Fatalf("bindings = %+v", bindings)
	}
	identity, err := st.PlatformIdentityForUser(ctx, tenant.ID, user.ID)
	if err != nil || identity.PrimaryEmail != store.NormalizeEmail(user.Email) {
		t.Fatalf("bootstrap platform identity = %+v, %v", identity, err)
	}

	second, err := bootstrap.Run(ctx, st, cfg, params, log)
	if err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	if second.CreatedTenant || second.CreatedAdmin || second.CreatedClient {
		t.Fatalf("second run duplicated resources: %+v", second)
	}
	if second.AdminPassword != "" || second.ClientSecret != "" {
		t.Fatal("second run re-exposed secrets")
	}
	bindings, err = st.BindingsForUser(ctx, tenant.ID, user.ID)
	if err != nil || len(bindings) != 1 {
		t.Fatalf("bindings after repeat = %d, %v", len(bindings), err)
	}

	weak := params
	weak.TenantSlug = slug + "-weak"
	weak.ClientID = ""
	weak.AdminPassword = "short"
	if _, err := bootstrap.Run(ctx, st, cfg, weak, log); !errors.Is(err, auth.ErrPasswordTooShort) {
		t.Fatalf("weak password error = %v", err)
	}
}
