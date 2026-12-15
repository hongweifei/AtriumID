//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/scim"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/atrium-platform/atrium/internal/platform/database/dbtest"
	"github.com/atrium-platform/atrium/migrations"
)

func openSCIMStore(t *testing.T) (*store.Store, database.Config) {
	t.Helper()
	ctx := context.Background()
	cfg := dbtest.Config(t)
	st, err := store.Open(ctx, cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.For(st.Dialect())); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return st, cfg
}

func scimTestServer(st *store.Store) *Server {
	return &Server{
		st:  st,
		log: slog.New(slog.DiscardHandler),
		now: time.Now,
		cfg: &config.Config{ArchivePurgeAfter: 90 * 24 * time.Hour},
	}
}

func scimTestRouter(s *Server) http.Handler {
	r := chi.NewRouter()
	s.mountSCIM(r)
	return r
}

func scimTestTenant(t *testing.T, st *store.Store) *store.Tenant {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "scim-" + uuid.NewString()[:8], Name: "SCIM 测试租户",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	return tenant
}

func scimTestUser(t *testing.T, st *store.Store, tenant *store.Tenant, username string, status string) *store.User {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: username, Email: username + "@example.test",
		DisplayName: username, Status: status,
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user %s: %v", username, err)
	}
	return user
}

func createSCIMToken(t *testing.T, s *Server, tenantID uuid.UUID) (string, uuid.UUID) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/admin/v1/tenants/"+tenantID.String()+"/scim-tokens",
		strings.NewReader(`{"name":"provisioning"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	s.adminCreateSCIMToken(recorder, scimAdminRequest(request, tenantID))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("create token = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		ID    uuid.UUID `json:"id"`
		Token string    `json:"token"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if body.Token == "" || body.ID == uuid.Nil {
		t.Fatalf("token response = %+v", body)
	}
	return body.Token, body.ID
}

func scimAdminRequest(request *http.Request, tenantID uuid.UUID) *http.Request {
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("tenantID", tenantID.String())
	ctx := context.WithValue(request.Context(), chi.RouteCtxKey, routeContext)
	ctx = context.WithValue(ctx, principalKey{}, adminPrincipal{Kind: "service", ID: "admin-token"})
	return request.WithContext(ctx)
}

func scimRequest(t *testing.T, handler http.Handler, token, method, slug, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, "/scim/v2/tenants/"+slug+path, reader)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	request.Header.Set("Content-Type", "application/scim+json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func decodeSCIM(t *testing.T, recorder *httptest.ResponseRecorder, target any) {
	t.Helper()
	if err := json.Unmarshal(recorder.Body.Bytes(), target); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
}

func scimErrorType(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		ScimType string `json:"scimType"`
		Status   string `json:"status"`
	}
	decodeSCIM(t, recorder, &body)
	return body.ScimType
}

