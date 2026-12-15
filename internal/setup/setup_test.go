package setup

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"log/slog"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	pkcs12 "software.sslmate.com/src/go-pkcs12"
)

func TestTestDatabaseRequiresConnectionString(t *testing.T) {
	if _, err := TestDatabase(context.Background(), "   ", ""); err == nil {
		t.Fatal("empty connection string accepted")
	}
}

func TestPublicOrigin(t *testing.T) {
	if got := PublicOrigin("localhost"); got != "https://localhost:8443" {
		t.Fatalf("localhost origin = %q", got)
	}
	if got := PublicOrigin("id.example.com"); got != "https://id.example.com" {
		t.Fatalf("public origin = %q", got)
	}
}

func TestPasswordPolicyMessage(t *testing.T) {
	if got := passwordPolicyMessage(auth.ErrPasswordTooShort); !strings.Contains(got, "12") {
		t.Fatalf("short password message = %q", got)
	}
	if got := passwordPolicyMessage(auth.ErrPasswordClasses); !strings.Contains(got, "3 类") {
		t.Fatalf("character class message = %q", got)
	}
}

func TestEnsureDatabaseRequiresConnectionString(t *testing.T) {
	if err := EnsureDatabase(context.Background(), "   ", ""); err == nil {
		t.Fatal("empty connection string accepted")
	}
}

func TestDatabaseErrorTextReplacesInvalidUTF8(t *testing.T) {
	message := databaseErrorText(errors.New("\xff\xfe"))
	if !strings.Contains(message, "lc_messages") {
		t.Fatalf("unexpected message: %q", message)
	}
	if valid := databaseErrorText(errors.New("口令错误")); valid != "口令错误" {
		t.Fatalf("valid message changed: %q", valid)
	}
}

func TestAnswersValidation(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Answers)
		field    string
		wantFail bool
	}{
		{"defaults", func(a *Answers) {}, "", false},
		{"scheme in domain", func(a *Answers) { a.Domain = "https://id.example.com" }, "domain", true},
		{"ip domain", func(a *Answers) { a.Domain = "192.0.2.10" }, "domain", true},
		{"short slug", func(a *Answers) { a.TenantSlug = "a" }, "tenant_slug", true},
		{"matrix without tokens", func(a *Answers) { a.Mode = ModeMatrix }, "matrix_as_token", true},
		{"matrix tokens equal", func(a *Answers) {
			a.Mode = ModeMatrix
			a.MatrixASToken, a.MatrixHSToken = "token-value-1", "token-value-1"
			a.MatrixRedirectURI = "https://matrix.example.com/callback"
		}, "matrix_hs_token", true},
		{"matrix valid", func(a *Answers) {
			a.Mode = ModeMatrix
			a.MatrixASToken, a.MatrixHSToken = "token-value-1", "token-value-2"
			a.MatrixRedirectURI = "https://matrix.example.com/callback"
		}, "", false},
		{"archive missing user", func(a *Answers) { a.Mode = ModeArchive }, "matrix_as_token", true},
		{"unsafe token", func(a *Answers) {
			a.Mode = ModeMatrix
			a.MatrixASToken, a.MatrixHSToken = "token$value", "another-token"
			a.MatrixRedirectURI = "https://matrix.example.com/callback"
		}, "matrix_as_token", true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			answers := DefaultAnswersFor(TargetDocker)
			testCase.mutate(&answers)
			problems := answers.Validate()
			if testCase.wantFail {
				if len(problems) == 0 {
					t.Fatal("expected validation failure")
				}
				found := false
				for _, problem := range problems {
					if problem.Field == testCase.field {
						found = true
					}
				}
				if !found {
					t.Fatalf("expected field %q in %+v", testCase.field, problems)
				}
				return
			}
			if len(problems) != 0 {
				t.Fatalf("unexpected problems: %+v", problems)
			}
		})
	}
}

func TestMergeEnvFilePreservesUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "atrium.env")
	original := "POSTGRES_PASSWORD=\"keep-me\"\n# comment\nATRIUM_ISSUER=\"https://old.example.com\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	updates := map[string]string{
		"ATRIUM_ISSUER":          "https://new.example.com",
		"ATRIUM_MATRIX_AS_TOKEN": "as-token",
	}
	if err := MergeEnvFile(path, updates); err != nil {
		t.Fatal(err)
	}
	values, err := ReadEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if values["POSTGRES_PASSWORD"] != "keep-me" {
		t.Fatalf("existing value changed: %q", values["POSTGRES_PASSWORD"])
	}
	if values["ATRIUM_ISSUER"] != "https://new.example.com" {
		t.Fatalf("issuer not updated: %q", values["ATRIUM_ISSUER"])
	}
	if values["ATRIUM_MATRIX_AS_TOKEN"] != "as-token" {
		t.Fatalf("missing key not appended: %q", values["ATRIUM_MATRIX_AS_TOKEN"])
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "# comment") {
		t.Fatal("comment removed")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v", info.Mode().Perm())
		}
	}
}

