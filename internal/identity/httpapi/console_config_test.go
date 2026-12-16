package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/settings"
)

type configTestRepository struct {
	rows map[string]store.AppSetting
}

func (f *configTestRepository) ListAppSettings(context.Context) (map[string]store.AppSetting, error) {
	return f.rows, nil
}

func (f *configTestRepository) CountAppSettings(context.Context) (int, error) {
	return len(f.rows), nil
}

func (f *configTestRepository) UpsertAppSettings(context.Context, map[string]store.AppSetting, string) error {
	return nil
}

func newConfigConsoleTestServer(t *testing.T, locale string, rows map[string]store.AppSetting) (*Server, context.Context) {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{
		cookieKey: []byte("0123456789abcdef0123456789abcdef"),
		log:       slog.New(slog.DiscardHandler),
		console:   renderer,
		cfg:       &config.Config{HTTPAddr: ":8443", EnvFile: "atrium.env"},
	}
	server.settings = settings.New(&configTestRepository{rows: rows})
	ctx := i18n.WithLocalizer(context.Background(), bundle.Localizer(locale))
	return server, ctx
}

func configConsoleContext(ctx context.Context, permissions ...string) context.Context {
	state := &consoleContext{
		Session:     &store.Session{ID: uuid.New()},
		User:        &store.User{ID: uuid.New(), Username: "operator", Status: "active"},
		Tenant:      &store.Tenant{ID: uuid.New(), Slug: "example", Name: "Example"},
		Permissions: policy.NewPermissionSet(permissions...),
	}
	return context.WithValue(ctx, consoleContextKey{}, state)
}

