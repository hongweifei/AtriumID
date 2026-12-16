package console

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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
	Locale   string
	Title    string
	Message  string
	Error    string
	Link     string
	LinkText string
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
	Query       string
	Total       int
	Page        int
	PageCount   int
	PrevURL     string
	NextURL     string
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

// publicAuthPage carries every field the unauthenticated account-center
// templates read, so one fixture can render each of them.
type publicAuthPage struct {
	Locale                string
	Title                 string
	Message               string
	Error                 string
	Link                  string
	LinkText              string
	Tenant                string
	CSRF                  string
	Token                 string
	RID                   string
	Username              string
	BrandName             string
	ClientName            string
	LogoData              string
	SupportEmail          string
	Disabled              bool
	MFAChallenge          bool
	PasskeyAvailable      bool
	RegistrationAvailable bool
	Providers             []publicAuthProvider
}

type publicAuthProvider struct {
	ID    string
	Label string
}

func (p publicAuthPage) LocaleCode() string { return p.Locale }

func publicAuthRenderer(t *testing.T) *Renderer {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return renderer
}

func renderPublicAuth(t *testing.T, name string, page publicAuthPage) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	publicAuthRenderer(t).Render(recorder, 200, name, page)
	return recorder.Body.String()
}

func TestPublicAuthPagesLinkToNoAdminConsole(t *testing.T) {
	for _, name := range []string{"login", "register", "forgot", "reset", "message"} {
		body := renderPublicAuth(t, name, publicAuthPage{
			Locale: "en-US", Title: "Sign in", Message: "Registration is closed.", Link: "/login",
			LinkText: "返回登录", CSRF: "token", Token: "token", RID: "rid",
			BrandName: "Atrium", ClientName: "Example app", Tenant: "Example",
		})
		if links := adminConsoleLinks(body); len(links) > 0 {
			t.Fatalf("%s page links to the admin console: %v", name, links)
		}
	}
}

// adminConsoleLinks lists navigation links into /console, ignoring the public
// pages' own asset URLs under /console/assets.
func adminConsoleLinks(body string) []string {
	var links []string
	for _, match := range adminConsoleLinkPattern.FindAllStringSubmatch(body, -1) {
		if !strings.HasPrefix(match[1], "/console/assets/") {
			links = append(links, match[1])
		}
	}
	return links
}

var adminConsoleLinkPattern = regexp.MustCompile(`href="(/console[^"]*)"`)

func TestLoginPageShowsCreateAccountOnlyWhenRegistrationIsAvailable(t *testing.T) {
	page := publicAuthPage{
		Locale: "en-US", Title: "Sign in", RID: "rid", CSRF: "token",
		BrandName: "Atrium", ClientName: "Example app",
	}
	body := renderPublicAuth(t, "login", page)
	if strings.Contains(body, `href="/register"`) {
		t.Fatalf("closed registration still offers create account: %s", body)
	}
	if !strings.Contains(body, `href="/forgot-password"`) {
		t.Fatalf("sign-in page lost its recovery link: %s", body)
	}

	page.RegistrationAvailable = true
	body = renderPublicAuth(t, "login", page)
	if !strings.Contains(body, `href="/register"`) || !strings.Contains(body, "Create account") {
		t.Fatalf("open registration does not offer create account: %s", body)
	}
}

func TestRegistrationClosedMessageOffersReturnToSignIn(t *testing.T) {
	body := renderPublicAuth(t, "message", publicAuthPage{
		Locale: "en-US", Title: "Sign up", Message: "Self-registration is not open.",
		Link: "/login", LinkText: "Back to sign in",
	})
	if !strings.Contains(body, `href="/login"`) || !strings.Contains(body, "Back to sign in") {
		t.Fatalf("message page lost its return link: %s", body)
	}
}

// selfServicePage carries every field the self-service template reads.
type selfServicePage struct {
	Locale            string
	Title             string
	Notice            string
	CSRF              string
	Username          string
	DisplayName       string
	Email             string
	LocalePreference  string
	Locales           []i18n.Locale
	TOTPEnabled       bool
	RecoveryCodes     int
	Passkeys          []any
	PasswordChanged   time.Time
	SharedCredential  bool
	CredentialOwner   string
	ConsoleAccessible bool
}

func (p selfServicePage) LocaleCode() string { return p.Locale }

func TestSelfServiceConsoleEntryFollowsPermissions(t *testing.T) {
	for _, accessible := range []bool{false, true} {
		page := selfServicePage{Locale: "en-US", Title: "Account self-service", Username: "alice", ConsoleAccessible: accessible}
		recorder := httptest.NewRecorder()
		publicAuthRenderer(t).Render(recorder, 200, "selfservice", page)
		body := recorder.Body.String()
		if got := strings.Contains(body, `href="/console/"`); got != accessible {
			t.Fatalf("console entry shown = %v, want %v: %s", got, accessible, body)
		}
	}
}

// TestRenderFormActionAllowsClientCallback pins the header shape that lets a
// browser follow the account center's form submission to the OAuth client.
func TestRenderFormActionAllowsClientCallback(t *testing.T) {
	page := publicAuthPage{Locale: "en-US", Title: "Sign in", RID: "rid", CSRF: "token"}
	plain := httptest.NewRecorder()
	publicAuthRenderer(t).Render(plain, http.StatusOK, "login", page)
	if csp := plain.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self';") {
		t.Fatalf("console page without a callback target changed its form-action: %q", csp)
	}
	withClient := httptest.NewRecorder()
	publicAuthRenderer(t).RenderWithFormAction(withClient, http.StatusOK, "login", page, "https://client.example")
	csp := withClient.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "form-action 'self' https://client.example;") {
		t.Fatalf("callback origin missing from form-action: %q", csp)
	}
}
