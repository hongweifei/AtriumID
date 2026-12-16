package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestConsoleReadableSettingsFiltersAndOrdersSections(t *testing.T) {
	sections := consoleReadableSettings(policy.NewPermissionSet("saml.sp.read", "deployment.settings.read"))
	var slugs []string
	for _, section := range sections {
		slugs = append(slugs, section.Slug)
	}
	want := []string{"site", "config", "branding", "matrix", "saml"}
	if strings.Join(slugs, ",") != strings.Join(want, ",") {
		t.Fatalf("sections = %v, want %v", slugs, want)
	}
	if got := consoleReadableSettings(policy.NewPermissionSet("policy.mfa.write")); len(got) != 1 || got[0].Slug != "policies" {
		t.Fatalf("mfa-only sections = %#v", got)
	}
	if got := consoleReadableSettings(policy.NewPermissionSet("identity.user.read")); len(got) != 0 {
		t.Fatalf("unrelated permission reveals %#v", got)
	}
}

func TestConsoleSettingsRedirectKeepsQuery(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/console/saml?q=acme&status=enabled&notice=%E5%B7%B2%E4%BF%9D%E5%AD%98&page=2", nil)
	consoleSettingsRedirect("saml")(recorder, request)
	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d", recorder.Code)
	}
	location, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	query := location.Query()
	if location.Path != "/console/settings" || query.Get("tab") != "saml" ||
		query.Get("q") != "acme" || query.Get("status") != "enabled" ||
		query.Get("page") != "2" || query.Get("notice") != "已保存" {
		t.Fatalf("location = %s", location)
	}
}

func TestConsoleSettingsRendersSelectedTab(t *testing.T) {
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
		cfg:       &config.Config{},
		i18n:      i18n.Handler{Bundle: bundle},
	}
	state := &consoleContext{
		Session:     &store.Session{ID: uuid.New()},
		User:        &store.User{ID: uuid.New(), Username: "operator", Status: "active"},
		Tenant:      &store.Tenant{ID: uuid.New(), Slug: "example", Name: "Example", BrandName: "Example"},
		Permissions: policy.NewPermissionSet("deployment.settings.read"),
	}
	ctx := i18n.WithLocalizer(context.Background(), bundle.Localizer("zh-CN"))
	ctx = context.WithValue(ctx, consoleContextKey{}, state)

	recorder := httptest.NewRecorder()
	server.consoleSettings(recorder, httptest.NewRequest(http.MethodGet, "/console/settings?tab=branding", nil).WithContext(ctx))
	if recorder.Code != http.StatusOK {
		t.Fatalf("branding tab = %d: %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`<a href="/console/settings?tab=branding" aria-current="true">品牌</a>`,
		`<a href="/console/settings?tab=site">站点与证书</a>`,
		`class="nav-link active" href="/console/settings" aria-current="page"`,
		`action="/console/branding"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("branding tab missing %q: %s", want, body)
		}
	}
	for _, hidden := range []string{"tab=archive", "tab=policies"} {
		if strings.Contains(body, hidden) {
			t.Fatalf("branding tab exposes unreadable %q", hidden)
		}
	}

	recorder = httptest.NewRecorder()
	server.consoleSettings(recorder, httptest.NewRequest(http.MethodGet, "/console/settings", nil).WithContext(ctx))
	if recorder.Code != http.StatusOK {
		t.Fatalf("default tab = %d: %s", recorder.Code, recorder.Body.String())
	}
	body = recorder.Body.String()
	if !strings.Contains(body, `<a href="/console/settings?tab=site" aria-current="true">站点与证书</a>`) {
		t.Fatalf("default tab is not the first readable section: %s", body)
	}
	if !strings.Contains(body, "安装配置") {
		t.Fatalf("default tab did not render the installation section: %s", body)
	}
}
