package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func newPlatformConsoleTestServer(t *testing.T, locale string) (*Server, context.Context) {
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
		cfg:       &config.Config{},
	}
	ctx := i18n.WithLocalizer(context.Background(), bundle.Localizer(locale))
	return server, ctx
}

func platformConsoleContext(ctx context.Context, permissions ...string) context.Context {
	state := &consoleContext{
		Session:     &store.Session{ID: uuid.New()},
		User:        &store.User{ID: uuid.New(), Username: "operator", Status: "active"},
		Tenant:      &store.Tenant{ID: uuid.New(), Slug: "example", Name: "Example"},
		Permissions: policy.NewPermissionSet(permissions...),
	}
	return context.WithValue(ctx, consoleContextKey{}, state)
}

func TestConsolePlatformNavRequiresReadPermission(t *testing.T) {
	server, ctx := newPlatformConsoleTestServer(t, "en-US")
	tenantView := server.newConsoleView(platformConsoleContext(ctx, "identity.user.read"), "总览", "dashboard")
	for _, entry := range tenantView.Nav {
		if entry.Key == "platform" {
			t.Fatal("tenant administrator sees the platform directory")
		}
	}
	platformView := server.newConsoleView(platformConsoleContext(ctx, "platform.identity.read"), "Platform identities", "platform")
	var href string
	for _, entry := range platformView.Nav {
		if entry.Key == "platform" {
			href = entry.Href
			if entry.Label != "Platform identities" {
				t.Fatalf("platform nav label = %q", entry.Label)
			}
		}
	}
	if href != "/console/platform/identities" {
		t.Fatalf("platform nav href = %q", href)
	}
}

func TestConsolePlatformRoutesRefuseTenantAdministrator(t *testing.T) {
	server, ctx := newPlatformConsoleTestServer(t, "en-US")
	ctx = platformConsoleContext(ctx, "identity.user.read")
	cases := []struct {
		name    string
		handle  func(http.ResponseWriter, *http.Request)
		request *http.Request
	}{
		{"list", server.consolePlatformIdentities, httptest.NewRequest(http.MethodGet, "/console/platform/identities", nil)},
		{"detail", server.consolePlatformIdentity, httptest.NewRequest(http.MethodGet, "/console/platform/identities/"+uuid.NewString(), nil)},
		{"merge", server.consolePlatformIdentityMerge, httptest.NewRequest(http.MethodPost, "/console/platform/identities/"+uuid.NewString()+"/merge", strings.NewReader(""))},
	}
	for _, test := range cases {
		recorder := httptest.NewRecorder()
		test.handle(recorder, test.request.WithContext(ctx))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d: %s", test.name, recorder.Code, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "Missing permission platform.identity.read") &&
			!strings.Contains(recorder.Body.String(), "Missing permission platform.identity.manage") {
			t.Fatalf("%s body is not a localized permission alert: %s", test.name, recorder.Body.String())
		}
	}
}

func TestConsolePlatformIdentityHrefKeepsFilters(t *testing.T) {
	href := consolePlatformIdentityHref("alice@example.test", "suspended", "cursor-1", "")
	parsed, err := url.Parse(href)
	if err != nil {
		t.Fatalf("href parse: %v", err)
	}
	if parsed.Path != "/console/platform/identities" {
		t.Fatalf("path = %q", parsed.Path)
	}
	query := parsed.Query()
	if query.Get("q") != "alice@example.test" || query.Get("status") != "suspended" || query.Get("cursor") != "cursor-1" {
		t.Fatalf("next page drops filters: %s", href)
	}
	prev := consolePlatformIdentityHref("alice@example.test", "suspended", "", "before-1")
	parsed, err = url.Parse(prev)
	if err != nil {
		t.Fatalf("prev href parse: %v", err)
	}
	query = parsed.Query()
	if query.Get("q") != "alice@example.test" || query.Get("status") != "suspended" || query.Get("before") != "before-1" || query.Get("cursor") != "" {
		t.Fatalf("previous page drops filters: %s", prev)
	}
	exportHref := consolePlatformIdentityExportHref("alice", "active")
	parsed, err = url.Parse(exportHref)
	if err != nil {
		t.Fatalf("export href parse: %v", err)
	}
	if parsed.Path != "/console/platform/identities/export.csv" || parsed.Query().Get("q") != "alice" || parsed.Query().Get("status") != "active" {
		t.Fatalf("export href = %s", exportHref)
	}
	if got := consolePlatformIdentityHref("", "", "", ""); got != "/console/platform/identities" {
		t.Fatalf("reset href = %q", got)
	}
}

func TestPlatformCSVFieldsAndDocument(t *testing.T) {
	if got := platformCSVField("=HYPERLINK(\"x\")"); got != "'=HYPERLINK(\"x\")" {
		t.Fatalf("formula field = %q", got)
	}
	if got := platformCSVField("  +1"); got != "'  +1" {
		t.Fatalf("indented formula field = %q", got)
	}
	if got := platformCSVField("alice@example.test"); got != "alice@example.test" {
		t.Fatalf("normal field = %q", got)
	}
	linked := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tenantID := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	userID := uuid.MustParse("00000000-0000-0000-0000-000000000003")
	var body bytes.Buffer
	err := writePlatformIdentityCSV(&body, []store.PlatformIdentityExportRow{{
		PlatformIdentityID: uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		PrimaryEmail:       "=cmd@example.test",
		DisplayName:        `Doe, "Jane"`,
		DirectoryStatus:    "active",
		TenantID:           &tenantID,
		TenantSlug:         "example",
		TenantName:         "Example",
		UserID:             &userID,
		Username:           "jane",
		UserEmail:          "jane@example.test",
		UserStatus:         "active",
		LinkSource:         "manual",
		LinkedAt:           &linked,
	}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(body.String(), "\r\n"), "\r\n")
	if len(lines) != 2 {
		t.Fatalf("csv lines = %d: %q", len(lines), body.String())
	}
	if lines[0] != "platform_id,primary_email,display_name,directory_status,tenant_slug,tenant_name,user_id,username,user_email,user_status,link_source,linked_at" {
		t.Fatalf("header = %q", lines[0])
	}
	if !strings.Contains(lines[1], `,'=cmd@example.test,`) || !strings.Contains(lines[1], `"Doe, ""Jane"""`) {
		t.Fatalf("row escaping = %q", lines[1])
	}
	if !strings.Contains(lines[1], linked.Format(time.RFC3339)) {
		t.Fatalf("linked_at = %q", lines[1])
	}
}

func TestConsolePlatformListRejectsInvalidStatus(t *testing.T) {
	server, ctx := newPlatformConsoleTestServer(t, "en-US")
	ctx = platformConsoleContext(ctx, "platform.identity.read")
	request := httptest.NewRequest(http.MethodGet, "/console/platform/identities?status=archived", nil)
	recorder := httptest.NewRecorder()
	server.consolePlatformIdentities(recorder, request.WithContext(ctx))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "Invalid status filter") {
		t.Fatalf("body is not localized: %s", recorder.Body.String())
	}
}
