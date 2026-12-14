package config

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func setMinimalConfigEnv(t *testing.T) {
	t.Setenv("ATRIUM_DATABASE_URL", "postgres://atrium:atrium@127.0.0.1:5432/atrium?sslmode=disable")
	t.Setenv("ATRIUM_ISSUER", "https://id.example.com")
	t.Setenv("ATRIUM_INSECURE_HTTP", "true")
	t.Setenv("ATRIUM_FIELD_KEY", "from-env")
	t.Setenv("ATRIUM_ADMIN_TOKEN_SHA256", "0000000000000000000000000000000000000000000000000000000000000000")
}

func TestLoadResolvesSecretsFromFileProvider(t *testing.T) {
	setMinimalConfigEnv(t)
	path := filepath.Join(t.TempDir(), "secrets.env")
	if err := os.WriteFile(path, []byte(
		"ATRIUM_FIELD_KEY=from-file\n"+
			"ATRIUM_SMTP_USERNAME=mailer\n"+
			"ATRIUM_SMTP_PASSWORD=mail-secret\n"+
			"ATRIUM_JML_SECRET=jml-secret\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATRIUM_SECRETS_PROVIDER", "file")
	t.Setenv("ATRIUM_SECRETS_FILE", path)
	t.Setenv("ATRIUM_SECRETS_STRICT_PERMISSIONS", "true")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FieldKey != "from-file" {
		t.Fatalf("field key = %q", cfg.FieldKey)
	}
	if cfg.SMTP.Username != "mailer" || cfg.SMTP.Password != "mail-secret" {
		t.Fatalf("SMTP credentials = %q/%q", cfg.SMTP.Username, cfg.SMTP.Password)
	}
	if cfg.JMLSecret != "jml-secret" {
		t.Fatalf("jml secret = %q", cfg.JMLSecret)
	}
	if cfg.Secrets.Provider != "file" {
		t.Fatalf("secrets provider = %q", cfg.Secrets.Provider)
	}
}

func TestLoadRejectsUnknownSecretProvider(t *testing.T) {
	setMinimalConfigEnv(t)
	t.Setenv("ATRIUM_SECRETS_PROVIDER", "kms")
	if _, err := Load(); err == nil {
		t.Fatal("unknown secret provider accepted")
	}
}

func TestParseOrigins(t *testing.T) {
	origins, err := parseOrigins("https://app.example.com, http://localhost:5173")
	if err != nil {
		t.Fatal(err)
	}
	if len(origins) != 2 || origins[0] != "https://app.example.com" || origins[1] != "http://localhost:5173" {
		t.Fatalf("origins = %#v", origins)
	}
	if _, err := parseOrigins("http://app.example.com"); err == nil {
		t.Fatal("plain HTTP origin accepted")
	}
	if _, err := parseOrigins("https://app.example.com/path"); err == nil {
		t.Fatal("origin with path accepted")
	}
}

func TestLoadResolvesSecretsFromVault(t *testing.T) {
	setMinimalConfigEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/kv/data/team/atrium" || r.Header.Get("X-Vault-Namespace") != "team-a" {
			t.Errorf("vault request path=%q namespace=%q", r.URL.Path, r.Header.Get("X-Vault-Namespace"))
		}
		fmt.Fprint(w, `{"data":{"data":{"ATRIUM_FIELD_KEY":"from-vault","ATRIUM_SMTP_PASSWORD":"vault-mail"}}}`)
	}))
	defer server.Close()
	t.Setenv("ATRIUM_SECRETS_PROVIDER", "vault")
	t.Setenv("ATRIUM_VAULT_ADDRESS", server.URL)
	t.Setenv("ATRIUM_VAULT_TOKEN", "test-token")
	t.Setenv("ATRIUM_VAULT_MOUNT", "kv")
	t.Setenv("ATRIUM_VAULT_PATH", "team/atrium")
	t.Setenv("ATRIUM_VAULT_NAMESPACE", "team-a")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.FieldKey != "from-vault" || cfg.SMTP.Password != "vault-mail" {
		t.Fatalf("field key=%q smtp password=%q", cfg.FieldKey, cfg.SMTP.Password)
	}
	if cfg.Secrets.Provider != "vault" || cfg.Secrets.VaultMount != "kv" || cfg.Secrets.VaultPath != "team/atrium" {
		t.Fatalf("secrets meta = %#v", cfg.Secrets)
	}
}