func TestConsoleConfigRequiresReadPermission(t *testing.T) {
	server, ctx := newConfigConsoleTestServer(t, "zh-CN", nil)
	recorder := httptest.NewRecorder()
	server.consoleConfig(recorder, httptest.NewRequest(http.MethodGet, "/console/config", nil).
		WithContext(configConsoleContext(ctx, "identity.user.read")))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "deployment.settings.read") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestConsoleConfigSaveRequiresCSRF(t *testing.T) {
	server, ctx := newConfigConsoleTestServer(t, "zh-CN", nil)
	request := httptest.NewRequest(http.MethodPost, "/console/config", strings.NewReader("setting.smtp.host=mail.example.com"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	server.consoleConfigSave(recorder, request.WithContext(configConsoleContext(ctx, "deployment.settings.write")))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "表单校验失败") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestConsoleSettingsNavRequiresReadPermission(t *testing.T) {
	server, ctx := newConfigConsoleTestServer(t, "zh-CN", nil)
	without := server.newConsoleView(configConsoleContext(ctx, "identity.user.read"), "总览", "dashboard")
	for _, entry := range without.Nav {
		if entry.Key == "settings" {
			t.Fatal("nav exposes the settings center without permission")
		}
	}
	with := server.newConsoleView(configConsoleContext(ctx, "deployment.settings.read"), "总览", "dashboard")
	for _, entry := range with.Nav {
		if entry.Key == "settings" {
			if entry.Href != "/console/settings" || entry.Label != "设置" {
				t.Fatalf("nav = %#v", entry)
			}
			return
		}
	}
	t.Fatal("nav entry missing")
}

func TestConsoleNavGroupsDropEmptySections(t *testing.T) {
	server, ctx := newConfigConsoleTestServer(t, "zh-CN", nil)
	view := server.newConsoleView(configConsoleContext(ctx, "identity.user.read"), "总览", "dashboard")

	if len(view.NavGroups) != 2 {
		t.Fatalf("groups = %#v", view.NavGroups)
	}
	if view.NavGroups[0].Key != "workspace" || view.NavGroups[0].Label != "工作台" {
		t.Fatalf("first group = %#v", view.NavGroups[0])
	}
	if view.NavGroups[1].Key != "identity" || view.NavGroups[1].Label != "身份与权限" {
		t.Fatalf("second group = %#v", view.NavGroups[1])
	}
	total := 0
	grouped := map[string]string{}
	for _, group := range view.NavGroups {
		if len(group.Entries) == 0 {
			t.Fatalf("empty group %q survived filtering", group.Key)
		}
		for _, entry := range group.Entries {
			if entry.Group != group.Key {
				t.Fatalf("entry %q in group %q claims %q", entry.Key, group.Key, entry.Group)
			}
			if _, ok := grouped[entry.Key]; ok {
				t.Fatalf("entry %q rendered twice", entry.Key)
			}
			grouped[entry.Key] = group.Key
			total++
		}
	}
	if total != len(view.Nav) {
		t.Fatalf("grouped %d entries, flat nav has %d", total, len(view.Nav))
	}
	for _, entry := range view.Nav {
		if grouped[entry.Key] != entry.Group {
			t.Fatalf("flat entry %#v missing from its group", entry)
		}
	}
	for _, key := range []string{"roles", "policies", "archive", "clients", "saml", "spaces", "matrix", "branding", "installation", "config", "audit", "platform"} {
		if _, ok := grouped[key]; ok {
			t.Fatalf("permission-filtered entry %q survived in groups", key)
		}
	}
	if grouped["dashboard"] != "workspace" || grouped["users"] != "identity" || grouped["directory"] != "identity" {
		t.Fatalf("grouped entries = %#v", grouped)
	}
}

func TestConfigPageDataHidesSecrets(t *testing.T) {
	data := configPageData(map[string]string{
		"smtp.host":     "mail.example.com",
		"smtp.password": "super-secret-value",
	})
	var host, password *ConfigField
	for groupIndex := range data.Groups {
		for fieldIndex := range data.Groups[groupIndex].Fields {
			field := &data.Groups[groupIndex].Fields[fieldIndex]
			switch field.Key {
			case "smtp.host":
				host = field
			case "smtp.password":
				password = field
			}
		}
	}
	if host == nil || password == nil {
		t.Fatal("catalogue fields missing from page data")
	}
	if host.Value != "mail.example.com" || host.Secret {
		t.Fatalf("host field = %#v", host)
	}
	if password.Value != "" || !password.Secret || !password.Configured {
		t.Fatalf("password field = %#v", password)
	}
	if strings.Contains(strings.Join([]string{password.Value, password.Placeholder, password.Help}, " "), "super-secret-value") {
		t.Fatal("secret value leaked into page data")
	}
}

func TestMaskDatabaseURL(t *testing.T) {
	masked := maskDatabaseURL("postgres://atrium:super-secret@db.example.com:5432/atrium?sslmode=require")
	if strings.Contains(masked, "super-secret") {
		t.Fatalf("password leaked: %s", masked)
	}
	if !strings.Contains(masked, "atrium:***@db.example.com") {
		t.Fatalf("masked = %q", masked)
	}
}

func TestConsoleConfigPageRendersRuntimeSettings(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	data := configPageData(map[string]string{
		"smtp.host":     "mail.example.com",
		"smtp.password": "super-secret-value",
		"smtp.tls":      "tls",
	})
	data.Bootstrap = ConfigBootstrap{
		Issuer:          "https://id.example.com",
		HTTPAddr:        ":8443",
		DataDir:         "/var/lib/atrium",
		DatabaseURL:     "postgres://atrium:***@db.example.com:5432/atrium",
		TLSCertFile:     "/etc/atrium/tls/cert.pem",
		TLSKeyFile:      "/etc/atrium/tls/key.pem",
		EnvFile:         "/etc/atrium/atrium.env",
		SecretsProvider: "database",
	}
	data.consoleView = consoleView{
		Locale: "en-US", Title: "Apply configuration", Active: "config", CSRF: "csrf-token",
		User:  &store.User{Username: "operator"},
		Perms: policy.NewPermissionSet("deployment.settings.write"),
		NavGroups: []navGroup{{
			Key: "system", Label: "System", Entries: []navEntry{
				{Key: "config", Href: "/console/config", Label: "Apply configuration", Group: "system"},
			},
		}},
	}
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, http.StatusOK, "console_config", data)
	body := recorder.Body.String()
	for _, want := range []string{
		`action="/console/config"`,
		`name="csrf" value="csrf-token"`,
		`name="setting.smtp.host" value="mail.example.com"`,
		`name="setting.smtp.password" autocomplete="new-password"`,
		`value="tls" selected`,
		"Save application settings",
		"Configured",
		"postgres://atrium:***@db.example.com:5432/atrium",
		"/etc/atrium/atrium.env",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("config page missing %q", want)
		}
	}
	if strings.Contains(body, "super-secret-value") {
		t.Fatal("secret value rendered into the page")
	}
}
