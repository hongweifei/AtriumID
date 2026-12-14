package httpapi

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/envfile"
)

func TestInstallationSiteOnlyPostPreservesDatabaseBackedSettings(t *testing.T) {
	env := map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME":     "matrix.example.test",
		"ATRIUM_MATRIX_HOMESERVER_URL":  "https://matrix.example.test",
		"ATRIUM_MATRIX_AS_TOKEN":        "as-token",
		"ATRIUM_MATRIX_HS_TOKEN":        "hs-token",
		"ATRIUM_MATRIX_REDIRECT_URI":    "https://matrix.example.test/oidc/callback",
		"ATRIUM_MATRIX_BACKCHANNEL_URI": "https://matrix.example.test/oidc/backchannel",
		"ATRIUM_ARCHIVER_USER_ID":       "@archiver:matrix.example.test",
		"ATRIUM_MATRIX_ARCHIVER_MXID":   "@archiver:matrix.example.test",
		"ATRIUM_SMTP_HOST":              "mail.example.test",
		"ATRIUM_SMTP_PORT":              "587",
		"ATRIUM_SMTP_TLS":               "starttls",
		"ATRIUM_SMTP_USERNAME":          "mailer",
		"ATRIUM_SMTP_PASSWORD":          "mail-secret",
		"ATRIUM_SMTP_FROM":              "noreply@example.test",
		"ATRIUM_SMTP_TO":                "ops@example.test",
		"ATRIUM_SMTP_TIMEOUT":           "10s",
		"ATRIUM_AUDIT_RETENTION":        "720h",
		"ATRIUM_GITHUB_CLIENT_ID":       "github-id",
		"ATRIUM_GITHUB_CLIENT_SECRET":   "github-secret",
		"ATRIUM_QQ_APP_ID":              "qq-id",
		"ATRIUM_QQ_APP_KEY":             "qq-key",
		"ATRIUM_WECHAT_APP_ID":          "wechat-id",
		"ATRIUM_WECHAT_APP_SECRET":      "wechat-secret",
	}
	cfg := &config.Config{
		Matrix: config.MatrixConfig{ASToken: "as-token", HSToken: "hs-token"},
		SMTP:   config.SMTPConfig{Host: "mail.example.test", Password: "mail-secret"},
	}
	form := url.Values{
		"domain":       {"id.example.test"},
		"tls_mode":     {"self_signed"},
		"tls_cert_pem": {"ignored"},
		"tls_key_pem":  {"ignored"},
	}
	request := httptest.NewRequest("POST", "/console/settings", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updates := map[string]string{}

	matrixChanged, archiveChanged, err := applyInstallationConnectionSettings(request, env, cfg, updates)
	if err != nil {
		t.Fatal(err)
	}
	if matrixChanged || archiveChanged {
		t.Fatalf("site-only POST reported connection changes: matrix=%v archive=%v", matrixChanged, archiveChanged)
	}
	if err := applyInstallationAlertSettings(request, env, cfg, "https://id.example.test", updates); err != nil {
		t.Fatal(err)
	}
	if len(updates) != 0 {
		t.Fatalf("site-only POST rewrites database-backed settings: %#v", updates)
	}
	path := filepath.Join(t.TempDir(), "atrium.env")
	if err := os.WriteFile(path, []byte(
		`ATRIUM_MATRIX_SERVER_NAME='matrix.example.test'`+"\n"+
			`ATRIUM_MATRIX_AS_TOKEN='as-token'`+"\n"+
			`ATRIUM_SMTP_HOST='mail.example.test'`+"\n"+
			`ATRIUM_SMTP_PASSWORD='mail-secret'`+"\n"+
			`ATRIUM_AUDIT_RETENTION='720h'`+"\n"+
			`ATRIUM_GITHUB_CLIENT_ID='github-id'`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := envfile.Merge(path, updates); err != nil {
		t.Fatal(err)
	}
	stored, err := envfile.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME": "matrix.example.test",
		"ATRIUM_MATRIX_AS_TOKEN":    "as-token",
		"ATRIUM_SMTP_HOST":          "mail.example.test",
		"ATRIUM_SMTP_PASSWORD":      "mail-secret",
		"ATRIUM_AUDIT_RETENTION":    "720h",
		"ATRIUM_GITHUB_CLIENT_ID":   "github-id",
	} {
		if got := stored[key]; got != want {
			t.Fatalf("site-only POST changed %s: %q", key, got)
		}
	}
}

func TestInstallationSubmittedBlocksStillUpdate(t *testing.T) {
	env := map[string]string{
		"ATRIUM_MATRIX_SERVER_NAME":    "matrix.example.test",
		"ATRIUM_MATRIX_HOMESERVER_URL": "https://matrix.example.test",
		"ATRIUM_MATRIX_AS_TOKEN":       "as-token",
		"ATRIUM_MATRIX_HS_TOKEN":       "hs-token",
	}
	cfg := &config.Config{Matrix: config.MatrixConfig{ASToken: "as-token", HSToken: "hs-token"}}
	form := url.Values{
		"matrix_server_name":     {"matrix.example.test"},
		"matrix_homeserver_url":  {"https://matrix.example.test"},
		"matrix_redirect_uri":    {"https://matrix.example.test/oidc/callback"},
		"matrix_backchannel_uri": {""},
		"matrix_as_token":        {"new-as-token"},
		"matrix_hs_token":        {"new-hs-token"},
	}
	request := httptest.NewRequest("POST", "/console/settings", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	updates := map[string]string{}
	if _, _, err := applyInstallationConnectionSettings(request, env, cfg, updates); err != nil {
		t.Fatal(err)
	}
	if updates["ATRIUM_MATRIX_AS_TOKEN"] != "new-as-token" {
		t.Fatalf("submitted Matrix block was ignored: %#v", updates)
	}

	smtpForm := url.Values{"smtp_host": {""}}
	smtpRequest := httptest.NewRequest("POST", "/console/settings", strings.NewReader(smtpForm.Encode()))
	smtpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	smtpUpdates := map[string]string{}
	if err := applyInstallationAlertSettings(smtpRequest, map[string]string{"ATRIUM_SMTP_HOST": "mail.example.test"}, cfg, "https://id.example.test", smtpUpdates); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ATRIUM_SMTP_HOST", "ATRIUM_SMTP_PASSWORD", "ATRIUM_SMTP_TO"} {
		if value, ok := smtpUpdates[key]; !ok || value != "" {
			t.Fatalf("submitted SMTP block did not clear %s: %#v", key, smtpUpdates)
		}
	}
}
