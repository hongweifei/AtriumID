//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

func platformTestServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	return &Server{
		st: st, issuer: claimsTestIssuer(t), log: slog.New(slog.DiscardHandler), now: time.Now,
		cfg: &config.Config{Token: config.TokenConfig{AccessTTL: time.Minute, IDTTL: time.Minute}},
	}
}

func platformTestRequest(method, target, body string, params map[string]string, principal adminPrincipal) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	ctx := context.WithValue(request.Context(), principalKey{}, principal)
	rctx := chi.NewRouteContext()
	for key, value := range params {
		rctx.URLParams.Add(key, value)
	}
	ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
	return request.WithContext(ctx)
}

func platformUserPrincipal(user *store.User) adminPrincipal {
	return adminPrincipal{Kind: "user", ID: user.ID.String(), TenantID: &user.TenantID}
}

func platformCreateUser(t *testing.T, st *store.Store, tenantID uuid.UUID, email string, now time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "platform-http-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Platform HTTP", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	return user
}

func platformBindRole(t *testing.T, st *store.Store, tenantID uuid.UUID, userID uuid.UUID, key string, now time.Time) {
	t.Helper()
	role, err := st.RoleByKey(context.Background(), tenantID, key)
	if err != nil {
		t.Fatalf("role %s: %v", key, err)
	}
	if err := st.CreateBinding(context.Background(), &store.Binding{
		ID: uuid.New(), TenantID: tenantID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: userID, ScopeKind: "tenant", CreatedAt: now,
	}); err != nil {
		t.Fatalf("binding %s: %v", key, err)
	}
}