func TestSCIMProvisioning(t *testing.T) {
	st, cfg := openSCIMStore(t)
	server := scimTestServer(st)
	router := scimTestRouter(server)
	ctx := context.Background()

	tenantA := scimTestTenant(t, st)
	tenantB := scimTestTenant(t, st)
	bobB := scimTestUser(t, st, tenantB, "tenant-b-bob", "active")

	tokenA, tokenID := createSCIMToken(t, server, tenantA.ID)
	tokenB, _ := createSCIMToken(t, server, tenantB.ID)
	baseline, err := st.LatestEventSequence(ctx)
	if err != nil {
		t.Fatalf("event baseline: %v", err)
	}

	stored, err := st.SCIMTokenByHash(ctx, scim.HashToken(tokenA))
	if err != nil || stored.ID != tokenID || stored.TenantID != tenantA.ID {
		t.Fatalf("stored token = %+v, %v", stored, err)
	}
	if _, err := st.SCIMTokenByHash(ctx, []byte(tokenA)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("plaintext token lookup error = %v", err)
	}

	t.Run("discovery and auth", func(t *testing.T) {
		if recorder := scimRequest(t, router, "", http.MethodGet, tenantA.Slug, "/ServiceProviderConfig", ""); recorder.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous discovery = %d", recorder.Code)
		}
		if recorder := scimRequest(t, router, "wrong-token", http.MethodGet, tenantA.Slug, "/Users", ""); recorder.Code != http.StatusUnauthorized {
			t.Fatalf("bad token = %d", recorder.Code)
		}
		if recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantB.Slug, "/Users", ""); recorder.Code != http.StatusForbidden {
			t.Fatalf("cross-tenant token = %d: %s", recorder.Code, recorder.Body.String())
		}
		recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, "/ServiceProviderConfig", "")
		if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/scim+json" {
			t.Fatalf("config = %d, %q", recorder.Code, recorder.Header().Get("Content-Type"))
		}
		var configBody map[string]any
		decodeSCIM(t, recorder, &configBody)
		if configBody["patch"].(map[string]any)["supported"] != true || configBody["bulk"].(map[string]any)["supported"] != false {
			t.Fatalf("config body = %+v", configBody)
		}
		for _, endpoint := range []string{"/ResourceTypes", "/Schemas"} {
			recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, endpoint, "")
			if recorder.Code != http.StatusOK {
				t.Fatalf("%s = %d", endpoint, recorder.Code)
			}
			var list map[string]any
			decodeSCIM(t, recorder, &list)
			if list["totalResults"].(float64) < 2 {
				t.Fatalf("%s total = %v", endpoint, list["totalResults"])
			}
		}
	})

	var aliceID, bobID, carolID uuid.UUID
	t.Run("user create and filter", func(t *testing.T) {
		body := `{"schemas":["urn:ietf:params:scim:schemas:core:2.0:User"],"userName":"alice","name":{"formatted":"Alice A"},"emails":[{"value":"alice@example.test","primary":true}],"active":true}`
		recorder := scimRequest(t, router, tokenA, http.MethodPost, tenantA.Slug, "/Users", body)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("create user = %d: %s", recorder.Code, recorder.Body.String())
		}
		var user scim.User
		decodeSCIM(t, recorder, &user)
		aliceID = uuid.MustParse(user.ID)
		if user.UserName != "alice" || user.Name.Formatted != "Alice A" || !user.Active ||
			user.Meta.ResourceType != "User" || len(user.Emails) != 1 || user.Emails[0].Value != "alice@example.test" {
			t.Fatalf("user resource = %+v", user)
		}
		storedUser, err := st.UserByID(ctx, aliceID)
		if err != nil || storedUser.Status != "active" || storedUser.PasswordHash == "" {
			t.Fatalf("stored user = %+v, %v", storedUser, err)
		}

		duplicate := scimRequest(t, router, tokenA, http.MethodPost, tenantA.Slug, "/Users",
			`{"userName":"alice","emails":[{"value":"alice@example.test"}]}`)
		if duplicate.Code != http.StatusConflict || scimErrorType(t, duplicate) != "uniqueness" {
			t.Fatalf("duplicate = %d %s", duplicate.Code, duplicate.Body.String())
		}

		recorder = scimRequest(t, router, tokenA, http.MethodPost, tenantA.Slug, "/Users",
			`{"userName":"bob","emails":[{"value":"bob@example.test"}],"active":false}`)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("create inactive = %d: %s", recorder.Code, recorder.Body.String())
		}
		var bob scim.User
		decodeSCIM(t, recorder, &bob)
		bobID = uuid.MustParse(bob.ID)
		if bob.Active {
			t.Fatal("inactive creation returned active user")
		}
		storedBob, err := st.UserByID(ctx, bobID)
		if err != nil || storedBob.Status != "disabled" || storedBob.DisabledAt == nil {
			t.Fatalf("inactive stored user = %+v, %v", storedBob, err)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodPost, tenantA.Slug, "/Users",
			`{"userName":"carol","name":{"formatted":"Carol C"},"emails":[{"value":"carol@example.test"}],"active":true}`)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("create carol = %d: %s", recorder.Code, recorder.Body.String())
		}
		var carol scim.User
		decodeSCIM(t, recorder, &carol)
		carolID = uuid.MustParse(carol.ID)

		cases := []struct{ filter, want string }{
			{`userName eq "alice"`, aliceID.String()},
			{`emails.value eq "bob@example.test"`, bobID.String()},
		}
		for _, testCase := range cases {
			recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug,
				"/Users?filter="+urlQuery(testCase.filter), "")
			if recorder.Code != http.StatusOK {
				t.Fatalf("filter %s = %d: %s", testCase.filter, recorder.Code, recorder.Body.String())
			}
			var list struct {
				TotalResults int `json:"totalResults"`
				Resources    []struct {
					ID string `json:"id"`
				} `json:"Resources"`
			}
			decodeSCIM(t, recorder, &list)
			if list.TotalResults != 1 || len(list.Resources) != 1 || list.Resources[0].ID != testCase.want {
				t.Fatalf("filter %s = %+v", testCase.filter, list)
			}
		}

		recorder = scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug,
			"/Users?filter="+urlQuery(`active eq false`), "")
		var inactiveList struct {
			TotalResults int `json:"totalResults"`
		}
		decodeSCIM(t, recorder, &inactiveList)
		if recorder.Code != http.StatusOK || inactiveList.TotalResults < 1 {
			t.Fatalf("active filter = %d %+v", recorder.Code, inactiveList)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug,
			"/Users?startIndex=2&count=2", "")
		if recorder.Code != http.StatusOK {
			t.Fatalf("pagination = %d: %s", recorder.Code, recorder.Body.String())
		}
		var page struct {
			TotalResults int `json:"totalResults"`
			StartIndex   int `json:"startIndex"`
			ItemsPerPage int `json:"itemsPerPage"`
			Resources    []struct {
				ID string `json:"id"`
			} `json:"Resources"`
		}
		decodeSCIM(t, recorder, &page)
		if page.TotalResults != 3 || page.StartIndex != 2 || page.ItemsPerPage != 2 || len(page.Resources) != 2 {
			t.Fatalf("page = %+v", page)
		}

		if recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, "/Users?filter="+urlQuery(`userName ne "alice"`), ""); recorder.Code != http.StatusBadRequest || scimErrorType(t, recorder) != "invalidFilter" {
			t.Fatalf("unsupported filter = %d %s", recorder.Code, recorder.Body.String())
		}
		if recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, "/Users/"+bobB.ID.String(), ""); recorder.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant read = %d", recorder.Code)
		}
	})

	t.Run("user patch revokes sessions and refreshes profile", func(t *testing.T) {
		now := time.Now().UTC()
		session := &store.Session{
			ID: uuid.New(), TenantID: tenantA.ID, UserID: aliceID, ClientID: "scim-test",
			AuthTime: now, AMR: []string{}, ACR: "loa1", CreatedAt: now, LastSeenAt: now,
			IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
		}
		if err := st.CreateSession(ctx, session); err != nil {
			t.Fatalf("create session: %v", err)
		}
		refreshHash := []byte("refresh-" + uuid.NewString())
		if err := st.CreateRefreshToken(ctx, &store.RefreshToken{
			TokenHash: refreshHash, ID: uuid.New(), FamilyID: uuid.New(), ClientID: "scim-test",
			TenantID: tenantA.ID, UserID: aliceID, SessionID: session.ID,
			Scopes: []string{"openid"}, AMR: []string{}, AuthTime: now, CreatedAt: now,
			ExpiresAt: now.Add(time.Hour),
		}); err != nil {
			t.Fatalf("create refresh: %v", err)
		}

		if err := st.SetUserEmailVerified(ctx, aliceID, now); err != nil {
			t.Fatalf("mark alice verified: %v", err)
		}
		patch := `{"schemas":["urn:ietf:params:scim:api:messages:2.0:PatchOp"],"Operations":[` +
			`{"op":"replace","path":"active","value":false},` +
			`{"op":"replace","path":"name.formatted","value":"Alice Updated"},` +
			`{"op":"replace","path":"emails","value":[{"value":"alice.updated@example.test","primary":true}]},` +
			`{"op":"replace","path":"userName","value":"alice.updated"}]}`
		recorder := scimRequest(t, router, tokenA, http.MethodPatch, tenantA.Slug, "/Users/"+aliceID.String(), patch)
		if recorder.Code != http.StatusOK {
			t.Fatalf("patch user = %d: %s", recorder.Code, recorder.Body.String())
		}
		var user scim.User
		decodeSCIM(t, recorder, &user)
		if user.Active || user.UserName != "alice.updated" || user.Name.Formatted != "Alice Updated" || user.Emails[0].Value != "alice.updated@example.test" {
			t.Fatalf("patched user = %+v", user)
		}
		storedUser, err := st.UserByID(ctx, aliceID)
		if err != nil || storedUser.Status != "disabled" || storedUser.EmailVerifiedAt != nil {
			t.Fatalf("stored disabled = %+v, %v", storedUser, err)
		}
		aliceIdentity, err := st.PlatformIdentityForAccount(ctx, aliceID)
		if err != nil || aliceIdentity.PrimaryEmail != "alice@example.test" {
			t.Fatalf("canonical email after SCIM change = %+v, %v", aliceIdentity, err)
		}
		sessionAfter, err := st.SessionByID(ctx, session.ID)
		if err != nil || sessionAfter.RevokedAt == nil || sessionAfter.RevokeReason != "scim_disabled" {
			t.Fatalf("session after disable = %+v, %v", sessionAfter, err)
		}
		refreshAfter, err := st.RefreshTokenByHash(ctx, refreshHash)
		if err != nil || refreshAfter.RevokedAt == nil {
			t.Fatalf("refresh after disable = %+v, %v", refreshAfter, err)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodPatch, tenantA.Slug, "/Users/"+aliceID.String(),
			`{"Operations":[{"op":"replace","path":"active","value":true}]}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("reactivate = %d: %s", recorder.Code, recorder.Body.String())
		}
		storedUser, _ = st.UserByID(ctx, aliceID)
		if storedUser.Status != "active" || storedUser.DisabledAt != nil {
			t.Fatalf("reactivated user = %+v", storedUser)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodPut, tenantA.Slug, "/Users/"+aliceID.String(),
			`{"userName":"alice.put","name":{"formatted":"Alice Put"},"emails":[{"value":"alice.put@example.test"}],"active":true}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("put user = %d: %s", recorder.Code, recorder.Body.String())
		}
		decodeSCIM(t, recorder, &user)
		if user.UserName != "alice.put" || user.Name.Formatted != "Alice Put" {
			t.Fatalf("put user = %+v", user)
		}

		if recorder := scimRequest(t, router, tokenA, http.MethodPatch, tenantA.Slug, "/Users/"+aliceID.String(),
			`{"Operations":[{"op":"replace","path":"password","value":"x"}]}`); recorder.Code != http.StatusBadRequest {
			t.Fatalf("unsupported patch = %d", recorder.Code)
		}
	})

	t.Run("groups", func(t *testing.T) {
		body := `{"displayName":"Engineering","members":[{"value":"` + bobID.String() + `"}]}`
		recorder := scimRequest(t, router, tokenA, http.MethodPost, tenantA.Slug, "/Groups", body)
		if recorder.Code != http.StatusCreated {
			t.Fatalf("create group = %d: %s", recorder.Code, recorder.Body.String())
		}
		var group scim.Group
		decodeSCIM(t, recorder, &group)
		groupID := uuid.MustParse(group.ID)
		if group.DisplayName != "Engineering" || len(group.Members) != 1 || group.Members[0].Value != bobID.String() || group.Meta.ResourceType != "Group" {
			t.Fatalf("group = %+v", group)
		}

		patch := `{"Operations":[` +
			`{"op":"replace","path":"displayName","value":"Engineering 2"},` +
			`{"op":"add","path":"members","value":[{"value":"` + carolID.String() + `"}]},` +
			`{"op":"remove","path":"members[value eq \"` + bobID.String() + `\"]"}]}`
		recorder = scimRequest(t, router, tokenA, http.MethodPatch, tenantA.Slug, "/Groups/"+groupID.String(), patch)
		if recorder.Code != http.StatusOK {
			t.Fatalf("patch group = %d: %s", recorder.Code, recorder.Body.String())
		}
		decodeSCIM(t, recorder, &group)
		if group.DisplayName != "Engineering 2" || len(group.Members) != 1 || group.Members[0].Value != carolID.String() {
			t.Fatalf("patched group = %+v", group)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodPut, tenantA.Slug, "/Groups/"+groupID.String(),
			`{"displayName":"Engineering Final","members":[{"value":"`+bobID.String()+`"}]}`)
		if recorder.Code != http.StatusOK {
			t.Fatalf("put group = %d: %s", recorder.Code, recorder.Body.String())
		}
		decodeSCIM(t, recorder, &group)
		if group.DisplayName != "Engineering Final" || len(group.Members) != 1 || group.Members[0].Value != bobID.String() {
			t.Fatalf("put group = %+v", group)
		}

		recorder = scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug,
			"/Groups?filter="+urlQuery(`displayName eq "Engineering Final"`), "")
		var list struct {
			TotalResults int `json:"totalResults"`
			Resources    []struct {
				ID string `json:"id"`
			} `json:"Resources"`
		}
		decodeSCIM(t, recorder, &list)
		if recorder.Code != http.StatusOK || list.TotalResults != 1 || list.Resources[0].ID != groupID.String() {
			t.Fatalf("group filter = %d %+v", recorder.Code, list)
		}

		otherGroup := scimTestGroup(t, st, tenantB, "Tenant B Group")
		if recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, "/Groups/"+otherGroup.ID.String(), ""); recorder.Code != http.StatusNotFound {
			t.Fatalf("cross-tenant group = %d", recorder.Code)
		}

		if recorder := scimRequest(t, router, tokenA, http.MethodDelete, tenantA.Slug, "/Groups/"+groupID.String(), ""); recorder.Code != http.StatusNoContent {
			t.Fatalf("delete group = %d: %s", recorder.Code, recorder.Body.String())
		}
		if _, err := st.GroupByID(ctx, tenantA.ID, groupID); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("group still exists: %v", err)
		}
	})

	t.Run("delete archives user", func(t *testing.T) {
		recorder := scimRequest(t, router, tokenA, http.MethodDelete, tenantA.Slug, "/Users/"+aliceID.String(), "")
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("delete user = %d: %s", recorder.Code, recorder.Body.String())
		}
		storedUser, err := st.UserByID(ctx, aliceID)
		if err != nil || storedUser.Status != "archived" || storedUser.ArchivedAt == nil || storedUser.PasswordHash == "" {
			t.Fatalf("archived user = %+v, %v", storedUser, err)
		}
		if recorder := scimRequest(t, router, tokenA, http.MethodDelete, tenantA.Slug, "/Users/"+aliceID.String(), ""); recorder.Code != http.StatusNoContent {
			t.Fatalf("idempotent delete = %d", recorder.Code)
		}
	})

	t.Run("audit trail", func(t *testing.T) {
		entries, err := st.QueryAudit(ctx, store.AuditFilter{TenantID: &tenantA.ID, ActionPrefix: "scim.", Limit: 200})
		if err != nil {
			t.Fatalf("query audit: %v", err)
		}
		actions := map[string]bool{}
		for _, entry := range entries {
			actions[entry.Action] = true
			if strings.HasPrefix(entry.Action, "scim.user.") && entry.ActorID != "scim:"+tokenID.String() {
				t.Fatalf("user audit actor = %q", entry.ActorID)
			}
			if strings.Contains(string(entry.Detail), tokenA) {
				t.Fatalf("audit detail leaked token: %s", entry.Detail)
			}
		}
		for _, want := range []string{
			"scim.user.created", "scim.user.updated", "scim.user.deleted",
			"scim.group.created", "scim.group.updated", "scim.group.deleted", "scim.token.created",
		} {
			if !actions[want] {
				t.Fatalf("missing audit action %s in %v", want, actions)
			}
		}

		stream, err := st.EventsAfter(ctx, baseline, 500)
		if err != nil {
			t.Fatalf("scim events: %v", err)
		}
		kinds := map[string]bool{}
		for _, event := range stream {
			if event.TenantID != nil && *event.TenantID == tenantA.ID {
				kinds[event.Kind] = true
			}
		}
		for _, want := range []string{
			events.KindUserCreated, events.KindUserProfileUpdated, events.KindUserDisabled,
			events.KindUserArchived, events.KindGroupMemberChanged,
		} {
			if !kinds[want] {
				t.Fatalf("missing SCIM domain event %s in %v", want, kinds)
			}
		}
	})

	t.Run("token revocation and inactive tenant", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/admin/v1/tenants/"+tenantA.ID.String()+"/scim-tokens", nil)
		recorder := httptest.NewRecorder()
		server.adminListSCIMTokens(recorder, scimAdminRequest(request, tenantA.ID))
		if recorder.Code != http.StatusOK {
			t.Fatalf("list tokens = %d: %s", recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), `"token":`) || strings.Contains(recorder.Body.String(), tokenA) {
			t.Fatalf("token list leaked secret: %s", recorder.Body.String())
		}

		request = httptest.NewRequest(http.MethodDelete, "/admin/v1/tenants/"+tenantA.ID.String()+"/scim-tokens/"+tokenID.String(), nil)
		recorder = httptest.NewRecorder()
		routeContext := chi.NewRouteContext()
		routeContext.URLParams.Add("tenantID", tenantA.ID.String())
		routeContext.URLParams.Add("tokenID", tokenID.String())
		adminCtx := context.WithValue(request.Context(), chi.RouteCtxKey, routeContext)
		adminCtx = context.WithValue(adminCtx, principalKey{}, adminPrincipal{Kind: "service", ID: "admin-token"})
		server.adminRevokeSCIMToken(recorder, request.WithContext(adminCtx))
		if recorder.Code != http.StatusOK {
			t.Fatalf("revoke token = %d: %s", recorder.Code, recorder.Body.String())
		}
		if recorder := scimRequest(t, router, tokenA, http.MethodGet, tenantA.Slug, "/Users", ""); recorder.Code != http.StatusUnauthorized {
			t.Fatalf("revoked token = %d", recorder.Code)
		}

		db, err := database.Open(ctx, cfg)
		if err != nil {
			t.Fatalf("connect for tenant status: %v", err)
		}
		defer db.Close()
		if _, err := db.Exec(ctx, `UPDATE app_tenant SET status = 'suspended' WHERE id = $1`, tenantB.ID); err != nil {
			t.Fatalf("suspend tenant: %v", err)
		}
		if recorder := scimRequest(t, router, tokenB, http.MethodGet, tenantB.Slug, "/Users", ""); recorder.Code != http.StatusForbidden {
			t.Fatalf("suspended tenant = %d: %s", recorder.Code, recorder.Body.String())
		}
	})
}

func scimTestGroup(t *testing.T, st *store.Store, tenant *store.Tenant, name string) *store.Group {
	t.Helper()
	group := &store.Group{ID: uuid.New(), TenantID: tenant.ID, Key: scimGroupKey(name) + "-" + uuid.NewString()[:6],
		Name: name, CreatedAt: time.Now().UTC()}
	if err := st.CreateGroup(context.Background(), group); err != nil {
		t.Fatalf("create group: %v", err)
	}
	return group
}

func urlQuery(value string) string {
	return url.QueryEscape(value)
}