func TestLoadRejectsVaultWithoutAddress(t *testing.T) {
	setMinimalConfigEnv(t)
	t.Setenv("ATRIUM_SECRETS_PROVIDER", "vault")
	t.Setenv("ATRIUM_VAULT_TOKEN", "test-token")
	if _, err := Load(); err == nil {
		t.Fatal("vault provider without address accepted")
	}
}

func TestAuthorizationClaimsMode(t *testing.T) {
	setMinimalConfigEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if cfg.Token.AuthorizationClaims != AuthorizationClaimsAlways {
		t.Fatalf("default mode = %q", cfg.Token.AuthorizationClaims)
	}
	t.Setenv("ATRIUM_AUTHORIZATION_CLAIMS", AuthorizationClaimsScope)
	cfg, err = Load()
	if err != nil {
		t.Fatalf("load scope mode: %v", err)
	}
	if cfg.Token.AuthorizationClaims != AuthorizationClaimsScope {
		t.Fatalf("scope mode = %q", cfg.Token.AuthorizationClaims)
	}
	t.Setenv("ATRIUM_AUTHORIZATION_CLAIMS", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("invalid claims mode accepted")
	}
}

func TestValidateSyncReplayBatchLimit(t *testing.T) {
	for _, limit := range []int{1, 100, 1000} {
		if err := validateSyncReplayBatchLimit(limit); err != nil {
			t.Fatalf("limit %d rejected: %v", limit, err)
		}
	}
	for _, limit := range []int{-1, 0, 1001} {
		if err := validateSyncReplayBatchLimit(limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
}

func TestLoadRejectsInvalidReplayBatchLimit(t *testing.T) {
	setMinimalConfigEnv(t)
	t.Setenv("ATRIUM_SYNC_REPLAY_BATCH_LIMIT", "1001")
	if _, err := Load(); err == nil {
		t.Fatal("invalid replay batch limit accepted")
	}
	t.Setenv("ATRIUM_SYNC_REPLAY_BATCH_LIMIT", "250")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.ReplayBatchLimit != 250 {
		t.Fatalf("limit = %d", cfg.Sync.ReplayBatchLimit)
	}
	t.Setenv("ATRIUM_SYNC_REPLAY_BATCH_LIMIT", "")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.ReplayBatchLimit != 100 {
		t.Fatalf("default limit = %d", cfg.Sync.ReplayBatchLimit)
	}
}

func TestPlatformEmailLinkPolicy(t *testing.T) {
	setMinimalConfigEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load defaults: %v", err)
	}
	if cfg.PlatformEmailLinkPolicy != PlatformEmailLinkVerified {
		t.Fatalf("default policy = %q", cfg.PlatformEmailLinkPolicy)
	}
	for _, policy := range []string{PlatformEmailLinkAll, PlatformEmailLinkVerified, PlatformEmailLinkManual} {
		t.Setenv("ATRIUM_PLATFORM_EMAIL_LINK_POLICY", policy)
		cfg, err = Load()
		if err != nil {
			t.Fatalf("load %q: %v", policy, err)
		}
		if cfg.PlatformEmailLinkPolicy != policy {
			t.Fatalf("policy = %q, want %q", cfg.PlatformEmailLinkPolicy, policy)
		}
	}
	t.Setenv("ATRIUM_PLATFORM_EMAIL_LINK_POLICY", "sometimes")
	if _, err := Load(); err == nil {
		t.Fatal("invalid email link policy accepted")
	}
}
