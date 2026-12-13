package config

import (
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
