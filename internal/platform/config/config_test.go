package config

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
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
	cfg, err = LoadWith(map[string]string{"ATRIUM_AUTHORIZATION_CLAIMS": AuthorizationClaimsScope})
	if err != nil {
		t.Fatalf("load scope mode: %v", err)
	}
	if cfg.Token.AuthorizationClaims != AuthorizationClaimsScope {
		t.Fatalf("scope mode = %q", cfg.Token.AuthorizationClaims)
	}
	if _, err := LoadWith(map[string]string{"ATRIUM_AUTHORIZATION_CLAIMS": "sometimes"}); err == nil {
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
	if _, err := LoadWith(map[string]string{"ATRIUM_SYNC_REPLAY_BATCH_LIMIT": "1001"}); err == nil {
		t.Fatal("invalid replay batch limit accepted")
	}
	cfg, err := LoadWith(map[string]string{"ATRIUM_SYNC_REPLAY_BATCH_LIMIT": "250"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Sync.ReplayBatchLimit != 250 {
		t.Fatalf("limit = %d", cfg.Sync.ReplayBatchLimit)
	}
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
		cfg, err = LoadWith(map[string]string{"ATRIUM_PLATFORM_EMAIL_LINK_POLICY": policy})
		if err != nil {
			t.Fatalf("load %q: %v", policy, err)
		}
		if cfg.PlatformEmailLinkPolicy != policy {
			t.Fatalf("policy = %q, want %q", cfg.PlatformEmailLinkPolicy, policy)
		}
	}
	if _, err := LoadWith(map[string]string{"ATRIUM_PLATFORM_EMAIL_LINK_POLICY": "sometimes"}); err == nil {
		t.Fatal("invalid email link policy accepted")
	}
}

func setMatrixControlEnv(t *testing.T, asToken, hsToken, manage string) {
	t.Helper()
	t.Setenv("ATRIUM_MATRIX_AS_TOKEN", asToken)
	t.Setenv("ATRIUM_MATRIX_HS_TOKEN", hsToken)
	t.Setenv("ATRIUM_MATRIX_MANAGE", manage)
	t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", "")
	t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", "")
	t.Setenv("ATRIUM_MATRIX_CONTROL_URL", "")
	t.Setenv("ATRIUM_MATRIX_CONTROL_TOKEN", "")
}

func matrixControlTree(t *testing.T) (script, deployDir string) {
	t.Helper()
	root := t.TempDir()
	deployDir = filepath.Join(root, "matrix")
	if err := os.MkdirAll(deployDir, 0o700); err != nil {
		t.Fatal(err)
	}
	script = filepath.Join(deployDir, "control.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", script)
	t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", deployDir)
	return script, deployDir
}

func TestMatrixControlConfig(t *testing.T) {
	t.Run("missing script with default disables management", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "")
		missing := filepath.Join(t.TempDir(), "matrix", "control.sh")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missing)
		t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", filepath.Dir(missing))
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.Manage {
			t.Fatal("management defaulted to enabled without a control script")
		}
	})

	t.Run("missing script with explicit true fails", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		missing := filepath.Join(t.TempDir(), "matrix", "control.sh")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missing)
		t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", filepath.Dir(missing))
		if _, err := Load(); err == nil {
			t.Fatal("management with a missing control script was accepted")
		}
	})

	t.Run("existing script with explicit true enables management", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		script, deployDir := matrixControlTree(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("management was not enabled by an existing control script")
		}
		if cfg.Matrix.ControlScript != script || cfg.Matrix.DeployDir != deployDir {
			t.Fatalf("paths = %q / %q", cfg.Matrix.ControlScript, cfg.Matrix.DeployDir)
		}
	})

	t.Run("disabled without local script or remote", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "", "", "")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.Manage {
			t.Fatal("management defaulted to enabled without local or remote control")
		}
	})

	t.Run("explicitly disabled with tokens", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "false")
		matrixControlTree(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.Manage {
			t.Fatal("ATRIUM_MATRIX_MANAGE=false was ignored")
		}
	})

	t.Run("core with local script and explicit true enables management without tokens", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "", "", "true")
		matrixControlTree(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("local control script did not enable management without AS/HS tokens")
		}
	})

	t.Run("explicit true allows local management without tokens", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "", "", "true")
		matrixControlTree(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("explicit local management without AS/HS tokens was disabled")
		}
	})

	t.Run("absolute overrides", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		script, deployDir := matrixControlTree(t)
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.DeployDir != deployDir || cfg.Matrix.ControlScript != script {
			t.Fatalf("override = %q / %q", cfg.Matrix.DeployDir, cfg.Matrix.ControlScript)
		}
	})

	t.Run("invalid manage value", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "sometimes")
		matrixControlTree(t)
		if _, err := Load(); err == nil {
			t.Fatal("invalid boolean accepted")
		}
	})

	t.Run("sync service ignores control plane", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", "/")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", "/")
		if _, err := LoadSyncWith(map[string]string{
			"ATRIUM_MATRIX_HOMESERVER_URL": "http://127.0.0.1:8008",
			"ATRIUM_MATRIX_AS_TOKEN":       "as-token",
			"ATRIUM_MATRIX_HS_TOKEN":       "hs-token",
		}); err != nil {
			t.Fatalf("LoadSync rejected matrix control settings: %v", err)
		}
	})
}

