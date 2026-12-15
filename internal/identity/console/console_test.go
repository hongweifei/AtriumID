package console

import (
	"net/http/httptest"
	"time"

	"github.com/google/uuid"
	"regexp"
	"strings"
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestNewParsesTemplatesAndAssets(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if renderer.templates == nil || renderer.assets == nil {
		t.Fatal("renderer incomplete")
	}
}

func TestLabels(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	if got := triggerName(localizer, "sensitive_operation"); got != "Sensitive operation" {
		t.Fatalf("trigger label = %q", got)
	}
	if got := policyName(localizer, "forbidden"); got != "Encryption forbidden" {
		t.Fatalf("policy label = %q", got)
	}
	if got := actionName(localizer, "identity.user.created"); got != "User created" {
		t.Fatalf("action label = %q", got)
	}
	if got := actionName(localizer, "custom.vendor.action"); got != "custom.vendor.action" {
		t.Fatalf("unknown action = %q", got)
	}
	if got := scopeName(localizer, "authorization"); got != "Access role and permission claims" {
		t.Fatalf("authorization scope label = %q", got)
	}
	if got := scopeName(localizer, "atrium.service"); got != "Service-to-service access" {
		t.Fatalf("atrium.service scope label = %q", got)
	}
}

func TestEveryTemplateMessageHasEnglishTranslation(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	localizer := bundle.Localizer("en-US")
	pattern := regexp.MustCompile(`\{\{Tf?\s+"([^"]*)"`)
	entries, err := files.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for _, entry := range entries {
		data, err := files.ReadFile("templates/" + entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range pattern.FindAllStringSubmatch(string(data), -1) {
			if !regexp.MustCompile(`\p{Han}`).MatchString(match[1]) {
				continue
			}
			if translated := localizer.T(match[1]); translated == match[1] && match[1] != "简体中文" {
				missing = append(missing, match[1])
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("missing translations: %v", missing)
	}
}

type localizedPage struct {
	Locale  string
	Title   string
	Message string
	Error   string
}

func (p localizedPage) LocaleCode() string { return p.Locale }

func TestRenderUsesSelectedLocale(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "message", localizedPage{
		Locale: "en-US", Title: "检查邮箱", Message: "验证邮件已发送，请打开邮件中的链接完成注册。",
	})
	body := recorder.Body.String()
	if !strings.Contains(body, "Check your email") || !strings.Contains(body, "Verification email sent") {
		t.Fatalf("page is not localized: %s", body)
	}
}

type archivePage struct {
	Locale    string
	Title     string
	Active    string
	Notice    string
	Error     string
	CSRF      string
	Nav       []rolesNavItem
	NavGroups []consoleNavGroup
	User      *store.User
	Tenant    *store.Tenant
	Enabled   bool
	Reason    string
	ActorType string
	ActorID   string
	UpdatedAt *time.Time
}

func (p archivePage) LocaleCode() string           { return p.Locale }
func (p archivePage) Allow(permission string) bool { return permission == "archive.legal_hold.manage" }

func TestRenderArchiveLegalHold(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "console_archive", archivePage{
		Locale: "en-US", Title: "Archive legal hold", CSRF: "token",
		User: &store.User{Username: "alice"}, Tenant: &store.Tenant{Name: "Example"},
		NavGroups: []consoleNavGroup{{Key: "system", Label: "System", Entries: []rolesNavItem{
			{Key: "archive", Href: "/console/archive", Label: "Archive"},
		}}},
		Enabled: true, Reason: "litigation", ActorType: "user", ActorID: "alice", UpdatedAt: &now,
	})
	body := recorder.Body.String()
	if !strings.Contains(body, "Legal hold is active") || !strings.Contains(body, "litigation") {
		t.Fatalf("archive page missing hold state: %s", body)
	}
}

type rolesNavItem struct {
	Key   string
	Href  string
	Label string
}

type consoleNavGroup struct {
	Key     string
	Label   string
	Entries []rolesNavItem
}

type rolesRow struct {
	Role     store.Role
	Perms    []string
	Editable bool
}

type rolesPage struct {
	Locale      string
	Title       string
	Active      string
	CSRF        string
	Notice      string
	Error       string
	Nav         []rolesNavItem
	NavGroups   []consoleNavGroup
	User        *store.User
	Tenant      *store.Tenant
	Roles       []rolesRow
	Builtin     []rolesRow
	Permissions []store.Permission
}

func (p rolesPage) LocaleCode() string { return p.Locale }

func (p rolesPage) Allow(permission string) bool { return true }

func TestRenderRolesPage(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	recorder := httptest.NewRecorder()
	renderer.Render(recorder, 200, "console_roles", rolesPage{
		Locale: "en-US", Title: "Roles", Active: "roles", CSRF: "token",
		User: &store.User{ID: uuid.New(), Username: "admin"},
		NavGroups: []consoleNavGroup{{Key: "identity", Label: "Identity & access", Entries: []rolesNavItem{
			{Key: "users", Href: "/console/users", Label: "Users"},
			{Key: "roles", Href: "/console/roles", Label: "Roles"},
		}}},
		Roles: []rolesRow{{
			Role:  store.Role{ID: uuid.New(), Key: "billing.viewer", Name: "Billing viewer", Description: "Read-only billing", CreatedAt: now},
			Perms: []string{"identity.user.read"}, Editable: true,
		}},
		Builtin:     []rolesRow{{Role: store.Role{ID: uuid.New(), Key: "member", Name: "Member", CreatedAt: now}}},
		Permissions: []store.Permission{{Key: "identity.user.read", Description: "Read users"}},
	})
	body := recorder.Body.String()
	for _, want := range []string{"billing.viewer", "Create role", "Save permissions", "Built-in platform roles", "member"} {
		if !strings.Contains(body, want) {
			t.Fatalf("roles page missing %q: %s", want, body)
		}
	}
}