func TestPlatformIdentityAPIAuthorizationAndAudit(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{ID: uuid.New(), Slug: "platform-api-" + uuid.NewString()[:8], Name: "平台 API", Status: "active", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	server := platformTestServer(t, st)
	suffix := uuid.NewString()[:8]
	query := "page-" + suffix
	platformAdmin := platformCreateUser(t, st, tenant.ID, "platform-admin-"+suffix+"@example.test", now)
	tenantAdmin := platformCreateUser(t, st, tenant.ID, "tenant-admin-"+suffix+"@example.test", now)
	first := platformCreateUser(t, st, tenant.ID, "page-"+suffix+"-a@example.test", now)
	second := platformCreateUser(t, st, tenant.ID, "page-"+suffix+"-b@example.test", now)
	third := platformCreateUser(t, st, tenant.ID, "page-"+suffix+"-c@example.test", now)
	platformBindRole(t, st, tenant.ID, platformAdmin.ID, "platform.admin", now)
	platformBindRole(t, st, tenant.ID, tenantAdmin.ID, "tenant.admin", now)

	// Read isolation: a tenant administrator never enumerates the platform graph.
	recorder := httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?query="+query, "", nil, platformUserPrincipal(tenantAdmin)))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("tenant administrator list status = %d: %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?query="+query, "", nil, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("platform administrator list status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var listBody struct {
		Identities []store.PlatformIdentity `json:"identities"`
		NextCursor *string                  `json:"next_cursor"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("list body: %v", err)
	}
	if len(listBody.Identities) != 3 || listBody.NextCursor != nil {
		t.Fatalf("list = %+v", listBody)
	}

	// The service credential is the deployment platform administrator.
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?query="+query, "", nil, adminPrincipal{Kind: "service", ID: "admin-token"}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("service list status = %d", recorder.Code)
	}

	// Cursor pagination is ordered by identity ID and carries no tenant.
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?query="+query+"&limit=2", "", nil, platformUserPrincipal(platformAdmin)))
	if err := json.Unmarshal(recorder.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("page body: %v", err)
	}
	if len(listBody.Identities) != 2 || listBody.NextCursor == nil || *listBody.NextCursor == "" {
		t.Fatalf("page 1 = %+v", listBody)
	}
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?query="+query+"&limit=2&cursor="+*listBody.NextCursor, "", nil, platformUserPrincipal(platformAdmin)))
	if err := json.Unmarshal(recorder.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("page 2 body: %v", err)
	}
	if len(listBody.Identities) != 1 || listBody.NextCursor != nil {
		t.Fatalf("page 2 = %+v", listBody)
	}
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?limit=101", "", nil, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("oversized limit status = %d", recorder.Code)
	}
	recorder = httptest.NewRecorder()
	server.platformListIdentities(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities?cursor=not-a-cursor", "", nil, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"invalid_cursor"`) {
		t.Fatalf("invalid cursor status = %d: %s", recorder.Code, recorder.Body.String())
	}

	identity, err := st.PlatformIdentityForUser(ctx, tenant.ID, first.ID)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	manual := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "manual-" + suffix,
		Email: "archived-" + suffix + "@invalid", DisplayName: "Manual", Status: "active",
		PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA", PasswordUpdatedAt: now,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, manual); err != nil {
		t.Fatalf("manual user: %v", err)
	}
	baseline, err := st.LatestEventSequence(ctx)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}
	linkPath := "/platform/v1/identities/" + identity.ID.String() + "/memberships"
	linkBody := `{"tenant_id":"` + tenant.ID.String() + `","user_id":"` + manual.ID.String() + `"}`
	recorder = httptest.NewRecorder()
	server.platformLinkMembership(recorder, platformTestRequest(http.MethodPost, linkPath, linkBody, map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("link status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var created store.PlatformIdentityMember
	if err := json.Unmarshal(recorder.Body.Bytes(), &created); err != nil {
		t.Fatalf("link body: %v", err)
	}
	if created.TenantSlug != tenant.Slug || created.TenantName != tenant.Name ||
		created.Username != manual.Username || created.Email != manual.Email ||
		created.UserStatus != manual.Status || created.LinkSource == "" ||
		created.TenantID != tenant.ID || created.UserID != manual.ID {
		t.Fatalf("created membership = %+v", created)
	}
	if location := recorder.Header().Get("Location"); location == "" {
		t.Fatal("created membership omitted Location")
	}
	recorder = httptest.NewRecorder()
	server.platformLinkMembership(recorder, platformTestRequest(http.MethodPost, linkPath, linkBody, map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("idempotent link status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var existing store.PlatformIdentityMember
	if err := json.Unmarshal(recorder.Body.Bytes(), &existing); err != nil {
		t.Fatalf("idempotent link body: %v", err)
	}
	if existing.UserID != manual.ID || existing.LinkedAt.IsZero() {
		t.Fatalf("idempotent link body = %+v", existing)
	}
	other, err := st.PlatformIdentityForUser(ctx, tenant.ID, second.ID)
	if err != nil {
		t.Fatalf("other identity: %v", err)
	}
	recorder = httptest.NewRecorder()
	server.platformLinkMembership(recorder, platformTestRequest(http.MethodPost, linkPath, linkBody, map[string]string{"identityID": other.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("conflicting link status = %d: %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	server.platformGetIdentity(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities/"+identity.ID.String(), "", map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	var detail struct {
		store.PlatformIdentity
		Memberships []store.PlatformIdentityMember `json:"memberships"`
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("detail status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatalf("detail body: %v", err)
	}
	if detail.ID != identity.ID || len(detail.Memberships) != 2 || detail.Memberships[0].TenantSlug == "" ||
		detail.Memberships[0].Username == "" || detail.Memberships[0].UserStatus == "" {
		t.Fatalf("detail = %+v", detail)
	}
	recorder = httptest.NewRecorder()
	server.platformListMemberships(recorder, platformTestRequest(http.MethodGet, "/platform/v1/identities/"+identity.ID.String()+"/memberships", "", map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	var membershipsBody struct {
		Memberships []store.PlatformIdentityMember `json:"memberships"`
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("memberships status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &membershipsBody); err != nil {
		t.Fatalf("memberships body: %v", err)
	}
	if len(membershipsBody.Memberships) != 2 || membershipsBody.Memberships[0].Email == "" ||
		membershipsBody.Memberships[0].TenantName == "" {
		t.Fatalf("memberships = %+v", membershipsBody)
	}

	// Suspend blocks new token issuance and userinfo while leaving tenant accounts intact.
	statusPath := "/platform/v1/identities/" + identity.ID.String() + "/status"
	recorder = httptest.NewRecorder()
	server.platformSetIdentityStatus(recorder, platformTestRequest(http.MethodPost, statusPath, `{"status":"suspended"}`, map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("suspend status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var suspended store.PlatformIdentity
	if err := json.Unmarshal(recorder.Body.Bytes(), &suspended); err != nil {
		t.Fatalf("suspend body: %v", err)
	}
	if suspended.ID != identity.ID || suspended.Status != "suspended" || suspended.PrimaryEmail != identity.PrimaryEmail {
		t.Fatalf("suspend identity = %+v", suspended)
	}
	if _, err := server.platformIdentityForToken(ctx, tenant.ID, first.ID); !errors.Is(err, errPlatformIdentityInactive) {
		t.Fatalf("suspended token lookup = %v", err)
	}
	if account, err := st.UserByID(ctx, first.ID); err != nil || account.Status != "active" {
		t.Fatalf("suspension disabled the tenant account: %+v, %v", account, err)
	}
	recorder = httptest.NewRecorder()
	server.platformSetIdentityStatus(recorder, platformTestRequest(http.MethodPost, statusPath, `{"status":"active"}`, map[string]string{"identityID": identity.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("activate status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &suspended); err != nil || suspended.Status != "active" {
		t.Fatalf("activate identity = %+v, %v", suspended, err)
	}

	// The downstream directory claim comes from the store link, not a request field.
	client := &store.Client{ClientID: "matrix"}
	access, idToken, _, err := server.issueTokens(ctx, third, client, []string{"openid"}, "", now, []string{"pwd", "otp"}, "urn:atrium:acr:mfa", "", "required")
	if err != nil {
		t.Fatalf("issue tokens: %v", err)
	}
	accessClaims, err := server.issuer.VerifyAccess(access)
	if err != nil {
		t.Fatalf("verify access: %v", err)
	}
	thirdIdentity, err := st.PlatformIdentityForUser(ctx, tenant.ID, third.ID)
	if err != nil {
		t.Fatalf("third identity: %v", err)
	}
	if accessClaims.PlatformID != thirdIdentity.ID.String() {
		t.Fatalf("access platform_id = %q, want %q", accessClaims.PlatformID, thirdIdentity.ID)
	}
	idClaims, err := server.issuer.VerifyID(idToken, client.ClientID)
	if err != nil {
		t.Fatalf("verify id token: %v", err)
	}
	if idClaims.PlatformID != thirdIdentity.ID.String() || idClaims.Subject != third.ID.String() {
		t.Fatalf("id claims = %+v", idClaims)
	}
	recorder = httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/userinfo", nil)
	request.Header.Set("Authorization", "Bearer "+access)
	server.userinfo(recorder, request)
	var userinfo map[string]json.RawMessage
	if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &userinfo) != nil {
		t.Fatalf("userinfo status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if got := string(userinfo["platform_id"]); got != `"`+thirdIdentity.ID.String()+`"` {
		t.Fatalf("userinfo platform_id = %s", got)
	}

	// Merge source into target: memberships move, source becomes merged and audit/events fire.
	mergeBody := `{"source_id":"` + identity.ID.String() + `","target_id":"` + other.ID.String() + `"}`
	recorder = httptest.NewRecorder()
	server.platformMergeIdentities(recorder, platformTestRequest(http.MethodPost, "/platform/v1/identities/merge", mergeBody, nil, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("merge status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var mergedTarget store.PlatformIdentity
	if err := json.Unmarshal(recorder.Body.Bytes(), &mergedTarget); err != nil {
		t.Fatalf("merge body: %v", err)
	}
	if mergedTarget.ID != other.ID || mergedTarget.Status != "active" || mergedTarget.MergedInto != nil {
		t.Fatalf("merge target = %+v", mergedTarget)
	}
	merged, err := st.PlatformIdentityByID(ctx, identity.ID)
	if err != nil || merged.Status != "merged" || merged.MergedInto == nil || *merged.MergedInto != other.ID {
		t.Fatalf("merged source = %+v, %v", merged, err)
	}
	recorder = httptest.NewRecorder()
	server.platformMergeIdentities(recorder, platformTestRequest(http.MethodPost, "/platform/v1/identities/merge", mergeBody, nil, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("replayed merge status = %d: %s", recorder.Code, recorder.Body.String())
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &mergedTarget); err != nil || mergedTarget.ID != other.ID {
		t.Fatalf("replayed merge target = %+v, %v", mergedTarget, err)
	}
	unlinkPath := "/platform/v1/identities/" + other.ID.String() + "/memberships/" + tenant.ID.String() + "/" + manual.ID.String()
	recorder = httptest.NewRecorder()
	server.platformUnlinkMembership(recorder, platformTestRequest(http.MethodDelete, unlinkPath, "", map[string]string{"identityID": other.ID.String(), "tenantID": tenant.ID.String(), "userID": manual.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("unlink status = %d: %s", recorder.Code, recorder.Body.String())
	}
	recorder = httptest.NewRecorder()
	server.platformUnlinkMembership(recorder, platformTestRequest(http.MethodDelete, unlinkPath, "", map[string]string{"identityID": other.ID.String(), "tenantID": tenant.ID.String(), "userID": manual.ID.String()}, platformUserPrincipal(platformAdmin)))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("missing unlink status = %d: %s", recorder.Code, recorder.Body.String())
	}

	stream, err := st.EventsAfter(ctx, baseline, 200)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	wantKinds := map[string]bool{
		events.KindPlatformIdentityLinked: false, events.KindPlatformIdentitySuspended: false,
		events.KindPlatformIdentityActivated: false, events.KindPlatformIdentityMerged: false,
		events.KindPlatformIdentityUnlinked: false,
	}
	for _, event := range stream {
		if event.TenantID != nil && strings.HasPrefix(event.Kind, "platform.identity.") {
			t.Fatalf("platform event %s carried tenant %s", event.Kind, event.TenantID)
		}
		if _, ok := wantKinds[event.Kind]; ok {
			wantKinds[event.Kind] = true
		}
	}
	for kind, found := range wantKinds {
		if !found {
			t.Fatalf("event %s was not published", kind)
		}
	}
	audit, err := st.QueryAudit(ctx, store.AuditFilter{ActionPrefix: "platform.identity.", Limit: 200})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	actions := map[string]bool{}
	for _, entry := range audit {
		actions[entry.Action] = true
		if entry.TenantID != nil {
			t.Fatalf("platform audit %s carried tenant %s", entry.Action, entry.TenantID)
		}
		if entry.ActorID == "" || entry.SourceIP == "" || entry.Outcome != "success" {
			t.Fatalf("audit entry incomplete: %+v", entry)
		}
	}
	for _, action := range []string{
		"platform.identity.member.linked", "platform.identity.member.unlinked",
		"platform.identity.suspended", "platform.identity.activated", "platform.identity.merged",
	} {
		if !actions[action] {
			t.Fatalf("audit action %s missing: %v", action, actions)
		}
	}
}