func TestDefaultMatrixManage(t *testing.T) {
	cases := []struct {
		name             string
		localScript      bool
		remoteConfigured bool
		explicit         string
		euid             int
		goos             string
		want             bool
		wantErr          bool
	}{
		{name: "root local script", localScript: true, euid: 0, goos: "linux", want: true},
		{name: "non-root local script", localScript: true, euid: 1000, goos: "linux", want: false},
		{name: "root without local script", euid: 0, goos: "linux", want: false},
		{name: "non-root remote", remoteConfigured: true, euid: 1000, goos: "linux", want: true},
		{name: "non-root remote on windows", remoteConfigured: true, euid: 1000, goos: "windows", want: true},
		{name: "root local script on windows", localScript: true, euid: 0, goos: "windows", want: false},
		{name: "explicit true non-root local script", localScript: true, explicit: "true", euid: 1000, goos: "linux", want: true},
		{name: "explicit true on windows", localScript: true, explicit: "true", euid: 1000, goos: "windows", want: true},
		{name: "explicit false root remote", remoteConfigured: true, explicit: "false", euid: 0, goos: "linux", want: false},
		{name: "explicit false root local script", localScript: true, explicit: "false", euid: 0, goos: "linux", want: false},
		{name: "remote wins over non-root local script", localScript: true, remoteConfigured: true, euid: 1000, goos: "linux", want: true},
		{name: "invalid explicit", explicit: "sometimes", euid: 0, goos: "linux", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := defaultMatrixManage(tc.localScript, tc.remoteConfigured, tc.explicit, tc.euid, tc.goos)
			if tc.wantErr {
				if err == nil {
					t.Fatal("invalid ATRIUM_MATRIX_MANAGE was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("Manage = %v, want %v", got, tc.want)
			}
		})
	}
}

func setRemoteMatrixControl(t *testing.T, rawURL, token string) {
	t.Helper()
	t.Setenv("ATRIUM_MATRIX_CONTROL_URL", rawURL)
	t.Setenv("ATRIUM_MATRIX_CONTROL_TOKEN", token)
}

func TestMatrixRemoteControlConfig(t *testing.T) {
	missingScript := func(t *testing.T) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "matrix", "control.sh")
		t.Setenv("ATRIUM_MATRIX_DEPLOY_DIR", filepath.Dir(path))
		return path
	}

	t.Run("remote default enables management without local script", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "")
		script := missingScript(t)
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", script)
		setRemoteMatrixControl(t, "https://control.example.com/api", "remote-token")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("remote control plane did not enable management")
		}
		if cfg.Matrix.ControlURL != "https://control.example.com/api" || cfg.Matrix.ControlToken != "remote-token" {
			t.Fatalf("remote settings = %q / %q", cfg.Matrix.ControlURL, cfg.Matrix.ControlToken)
		}
	})

	t.Run("remote explicit enables management", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "http://control.internal:8080", "remote-token")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("explicit management with remote control was disabled")
		}
	})

	t.Run("remote default enables management without sync tokens", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "", "", "")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "https://control.example.com/api", "remote-token")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("remote control plane did not enable management without AS/HS tokens")
		}
	})

	t.Run("remote missing token stays disabled by default", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "https://control.example.com/api", "")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.Manage {
			t.Fatal("remote control without a token enabled management")
		}
	})

	t.Run("remote missing token with explicit true fails", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "https://control.example.com/api", "")
		if _, err := Load(); err == nil {
			t.Fatal("remote control without a token was accepted")
		}
	})

	t.Run("invalid remote URLs stay disabled by default", func(t *testing.T) {
		for _, rawURL := range []string{
			"ftp://control.example.com",
			"/relative/control",
			"https:///missing-host",
			"https://control.example.com/api?tenant=1",
			"https://control.example.com/api?",
			"https://control.example.com/api#fragment",
			"https://control.example.com/api#",
		} {
			t.Run(rawURL, func(t *testing.T) {
				setMinimalConfigEnv(t)
				setMatrixControlEnv(t, "as-token", "hs-token", "")
				t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
				setRemoteMatrixControl(t, rawURL, "remote-token")
				cfg, err := Load()
				if err != nil {
					t.Fatalf("invalid URL rejected before explicit enable: %v", err)
				}
				if cfg.Matrix.Manage {
					t.Fatal("invalid remote URL enabled management")
				}
			})
		}
	})

	t.Run("invalid remote URL with explicit true fails", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "https://control.example.com/api?tenant=1", "remote-token")
		if _, err := Load(); err == nil {
			t.Fatal("invalid remote URL was accepted")
		}
	})

	t.Run("explicit local script takes precedence over remote", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "true")
		matrixControlTree(t)
		setRemoteMatrixControl(t, "not a url", "")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Matrix.Manage {
			t.Fatal("local control script did not enable management")
		}
	})

	t.Run("explicit false disables remote management", func(t *testing.T) {
		setMinimalConfigEnv(t)
		setMatrixControlEnv(t, "as-token", "hs-token", "false")
		t.Setenv("ATRIUM_MATRIX_CONTROL_SCRIPT", missingScript(t))
		setRemoteMatrixControl(t, "https://control.example.com/api", "remote-token")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Matrix.Manage {
			t.Fatal("ATRIUM_MATRIX_MANAGE=false was ignored for remote control")
		}
	})
}

