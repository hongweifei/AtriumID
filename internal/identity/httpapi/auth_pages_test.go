package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/mail"
)

// publicAuthServer assembles the pieces the unauthenticated account-center
// handlers need. It deliberately has no mailer and no database-backed state.
func publicAuthServer(t *testing.T) *Server {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{
		cfg:     &config.Config{},
		log:     slog.New(slog.DiscardHandler),
		console: renderer,
		i18n:    i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName},
	}
}

func servePublicAuth(server *Server, target string, handler http.HandlerFunc) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	server.i18n.Middleware(handler).ServeHTTP(recorder, request)
	return recorder
}

func TestPublicAuthHandlersLinkToNoAdminConsole(t *testing.T) {
	server := publicAuthServer(t)
	for _, tc := range []struct {
		target  string
		handler http.HandlerFunc
	}{
		{"/register", server.registerPage},
		{"/forgot-password", server.forgotPage},
	} {
		body := servePublicAuth(server, tc.target, tc.handler).Body.String()
		if links := consoleLinks(body); len(links) > 0 {
			t.Fatalf("%s links to the admin console: %v", tc.target, links)
		}
	}
}

func TestRegistrationClosedPageOffersSignIn(t *testing.T) {
	server := publicAuthServer(t)
	recorder := servePublicAuth(server, "/register", server.registerPage)
	body := recorder.Body.String()
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(body, `href="/login"`) || !strings.Contains(body, "返回登录") {
		t.Fatalf("closed registration page has no sign-in link: %s", body)
	}
}

func TestRegistrationUnavailableWithoutConfigOrMail(t *testing.T) {
	server := &Server{cfg: &config.Config{}}
	if server.registrationAvailable(context.Background()) {
		t.Fatal("registration reported available without a registration tenant")
	}
	server.cfg.RegistrationTenant = "example"
	if server.registrationAvailable(context.Background()) {
		t.Fatal("registration reported available without a mailer")
	}
}

// TestLoginPageRegistrationLinkFollowsAvailability renders the real sign-in
// handler: the create-account link appears only once registration is open.
func TestLoginPageRegistrationLinkFollowsAvailability(t *testing.T) {
	server, st, now := dynamicRegistrationServer(t)
	bundle, err := i18n.New()
	if err != nil {
		t.Fatal(err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatal(err)
	}
	server.console = renderer
	server.i18n = i18n.Handler{Bundle: bundle, Default: "zh-CN", CookieName: i18n.CookieName}
	server.cookieKey = []byte("0123456789abcdef0123456789abcdef")
	server.cfg.Token = config.TokenConfig{AuthRequestTTL: time.Minute}

	ctx := context.Background()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "auth-pages-" + uuid.NewString()[:8], Name: "Auth pages",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	client := &store.Client{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: "auth-pages-" + uuid.NewString()[:8],
		Name: "Auth pages client", IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatalf("create client: %v", err)
	}
	request := &store.AuthRequest{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: client.ClientID,
		RedirectURI: "https://client.example/cb", Scopes: []string{"openid"},
		CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	}
	if err := st.CreateAuthRequest(ctx, request); err != nil {
		t.Fatalf("create auth request: %v", err)
	}

	signIn := "/login?rid=" + request.ID.String()
	body := servePublicAuth(server, signIn, server.loginPage).Body.String()
	if strings.Contains(body, `href="/register"`) {
		t.Fatalf("closed registration still offers create account: %s", body)
	}
	if links := consoleLinks(body); len(links) > 0 {
		t.Fatalf("sign-in page links to the admin console: %v", links)
	}

	server.cfg.RegistrationTenant = tenant.Slug
	mailer, err := mail.New(config.SMTPConfig{Host: "127.0.0.1", Port: 25, Mode: "plain", From: "noreply@example.test"})
	if err != nil {
		t.Fatalf("mail client: %v", err)
	}
	server.mailer = mailer
	body = servePublicAuth(server, signIn, server.loginPage).Body.String()
	if !strings.Contains(body, `href="/register"`) {
		t.Fatalf("open registration does not offer create account: %s", body)
	}
}

// consoleLinks lists navigation links into /console, ignoring the public pages'
// own asset URLs under /console/assets.
func consoleLinks(body string) []string {
	var links []string
	for _, match := range consoleLinkPattern.FindAllStringSubmatch(body, -1) {
		if !strings.HasPrefix(match[1], "/console/assets/") {
			links = append(links, match[1])
		}
	}
	return links
}

var consoleLinkPattern = regexp.MustCompile(`href="(/console[^"]*)"`)

// TestSelfServicePageAnswersAnonymousVisitor covers the page route: without a
// session the account center answers with a notice, never a problem document.
func TestSelfServicePageAnswersAnonymousVisitor(t *testing.T) {
	server := publicAuthServer(t)
	recorder := servePublicAuth(server, "/self-service/", server.selfServicePage)
	body := recorder.Body.String()
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
	if strings.Contains(body, "login_required") || strings.Contains(body, `"status":401`) {
		t.Fatalf("self-service page answered with a problem document: %s", body)
	}
	if !strings.Contains(body, `<!doctype html>`) {
		t.Fatalf("self-service page is not a rendered page: %s", body)
	}
}
