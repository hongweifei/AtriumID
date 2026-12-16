//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

type consoleSearchJSONResult struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
	Meta  string `json:"meta"`
	Href  string `json:"href"`
}

type consoleSearchJSONResponse struct {
	Results []consoleSearchJSONResult `json:"results"`
}

func consoleSearchDecode(t *testing.T, recorder *httptest.ResponseRecorder) consoleSearchJSONResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("search status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var payload consoleSearchJSONResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode search: %v: %s", err, recorder.Body.String())
	}
	return payload
}

func consoleSearchFind(payload consoleSearchJSONResponse, kind, label string) (consoleSearchJSONResult, bool) {
	for _, result := range payload.Results {
		if result.Kind == kind && result.Label == label {
			return result, true
		}
	}
	return consoleSearchJSONResult{}, false
}

// TestConsoleSearchEntities covers the command palette endpoint: matching objects
// carry their page link, the client source stays hidden from an operator without
// the client permission, and a blank term returns nothing.
func TestConsoleSearchEntities(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := consolePlatformNewTenant(t, st, "search", now)
	admin := platformCreateUser(t, st, tenant.ID, "search-admin-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, admin.ID, "tenant.admin", now)

	marker := "pal-" + uuid.NewString()[:8]
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "u-" + marker,
		Email: "u-" + marker + "@example.test", DisplayName: "Palette User", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("user: %v", err)
	}
	client := &store.Client{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: "c-" + marker, Name: "Palette Client",
		IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatalf("client: %v", err)
	}
	role := &store.Role{
		ID: uuid.New(), TenantID: &tenant.ID, Key: "r-" + marker, Name: "Palette Role", CreatedAt: now,
	}
	if err := st.CreateRole(ctx, role); err != nil {
		t.Fatalf("role: %v", err)
	}
	space := &store.Space{
		ID: uuid.New(), TenantID: tenant.ID, Key: "s-" + marker, Name: "Palette Space",
		Status: "ready", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateSpace(ctx, space); err != nil {
		t.Fatalf("space: %v", err)
	}

	server := consolePlatformServer(t, st)
	adminSession := consolePlatformSession(t, st, admin, now)
	searchPath := "/console/search?q=" + url.QueryEscape(marker)
	payload := consoleSearchDecode(t, consolePlatformServe(server, consolePlatformRequest(server, adminSession, http.MethodGet, searchPath, nil)))

	checks := []struct {
		kind, label, href string
	}{
		{"user", user.Username, "/console/users/" + user.ID.String()},
		{"client", client.ClientID, "/console/clients/" + client.ClientID},
		{"role", role.Key, "/console/roles?q=" + url.QueryEscape(role.Key)},
		{"space", space.Key, "/console/spaces?q=" + url.QueryEscape(space.Key)},
	}
	for _, check := range checks {
		result, ok := consoleSearchFind(payload, check.kind, check.label)
		if !ok {
			t.Fatalf("%s %q missing from %+v", check.kind, check.label, payload.Results)
		}
		if result.Href != check.href {
			t.Fatalf("%s href = %q, want %q", check.kind, result.Href, check.href)
		}
	}

	readerRole := &store.Role{
		ID: uuid.New(), TenantID: &tenant.ID, Key: "reader-" + marker, Name: "Directory reader", CreatedAt: now,
	}
	if err := st.CreateRole(ctx, readerRole); err != nil {
		t.Fatalf("reader role: %v", err)
	}
	if err := st.ReplaceRolePermissions(ctx, readerRole.ID, []string{"identity.user.read"}); err != nil {
		t.Fatalf("reader permissions: %v", err)
	}
	limited := platformCreateUser(t, st, tenant.ID, "search-limited-"+uuid.NewString()[:8]+"@example.test", now)
	if err := st.CreateBinding(ctx, &store.Binding{
		ID: uuid.New(), TenantID: tenant.ID, RoleID: readerRole.ID, RoleKey: readerRole.Key,
		SubjectKind: "user", SubjectID: limited.ID, ScopeKind: "tenant", CreatedAt: now,
	}); err != nil {
		t.Fatalf("reader binding: %v", err)
	}
	limitedSession := consolePlatformSession(t, st, limited, now)
	limitedPayload := consoleSearchDecode(t, consolePlatformServe(server, consolePlatformRequest(server, limitedSession, http.MethodGet, searchPath, nil)))
	if _, ok := consoleSearchFind(limitedPayload, "user", user.Username); !ok {
		t.Fatalf("directory reader lost user results: %+v", limitedPayload.Results)
	}
	for _, result := range limitedPayload.Results {
		if result.Kind != "user" && result.Kind != "org_unit" && result.Kind != "group" {
			t.Fatalf("operator without the page permission received %+v", result)
		}
	}

	emptyPayload := consoleSearchDecode(t, consolePlatformServe(server, consolePlatformRequest(server, adminSession, http.MethodGet, "/console/search?q=", nil)))
	if len(emptyPayload.Results) != 0 {
		t.Fatalf("empty term returned %+v", emptyPayload.Results)
	}

	anonymous := httptest.NewRecorder()
	server.Handler().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, searchPath, nil))
	if anonymous.Code != http.StatusFound {
		t.Fatalf("anonymous search status = %d, want %d", anonymous.Code, http.StatusFound)
	}
}