func TestRenderAppServiceReplacesTokensAndServerName(t *testing.T) {
	dir := t.TempDir()
	templatePath := filepath.Join(dir, "appservice.yaml")
	template := "as_token: \"{{ ATRIUM_MATRIX_AS_TOKEN }}\"\nhs_token: \"{{ ATRIUM_MATRIX_HS_TOKEN }}\"\nregex: '@u_x:matrix\\.example\\.com'\n"
	if err := os.WriteFile(templatePath, []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	answers := DefaultAnswersFor(TargetDocker)
	answers.Mode = ModeMatrix
	answers.MatrixASToken, answers.MatrixHSToken = "as-token-value", "hs-token-value"
	answers.MatrixServerName = "matrix.example.org"
	outputPath := filepath.Join(dir, "rendered.yaml")
	if err := RenderAppService(templatePath, outputPath, &answers); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, expected := range []string{"as-token-value", "hs-token-value", "matrix\\.example\\.org"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("missing %q in %q", expected, text)
		}
	}
	if strings.Contains(text, "{{") {
		t.Fatal("template placeholders remain")
	}
}

func TestJobRunsDeploymentScripts(t *testing.T) {
	dir := t.TempDir()
	initScript := "#!/usr/bin/env bash\nset -euo pipefail\nprintf 'ATRIUM_ISSUER=\"https://localhost\"\\nATRIUM_ARCHIVER_API_TOKEN=\"archive-token\"\\n' > atrium.env\nchmod 600 atrium.env\necho '配置已写入'\n"
	upScript := "#!/usr/bin/env bash\nset -euo pipefail\necho '启动数据库…'\necho '初始化租户与管理员…'\nprintf '{\"tenant_slug\":\"demo\",\"admin_username\":\"alice\",\"admin_password\":\"initial-pass\",\"issuer\":\"https://demo.example.com\",\"created_admin\":true}\\n' > bootstrap.json\necho '启动服务…'\n"
	if err := os.WriteFile(filepath.Join(dir, "init.sh"), []byte(initScript), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "up.sh"), []byte(upScript), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	answers := DefaultAnswersFor(TargetDocker)
	answers.Domain = "demo.example.com"
	answers.AdminUsername = "alice"
	answers.AdminEmail = "alice@demo.example.com"
	if _, err := manager.Start(answers, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		view := manager.Snapshot(0)
		if view.State == StateSucceeded || view.State == StateFailed {
			if view.State != StateSucceeded {
				t.Fatalf("deployment failed: %s", view.Error)
			}
			if view.Result == nil || view.Result.ConsoleURL != "https://demo.example.com/console/" {
				t.Fatalf("unexpected result: %+v", view.Result)
			}
			if view.Result.AdminPassword != "initial-pass" {
				t.Fatalf("unexpected password: %q", view.Result.AdminPassword)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout, state=%s", view.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	values, err := ReadEnvFile(filepath.Join(dir, "atrium.env"))
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_ISSUER"] != "https://demo.example.com" {
		t.Fatalf("issuer = %q", values["ATRIUM_ISSUER"])
	}
	if values["ATRIUM_ARCHIVER_API_TOKEN"] != "archive-token" {
		t.Fatalf("archive token lost")
	}
}

func TestSelfSignedCertificateMatchesDomain(t *testing.T) {
	dir := t.TempDir()
	generated, err := ensureSelfSignedCertificate(dir, "id.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !generated {
		t.Fatal("expected a new certificate")
	}
	generated, err = ensureSelfSignedCertificate(dir, "id.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if generated {
		t.Fatal("valid certificate was replaced")
	}
	generated, err = ensureSelfSignedCertificate(dir, "other.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !generated {
		t.Fatal("certificate for another domain was kept")
	}
}

func TestJobCancel(t *testing.T) {
	dir := t.TempDir()
	initScript := "#!/usr/bin/env bash\nset -euo pipefail\nprintf 'ATRIUM_ISSUER=\"https://localhost\"\\n' > atrium.env\n"
	upScript := "#!/usr/bin/env bash\nset -euo pipefail\necho '启动数据库…'\nsleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "init.sh"), []byte(initScript), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "up.sh"), []byte(upScript), 0o600); err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(dir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Start(DefaultAnswersFor(TargetDocker), ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for manager.Snapshot(0).State == StateRunning && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		if manager.Snapshot(0).Step == "启动数据库并初始化结构" {
			break
		}
	}
	if !manager.Cancel() {
		t.Fatal("cancel returned false")
	}
	for time.Now().Before(deadline) {
		view := manager.Snapshot(0)
		if view.State == StateCanceled {
			return
		}
		if view.State != StateRunning {
			t.Fatalf("unexpected state after cancel: %s", view.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job did not stop after cancel")
}

func TestDecodePFX(t *testing.T) {
	dir := t.TempDir()
	if _, err := ensureSelfSignedCertificate(dir, "id.example.com"); err != nil {
		t.Fatal(err)
	}
	certData, err := os.ReadFile(filepath.Join(dir, "secrets", "tls", "tls.crt"))
	if err != nil {
		t.Fatal(err)
	}
	keyData, err := os.ReadFile(filepath.Join(dir, "secrets", "tls", "tls.key"))
	if err != nil {
		t.Fatal(err)
	}
	certBlock, _ := pem.Decode(certData)
	certificate, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, _ := pem.Decode(keyData)
	privateKey, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	pfx, err := pkcs12.Modern.Encode(privateKey, certificate, nil, "pfx-pass")
	if err != nil {
		t.Fatal(err)
	}
	certPEM, keyPEM, err := decodePFX(base64.StdEncoding.EncodeToString(pfx), "pfx-pass")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("decoded pair unusable: %v", err)
	}
	if _, _, err := decodePFX("not-base64", "x"); err == nil {
		t.Fatal("invalid base64 accepted")
	}
}

func TestWindowsAnswersValidation(t *testing.T) {
	answers := DefaultAnswersFor(TargetWindows)
	answers.DataDir = t.TempDir()
	problems := answers.Validate()
	foundDatabase := false
	for _, problem := range problems {
		if problem.Field == "database_url" {
			foundDatabase = true
		}
	}
	if !foundDatabase {
		t.Fatalf("missing database_url problem: %+v", problems)
	}
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeArchive
	problems = answers.Validate()
	foundArchive := false
	for _, problem := range problems {
		if problem.Field == "mode" {
			foundArchive = true
		}
	}
	if !foundArchive {
		t.Fatalf("archive accepted on Windows: %+v", problems)
	}
	answers.Mode = ModeCore
	if problems := answers.Validate(); len(problems) != 0 {
		t.Fatalf("valid Windows answers rejected: %+v", problems)
	}
	answers.TLSMode = TLSPFX
	answers.TLSPFXBase64 = "invalid"
	if problems := answers.Validate(); len(problems) == 0 {
		t.Fatal("invalid PFX accepted")
	}
}

func TestWindowsEnvironment(t *testing.T) {
	answers := DefaultAnswersFor(TargetWindows)
	answers.Domain = "id.example.com"
	answers.Mode = ModeMatrix
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken = "as-token-value"
	answers.MatrixHSToken = "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"
	answers.MatrixHomeserverURL = "http://127.0.0.1:8008"
	answers.MatrixAdminURL = "http://127.0.0.1:8008"
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	dataDir := `C:\data`
	secrets := windowsSecrets{
		FieldKey: "field-key", AdminTokenHash: "hash", SigningDir: filepath.Join(dataDir, "signing"),
		CertFile: filepath.Join(dataDir, "tls", "tls.crt"), KeyFile: filepath.Join(dataDir, "tls", "tls.key"),
	}
	env := windowsEnvironment(answers, dataDir, "", secrets, nil)
	for key, expected := range map[string]string{
		"ATRIUM_ISSUER":                "https://id.example.com",
		"ATRIUM_DATABASE_URL":          answers.DatabaseURL,
		"ATRIUM_TLS_CERT_FILE":         filepath.Join(dataDir, "tls", "tls.crt"),
		"ATRIUM_MATRIX_HOMESERVER_URL": "http://127.0.0.1:8008",
		"ATRIUM_MATRIX_LISTEN_ADDR":    "127.0.0.1:8081",
		"ATRIUM_LOG_FILE":              filepath.Join(dataDir, "logs", "identityd.log"),
	} {
		if env[key] != expected {
			t.Fatalf("%s = %q, want %q", key, env[key], expected)
		}
	}
}

func TestWindowsInstallOrchestration(t *testing.T) {
	bundle := t.TempDir()
	for _, name := range []string{"identityd.exe", "syncsd.exe"} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte("stub"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bundle, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	template := "as_token: \"{{ ATRIUM_MATRIX_AS_TOKEN }}\"\nhs_token: \"{{ ATRIUM_MATRIX_HS_TOKEN }}\"\n"
	if err := os.WriteFile(filepath.Join(bundle, "matrix", "appservice.yaml"), []byte(template), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	answers := DefaultAnswersFor(TargetWindows)
	answers.Domain = "id.example.com"
	answers.DataDir = dataDir
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeMatrix
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken = "as-token-value"
	answers.MatrixHSToken = "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"

	var commands []string
	manager, err := NewWindowsManager(bundle, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	manager.runCommand = func(ctx context.Context, name string, args ...string) (string, error) {
		commands = append(commands, name+" "+strings.Join(args, " "))
		return "", nil
	}
	manager.queryStatus = func(ctx context.Context, name string) (int, error) {
		return 0, errors.New("service does not exist")
	}
	manager.health = func(ctx context.Context, url string) error { return nil }
	manager.bootstrapFn = func(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error) {
		return bootstrapDocument{
			TenantSlug: "demo", AdminUsername: "alice", AdminPassword: "initial-pass",
			Issuer: "https://id.example.com", CreatedAdmin: true,
		}, nil
	}
	if _, err := manager.Start(answers, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		view := manager.Snapshot(0)
		if view.State == StateSucceeded || view.State == StateFailed {
			if view.State != StateSucceeded {
				t.Fatalf("installation failed: %s", view.Error)
			}
			if view.Result == nil || view.Result.ConsoleURL != "https://id.example.com/console/" {
				t.Fatalf("unexpected result: %+v", view.Result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", view.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	values, err := ReadEnvFile(filepath.Join(dataDir, "atrium.env"))
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_ISSUER"] != "https://id.example.com" || values["ATRIUM_DATABASE_URL"] == "" {
		t.Fatalf("environment not written: %+v", values)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "secrets", "tls", "tls.crt")); err != nil {
		t.Fatal("certificate missing")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "matrix", "appservice.rendered.yaml")); err != nil {
		t.Fatal("appservice not rendered")
	}
	if !strings.Contains(strings.Join(commands, "\n"), "sc.exe create atrium-identityd") {
		t.Fatalf("identity service not created: %s", strings.Join(commands, "\n"))
	}
	if !strings.Contains(strings.Join(commands, "\n"), "sc.exe create atrium-syncsd") {
		t.Fatalf("sync service not created: %s", strings.Join(commands, "\n"))
	}
}

func TestSystemdAnswersValidation(t *testing.T) {
	answers := DefaultAnswersFor(TargetSystemd)
	answers.DataDir = t.TempDir()
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeArchive
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken, answers.MatrixHSToken = "as-token-value", "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"
	answers.ArchiveMXID = "@archiver:matrix.id.example.com"
	answers.ArchiveUserID = "@archiver:matrix.id.example.com"
	answers.ArchiveAccessToken = "archive-access-token"
	if problems := answers.Validate(); len(problems) != 0 {
		t.Fatalf("valid systemd answers rejected: %+v", problems)
	}
	answers.Mode = ModeCore
	answers.DatabaseURL = ""
	if problems := answers.Validate(); len(problems) == 0 {
		t.Fatal("missing database URL accepted")
	}
}

func TestSystemdEnvironmentIncludesArchive(t *testing.T) {
	answers := DefaultAnswersFor(TargetSystemd)
	answers.Domain = "id.example.com"
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeArchive
	answers.TenantSlug = "demo"
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken, answers.MatrixHSToken = "as-token-value", "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"
	answers.MatrixHomeserverURL = "http://127.0.0.1:8008"
	answers.MatrixAdminURL = "http://127.0.0.1:8008"
	answers.ArchiveMXID = "@archiver:matrix.id.example.com"
	answers.ArchiveUserID = "@archiver:matrix.id.example.com"
	answers.ArchiveAccessToken = "archive-access-token"
	secrets := serverSecrets{
		FieldKey: "field-key", AdminToken: "admin-token", AdminTokenHash: "hash",
		SigningDir: "/data/signing", CertFile: "/data/tls/tls.crt", KeyFile: "/data/tls/tls.key",
	}
	archive := archiveSecrets{APIToken: "archive-api", AuditToken: "admin-token", StorePassphrase: "store-pass"}
	env := systemdEnvironment(answers, "/data", "", secrets, archive, nil)
	for key, expected := range map[string]string{
		"ATRIUM_LOG_FILE":                  "",
		"ATRIUM_MATRIX_LISTEN_ADDR":        "127.0.0.1:8081",
		"ATRIUM_ARCHIVER_AUDIT_TOKEN":      "admin-token",
		"ATRIUM_ARCHIVER_API_TOKEN":        "archive-api",
		"ATRIUM_ARCHIVER_STORE_PASSPHRASE": "store-pass",
		"ATRIUM_ARCHIVER_STORE_PATH":       filepath.Join("/data", "archiver"),
	} {
		if env[key] != expected {
			t.Fatalf("%s = %q, want %q", key, env[key], expected)
		}
	}
}

func TestSystemdInstallOrchestration(t *testing.T) {
	bundle := t.TempDir()
	for _, name := range []string{"identityd", "syncsd", "archiver"} {
		if err := os.WriteFile(filepath.Join(bundle, name), []byte("stub"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(bundle, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "matrix", "appservice.yaml"), []byte("as_token: \"{{ ATRIUM_MATRIX_AS_TOKEN }}\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	configDir := t.TempDir()
	unitDir := t.TempDir()
	answers := DefaultAnswersFor(TargetSystemd)
	answers.Domain = "id.example.com"
	answers.DataDir = dataDir
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeArchive
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken, answers.MatrixHSToken = "as-token-value", "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"
	answers.ArchiveMXID = "@archiver:matrix.id.example.com"
	answers.ArchiveUserID = "@archiver:matrix.id.example.com"
	answers.ArchiveAccessToken = "archive-access-token"

	var commands []string
	manager, err := NewSystemdManager(bundle, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	manager.configDir = configDir
	manager.unitDir = unitDir
	manager.runCommand = func(ctx context.Context, name string, args ...string) (string, error) {
		commands = append(commands, name+" "+strings.Join(args, " "))
		switch name {
		case "getent":
			return "", errors.New("not found")
		case "systemctl":
			if len(args) > 0 && args[0] == "is-active" {
				return "", errors.New("inactive")
			}
			return "", nil
		case "ufw", "firewall-cmd":
			return "", errors.New("unavailable")
		default:
			return "", nil
		}
	}
	manager.health = func(ctx context.Context, url string) error { return nil }
	manager.bootstrapFn = func(ctx context.Context, current *job, exe, envPath string, a Answers, adminPassword string) (bootstrapDocument, error) {
		return bootstrapDocument{
			TenantSlug: "demo", AdminUsername: "alice", AdminPassword: "initial-pass",
			Issuer: "https://id.example.com", CreatedAdmin: true,
		}, nil
	}
	if _, err := manager.Start(answers, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		view := manager.Snapshot(0)
		if view.State == StateSucceeded || view.State == StateFailed {
			if view.State != StateSucceeded {
				t.Fatalf("installation failed: %s", view.Error)
			}
			if view.Result == nil || view.Result.ArchiveAPIToken == "" {
				t.Fatalf("unexpected result: %+v", view.Result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", view.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	values, err := ReadEnvFile(filepath.Join(configDir, "atrium.env"))
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_ARCHIVER_AUDIT_TOKEN"] == "" || values["ATRIUM_ARCHIVER_API_TOKEN"] == "" {
		t.Fatalf("archive configuration incomplete: %+v", values)
	}
	for _, unit := range []string{identityUnit, syncUnit, archiveUnit} {
		data, err := os.ReadFile(filepath.Join(unitDir, unit+".service"))
		if err != nil {
			t.Fatalf("unit %s missing: %v", unit, err)
		}
		text := string(data)
		if !strings.Contains(text, "User=atrium") || !strings.Contains(text, "--env-file") {
			t.Fatalf("unit %s incomplete: %s", unit, text)
		}
	}
	joined := strings.Join(commands, "\n")
	if !strings.Contains(joined, "useradd") || !strings.Contains(joined, "systemctl enable --now atrium-identityd.service") {
		t.Fatalf("native commands incomplete: %s", joined)
	}
}

func TestSetupManagerWritesConfiguration(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	envPath := filepath.Join(root, "atrium.env")
	bundle := filepath.Join(root, "bundle")
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	answers := DefaultAnswersFor(TargetSetup)
	answers.Domain = "id.example.com"
	answers.DatabaseURL = "postgres://atrium:secret@127.0.0.1:5432/atrium?sslmode=disable"
	answers.Mode = ModeCore
	answers.TenantSlug = "demo"
	answers.AdminUsername = "alice"
	answers.AdminEmail = "alice@id.example.com"

	manager, err := NewSetupManager(SetupOptions{EnvFile: envPath, DataDir: dataDir, BundleDir: bundle})
	if err != nil {
		t.Fatal(err)
	}
	manager.bootstrapFn = func(ctx context.Context, a Answers, adminPassword string) (bootstrapDocument, error) {
		return bootstrapDocument{
			TenantSlug: "demo", AdminUsername: "alice", AdminPassword: "initial-pass",
			Issuer: "https://id.example.com", CreatedAdmin: true, CreatedTenant: true,
		}, nil
	}
	if _, err := manager.Start(answers, ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		view := manager.Snapshot(0)
		if view.State == StateSucceeded || view.State == StateFailed {
			if view.State != StateSucceeded {
				t.Fatalf("setup failed: %s", view.Error)
			}
			if view.Result == nil || view.Result.ConsoleURL != "https://id.example.com/console/" {
				t.Fatalf("unexpected result: %+v", view.Result)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", view.State)
		}
		time.Sleep(50 * time.Millisecond)
	}
	values, err := ReadEnvFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if values["ATRIUM_ISSUER"] != "https://id.example.com" || values["ATRIUM_DATABASE_URL"] == "" {
		t.Fatalf("environment incomplete: %+v", values)
	}
	if _, err := os.Stat(envPath + ".installing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging environment file left behind")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "secrets", "tls", "tls.crt")); err != nil {
		t.Fatal("certificate missing")
	}
}

func TestNativeMatrixEnvironmentCreatesOIDCClient(t *testing.T) {
	answers := Answers{
		Mode:                 ModeMatrix,
		Domain:               "id.example.com",
		MatrixServerName:     "matrix.id.example.com",
		MatrixRedirectURI:    "https://matrix.id.example.com/upstream/callback/01ARZ3NDEKTSV4RRFFQ69G5FAV",
		MatrixBackchannelURI: "https://matrix.id.example.com/upstream/backchannel-logout/01ARZ3NDEKTSV4RRFFQ69G5FAV",
	}
	env := windowsEnvironment(answers, `C:\AtriumData`, "", windowsSecrets{}, nil)
	if env["ATRIUM_BOOTSTRAP_CLIENT_ID"] != "matrix" {
		t.Fatalf("bootstrap client id = %q", env["ATRIUM_BOOTSTRAP_CLIENT_ID"])
	}
	if env["ATRIUM_BOOTSTRAP_CLIENT_REDIRECT_URIS"] != answers.MatrixRedirectURI {
		t.Fatalf("bootstrap redirect = %q", env["ATRIUM_BOOTSTRAP_CLIENT_REDIRECT_URIS"])
	}
	if env["ATRIUM_BOOTSTRAP_CLIENT_BACKCHANNEL_URI"] != answers.MatrixBackchannelURI {
		t.Fatalf("bootstrap backchannel = %q", env["ATRIUM_BOOTSTRAP_CLIENT_BACKCHANNEL_URI"])
	}
}

func TestEnsureMatrixSecretsGeneratesStableDistinctTokens(t *testing.T) {
	answers := Answers{Mode: ModeMatrix}
	if err := answers.EnsureMatrixSecrets(nil); err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{
		"as":    answers.MatrixASToken,
		"hs":    answers.MatrixHSToken,
		"admin": answers.MatrixAdminToken,
	} {
		if len(token) != 64 {
			t.Fatalf("%s token length = %d, want 64 hex characters", name, len(token))
		}
		if _, err := hex.DecodeString(token); err != nil {
			t.Fatalf("%s token is not hex: %v", name, err)
		}
	}
	if answers.MatrixASToken == answers.MatrixHSToken {
		t.Fatal("as and hs tokens are equal")
	}
	if answers.MatrixAdminToken == answers.MatrixASToken || answers.MatrixAdminToken == answers.MatrixHSToken {
		t.Fatal("admin token duplicates an application service token")
	}
	updates := answers.EnvUpdates()
	if updates["ATRIUM_MATRIX_AS_TOKEN"] != answers.MatrixASToken ||
		updates["ATRIUM_MATRIX_HS_TOKEN"] != answers.MatrixHSToken ||
		updates["ATRIUM_MATRIX_ADMIN_TOKEN"] != answers.MatrixAdminToken {
		t.Fatal("generated tokens are not persisted into the environment updates")
	}

	generated := answers
	if err := answers.EnsureMatrixSecrets(nil); err != nil {
		t.Fatal(err)
	}
	if answers != generated {
		t.Fatal("calling EnsureMatrixSecrets again rotated existing tokens")
	}

	preserved := Answers{Mode: ModeMatrix}
	existing := map[string]string{
		"ATRIUM_MATRIX_AS_TOKEN":    answers.MatrixASToken,
		"ATRIUM_MATRIX_HS_TOKEN":    answers.MatrixHSToken,
		"ATRIUM_MATRIX_ADMIN_TOKEN": answers.MatrixAdminToken,
	}
	if err := preserved.EnsureMatrixSecrets(existing); err != nil {
		t.Fatal(err)
	}
	if preserved.MatrixASToken != answers.MatrixASToken ||
		preserved.MatrixHSToken != answers.MatrixHSToken ||
		preserved.MatrixAdminToken != answers.MatrixAdminToken {
		t.Fatal("existing tokens were not reused")
	}

	explicit := Answers{
		Mode:             ModeArchive,
		MatrixASToken:    "operator-as-token",
		MatrixHSToken:    "operator-hs-token",
		MatrixAdminToken: "operator-admin-token",
	}
	if err := explicit.EnsureMatrixSecrets(existing); err != nil {
		t.Fatal(err)
	}
	if explicit.MatrixASToken != "operator-as-token" ||
		explicit.MatrixHSToken != "operator-hs-token" ||
		explicit.MatrixAdminToken != "operator-admin-token" {
		t.Fatal("operator supplied tokens were replaced")
	}

	core := Answers{Mode: ModeCore}
	if err := core.EnsureMatrixSecrets(existing); err != nil {
		t.Fatal(err)
	}
	if core.MatrixASToken != "" || core.MatrixAdminToken != "" {
		t.Fatal("core mode generated matrix credentials")
	}
}

func TestEnsureMatrixSecretsFillsOnlyBlankValues(t *testing.T) {
	answers := Answers{Mode: ModeMatrix, MatrixASToken: "operator-as-token"}
	if err := answers.EnsureMatrixSecrets(nil); err != nil {
		t.Fatal(err)
	}
	if answers.MatrixASToken != "operator-as-token" {
		t.Fatal("operator as token was replaced")
	}
	if len(answers.MatrixHSToken) != 64 || answers.MatrixHSToken == answers.MatrixASToken {
		t.Fatal("blank hs token was not generated distinctly")
	}
	if len(answers.MatrixAdminToken) != 64 {
		t.Fatal("blank admin token was not generated")
	}

	equal := Answers{Mode: ModeMatrix, MatrixASToken: "same", MatrixHSToken: "same"}
	if err := equal.EnsureMatrixSecrets(nil); err != nil {
		t.Fatal(err)
	}
	if equal.MatrixHSToken != "same" {
		t.Fatal("equal operator tokens were silently rotated instead of rejected by validation")
	}
	found := false
	for _, problem := range equal.Validate() {
		if problem.Field == "matrix_hs_token" {
			found = true
		}
	}
	if !found {
		t.Fatal("equal operator tokens were not rejected by validation")
	}
}

func TestNativeMatrixManagementFollowsBundleTree(t *testing.T) {
	answers := DefaultAnswersFor(TargetSystemd)
	answers.Domain = "id.example.com"
	answers.Mode = ModeMatrix
	answers.MatrixServerName = "matrix.id.example.com"
	answers.MatrixASToken, answers.MatrixHSToken = "as-token-value", "hs-token-value"
	answers.MatrixRedirectURI = "https://matrix.id.example.com/callback"

	withoutTree := map[string]string{}
	applyMatrixManagementFor(withoutTree, answers, "", nil, "linux")
	if withoutTree["ATRIUM_MATRIX_MANAGE"] != "false" {
		t.Fatalf("bundle without matrix tree: manage = %q", withoutTree["ATRIUM_MATRIX_MANAGE"])
	}
	if withoutTree["ATRIUM_MATRIX_CONTROL_SCRIPT"] != "" {
		t.Fatal("bundle without matrix tree advertised a control script")
	}

	bundle := t.TempDir()
	matrixDir := filepath.Join(bundle, "matrix")
	if err := os.MkdirAll(matrixDir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(matrixDir, "control.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	withTree := map[string]string{}
	applyMatrixManagementFor(withTree, answers, bundle, nil, "linux")
	if withTree["ATRIUM_MATRIX_MANAGE"] != "true" {
		t.Fatalf("bundle with matrix tree: manage = %q", withTree["ATRIUM_MATRIX_MANAGE"])
	}
	if withTree["ATRIUM_MATRIX_CONTROL_SCRIPT"] != script {
		t.Fatalf("control script = %q", withTree["ATRIUM_MATRIX_CONTROL_SCRIPT"])
	}
	if withTree["ATRIUM_MATRIX_DEPLOY_DIR"] != matrixDir {
		t.Fatalf("deploy dir = %q", withTree["ATRIUM_MATRIX_DEPLOY_DIR"])
	}

	core := answers
	core.Mode = ModeCore
	coreWithoutTree := map[string]string{}
	applyMatrixManagementFor(coreWithoutTree, core, "", nil, "linux")
	if coreWithoutTree["ATRIUM_MATRIX_MANAGE"] != "false" {
		t.Fatalf("core deployment without matrix tree manage = %q", coreWithoutTree["ATRIUM_MATRIX_MANAGE"])
	}
	coreWithTree := map[string]string{}
	applyMatrixManagementFor(coreWithTree, core, bundle, nil, "linux")
	if coreWithTree["ATRIUM_MATRIX_MANAGE"] != "true" {
		t.Fatalf("core deployment with matrix tree manage = %q", coreWithTree["ATRIUM_MATRIX_MANAGE"])
	}
}

func TestWindowsMatrixManagementNeverEnablesLocalControl(t *testing.T) {
	t.Setenv("ATRIUM_MATRIX_CONTROL_URL", "")
	answers := DefaultAnswersFor(TargetWindows)
	answers.Mode = ModeMatrix
	bundle := t.TempDir()
	matrixDir := filepath.Join(bundle, "matrix")
	if err := os.MkdirAll(matrixDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(matrixDir, "control.sh"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{}
	applyMatrixManagementFor(env, answers, bundle, nil, "windows")
	if env["ATRIUM_MATRIX_MANAGE"] != "false" {
		t.Fatalf("windows local control manage = %q", env["ATRIUM_MATRIX_MANAGE"])
	}
	if env["ATRIUM_MATRIX_CONTROL_SCRIPT"] != "" || env["ATRIUM_MATRIX_DEPLOY_DIR"] != "" {
		t.Fatal("windows advertised a POSIX control script")
	}

	remote := map[string]string{}
	applyMatrixManagementFor(remote, answers, bundle, map[string]string{"ATRIUM_MATRIX_CONTROL_URL": "https://control.example.com/api"}, "windows")
	if _, forced := remote["ATRIUM_MATRIX_MANAGE"]; forced {
		t.Fatalf("windows overrode remote management with %q", remote["ATRIUM_MATRIX_MANAGE"])
	}
	if remote["ATRIUM_MATRIX_CONTROL_SCRIPT"] != "" {
		t.Fatal("windows remote management advertised a POSIX control script")
	}
}

func TestWriteMatrixClientSecret(t *testing.T) {
	deployDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(deployDir, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(deployDir, "matrix", "data", "mas", "secrets", "oidc-client-secret")
	if err := writeMatrixClientSecret(deployDir, "bootstrap-secret"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "bootstrap-secret" {
		t.Fatalf("secret = %q", data)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("secret mode = %o", info.Mode().Perm())
		}
	}

	if err := writeMatrixClientSecret(deployDir, "rotated-secret"); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "bootstrap-secret" {
		t.Fatal("reconfigure overwrote the existing client secret")
	}

	bare := t.TempDir()
	bin := filepath.Join(bare, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMatrixClientSecret(matrixDeployRootFor(bin, nil), "orphan-secret"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "matrix")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created a matrix stack inside an executable directory")
	}
	if err := writeMatrixClientSecret(deployDir, ""); err != nil {
		t.Fatal(err)
	}
}

func TestMatrixDeployRootFor(t *testing.T) {
	root := t.TempDir()
	matrixDir := filepath.Join(root, "matrix")
	if err := os.MkdirAll(matrixDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := matrixDeployRootFor("", map[string]string{"ATRIUM_MATRIX_DEPLOY_DIR": matrixDir}); got != root {
		t.Fatalf("deploy root from env = %q, want %q", got, root)
	}
	if got := matrixDeployRootFor(root, nil); got != root {
		t.Fatalf("deploy root from bundle = %q, want %q", got, root)
	}
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := matrixDeployRootFor(bin, nil); got != "" {
		t.Fatalf("executable directory resolved to %q", got)
	}
	if got := matrixDeployRootFor("", map[string]string{"ATRIUM_MATRIX_DEPLOY_DIR": t.TempDir()}); got != "" {
		t.Fatalf("non-matrix env directory resolved to %q", got)
	}
}