func TestDefaultsIgnoreRuntimeEnvironment(t *testing.T) {
	setMinimalConfigEnv(t)
	t.Setenv("ATRIUM_SMTP_HOST", "env.example.com")
	t.Setenv("ATRIUM_SESSION_IDLE_TTL", "99m")
	t.Setenv("ATRIUM_DEFAULT_LOCALE", "en-US")
	t.Setenv("ATRIUM_RATE_LIMIT_LOGIN_IP", "999")
	t.Setenv("ATRIUM_MATRIX_HOMESERVER_URL", "https://env.example.com")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("minimal bootstrap rejected: %v", err)
	}
	if cfg.SMTP.Host != "" {
		t.Fatalf("runtime environment leaked into SMTP host: %q", cfg.SMTP.Host)
	}
	if cfg.Session.IdleTTL.String() != "30m0s" {
		t.Fatalf("idle TTL = %s", cfg.Session.IdleTTL)
	}
	if cfg.DefaultLocale != "zh-CN" {
		t.Fatalf("default locale = %q", cfg.DefaultLocale)
	}
	if cfg.RateLimit.LoginPerIP != 20 {
		t.Fatalf("login rate limit = %d", cfg.RateLimit.LoginPerIP)
	}
	if cfg.Matrix.HomeserverURL != "" {
		t.Fatalf("Matrix environment leaked into runtime config: %q", cfg.Matrix.HomeserverURL)
	}
}

