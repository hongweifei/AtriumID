//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

var consentCSRFPattern = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// TestConsentPageDecisions submits the two buttons of the consent page the way a
// browser does and expects the authorisation response to leave for the client.
func TestConsentPageDecisions(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "consent-" + uuid.NewString()[:8], Name: "Consent tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	user := platformCreateUser(t, st, tenant.ID, "consent-"+uuid.NewString()[:8]+"@example.test", now)
	client := &store.Client{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: "consent-" + uuid.NewString()[:8],
		Name: "Consent client", IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid", "profile", "email"}, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatalf("client: %v", err)
	}
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, user, now)

	for _, decision := range []string{"approve", "deny"} {
		request := &store.AuthRequest{
			ID: uuid.New(), TenantID: tenant.ID, ClientID: client.ClientID,
			RedirectURI: "https://client.example/cb", Scopes: []string{"openid"},
			State: "state-" + decision, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}
		if err := st.CreateAuthRequest(ctx, request); err != nil {
			t.Fatalf("auth request: %v", err)
		}
		if err := st.SetAuthRequestUser(ctx, request.ID, user.ID, session.ID, now, []string{"pwd"}, "urn:atrium:acr:pwd"); err != nil {
			t.Fatalf("attach user: %v", err)
		}

		page := consolePlatformServe(server, cookieRequest(server, session, http.MethodGet, "/consent?rid="+request.ID.String(), nil))
		if page.Code != http.StatusOK {
			t.Fatalf("%s consent page status = %d: %s", decision, page.Code, page.Body.String())
		}
		match := consentCSRFPattern.FindStringSubmatch(page.Body.String())
		if match == nil {
			t.Fatalf("%s consent page has no csrf field: %s", decision, page.Body.String())
		}
		// A browser cancels the redirect that answers the client unless that origin is
		// an allowed form target on the page whose form it submitted.
		if csp := page.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://client.example;") {
			t.Fatalf("%s consent page form-action does not allow the callback: %q", decision, csp)
		}
		login := consolePlatformServe(server, cookieRequest(server, session, http.MethodGet, "/login?rid="+request.ID.String(), nil))
		if login.Code != http.StatusOK {
			t.Fatalf("%s sign-in page status = %d: %s", decision, login.Code, login.Body.String())
		}
		if csp := login.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' https://client.example;") {
			t.Fatalf("%s sign-in page form-action does not allow the callback: %q", decision, csp)
		}
		form := url.Values{"rid": {request.ID.String()}, "csrf": {match[1]}, "decision": {decision}}
		response := consolePlatformServe(server, cookieRequest(server, session, http.MethodPost, "/consent", form))
		if response.Code != http.StatusFound {
			t.Fatalf("%s consent submit status = %d: %s", decision, response.Code, response.Body.String())
		}
		location := response.Header().Get("Location")
		if !strings.HasPrefix(location, "https://client.example/cb?") || !strings.Contains(location, "state=") {
			t.Fatalf("%s consent redirect = %q", decision, location)
		}
		if decision == "approve" && !strings.Contains(location, "code=") {
			t.Fatalf("approval did not issue a code: %q", location)
		}
		if decision == "deny" && !strings.Contains(location, "error=access_denied") {
			t.Fatalf("denial did not report access_denied: %q", location)
		}
		// A second submission (double click or a stale form) must answer deterministically
		// instead of failing: the approval already issued this request's code.
		if decision == "approve" {
			replay := consolePlatformServe(server, cookieRequest(server, session, http.MethodPost, "/consent", form))
			if replay.Code != http.StatusConflict {
				t.Fatalf("replayed consent status = %d: %s", replay.Code, replay.Body.String())
			}
			if strings.Contains(replay.Body.String(), "internal_error") {
				t.Fatalf("replayed consent answered with an internal error: %s", replay.Body.String())
			}
		}
	}
}

func cookieRequest(server *Server, session *store.Session, method, target string, form url.Values) *http.Request {
	var request *http.Request
	if form != nil {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(session.ID.String())})
	return request
}
