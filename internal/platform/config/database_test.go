package config

import (
	"strings"
	"testing"
)

func TestLoadValidatesLibSQLAuthToken(t *testing.T) {
	setMinimalConfigEnv(t)
	t.Setenv("ATRIUM_DATABASE_URL", "libsql://example.turso.io")
	t.Setenv("ATRIUM_DATABASE_AUTH_TOKEN", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ATRIUM_DATABASE_AUTH_TOKEN") {
		t.Fatalf("missing token error = %v", err)
	}
	t.Setenv("ATRIUM_DATABASE_AUTH_TOKEN", "turso-token")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load with token: %v", err)
	}
	if cfg.DatabaseURL != "libsql://example.turso.io" || cfg.DatabaseAuthToken != "turso-token" {
		t.Fatalf("database config = %q / %q", cfg.DatabaseURL, cfg.DatabaseAuthToken)
	}
}