func TestDatabaseSnapshotOverridesDefaults(t *testing.T) {
	setMinimalConfigEnv(t)
	values := map[string]string{
		"ATRIUM_SMTP_HOST":                  "mail.example.com",
		"ATRIUM_SMTP_PORT":                  "2525",
		"ATRIUM_SESSION_IDLE_TTL":           "45m",
		"ATRIUM_SESSION_ABSOLUTE_TTL":       "8h",
		"ATRIUM_RATE_LIMIT_LOGIN_IP":        "7",
		"ATRIUM_DEFAULT_LOCALE":             "en-US",
		"ATRIUM_REGISTRATION_TENANT":        "acme",
		"ATRIUM_PLATFORM_EMAIL_LINK_POLICY": PlatformEmailLinkManual,
		"ATRIUM_TRUSTED_PROXIES":            "10.0.0.0/8,127.0.0.1/32",
		"ATRIUM_CORS_ORIGINS":               "https://app.example.com",
		"ATRIUM_AUTHORIZATION_CLAIMS":       AuthorizationClaimsScope,
		"ATRIUM_RATE_LIMIT_WINDOW":          "2m",
		"ATRIUM_MATRIX_REDIRECT_URI":        "https://matrix.example.com/upstream/callback/01J2Z5R8Y6X4W2V0T8S6Q4P2N1",
		"ATRIUM_MATRIX_BACKCHANNEL_URI":     "https://matrix.example.com/upstream/backchannel-logout/01J2Z5R8Y6X4W2V0T8S6Q4P2N1",
		"ATRIUM_SYNC_BATCH":                 "50",
		"ATRIUM_ALERT_TIMEOUT":              "3s",
		"ATRIUM_ARCHIVE_MESSAGE_RETENTION":  "720h",
		"ATRIUM_JML_REPLAY_WINDOW":          "2m",
	}
	cfg, err := LoadWith(values)
	if err != nil {
		t.Fatalf("snapshot rejected: %v", err)
	}
	if cfg.SMTP.Host != "mail.example.com" || cfg.SMTP.Port != 2525 {
		t.Fatalf("SMTP = %q/%d", cfg.SMTP.Host, cfg.SMTP.Port)
	}
	if cfg.Session.IdleTTL.String() != "45m0s" || cfg.Session.AbsoluteTTL.String() != "8h0m0s" {
		t.Fatalf("session = %s/%s", cfg.Session.IdleTTL, cfg.Session.AbsoluteTTL)
	}
	if cfg.RateLimit.LoginPerIP != 7 || cfg.RateLimit.Window.String() != "2m0s" {
		t.Fatalf("rate limit = %d/%s", cfg.RateLimit.LoginPerIP, cfg.RateLimit.Window)
	}
	if cfg.DefaultLocale != "en-US" || cfg.RegistrationTenant != "acme" {
		t.Fatalf("general = %q/%q", cfg.DefaultLocale, cfg.RegistrationTenant)
	}
	if cfg.PlatformEmailLinkPolicy != PlatformEmailLinkManual || cfg.Token.AuthorizationClaims != AuthorizationClaimsScope {
		t.Fatalf("policy = %q claims = %q", cfg.PlatformEmailLinkPolicy, cfg.Token.AuthorizationClaims)
	}
	if len(cfg.TrustedProxies) != 2 || len(cfg.CORSOrigins) != 1 {
		t.Fatalf("network = %#v / %#v", cfg.TrustedProxies, cfg.CORSOrigins)
	}
	if cfg.Matrix.RedirectURI == "" || cfg.Matrix.BackchannelURI == "" {
		t.Fatal("Matrix redirect URIs were not loaded")
	}
	if cfg.Sync.Batch != 50 || cfg.Alert.Timeout != 3*time.Second || cfg.ArchiveMessageRetention.String() != "720h0m0s" {
		t.Fatalf("tuning = %d/%s/%s", cfg.Sync.Batch, cfg.Alert.Timeout, cfg.ArchiveMessageRetention)
	}
	if cfg.JMLReplayWindow.String() != "2m0s" {
		t.Fatalf("JML replay window = %s", cfg.JMLReplayWindow)
	}
}
