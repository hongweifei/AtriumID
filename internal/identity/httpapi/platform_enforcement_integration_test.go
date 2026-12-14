//go:build integration

package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	atriumoidc "github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/ratelimit"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

func platformEnforcementServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	server := platformTestServer(t, st)
	server.cookieKey = []byte("platform-enforcement-integration-key")
	server.limiter = ratelimit.New(st)
	server.cfg.Session = config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour}
	server.cfg.RateLimit = config.RateLimitConfig{
		Window: time.Minute, IntrospectPerClient: 100, TokenPerClient: 100,
	}
	return server
}

func platformEnforcementSession(t *testing.T, st *store.Store, user *store.User, now time.Time) *store.Session {
	t.Helper()
	session := &store.Session{
		ID: uuid.New(), TenantID: user.TenantID, UserID: user.ID, ClientID: "matrix",
		AuthTime: now, AMR: []string{"pwd"}, ACR: "urn:atrium:acr:password",
		SourceIP: "192.0.2.20", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
	}
	if err := st.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("session: %v", err)
	}
	return session
}

func platformIntrospectActive(t *testing.T, server *Server, token, clientID string) bool {
	t.Helper()
	form := url.Values{"token": {token}, "client_id": {clientID}}
	request := httptest.NewRequest(http.MethodPost, "/introspect", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	server.introspect(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("introspect status = %d: %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Active bool `json:"active"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("introspect body: %v", err)
	}
	return body.Active
}

func TestPlatformIdentitySuspensionEnforcement(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "enforce-" + uuid.NewString()[:8], Name: "暂停测试",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	user := platformCreateUser(t, st, tenant.ID, "enforce-"+uuid.NewString()[:8]+"@example.test", now)
	server := platformEnforcementServer(t, st)
	identity, err := st.PlatformIdentityForUser(ctx, tenant.ID, user.ID)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	client := &store.Client{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: "enforce-" + uuid.NewString()[:8],
		Name: "Enforcement", IsPublic: true, CreatedAt: now,
		GrantTypes: []string{"authorization_code", "refresh_token"}, Scopes: []string{"openid", "offline_access"},
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatalf("client: %v", err)
	}

	session := platformEnforcementSession(t, st, user, now)
	access, _, _, err := server.issueTokens(ctx, user, client, []string{"openid"}, session.ID.String(),
		now, []string{"pwd"}, "urn:atrium:acr:password", "", policy.LevelAllowed)
	if err != nil {
		t.Fatalf("issue tokens: %v", err)
	}
	rawRefresh, err := randomToken()
	if err != nil {
		t.Fatalf("refresh token: %v", err)
	}
	refresh := &store.RefreshToken{
		TokenHash: hashToken(rawRefresh), ID: uuid.New(), FamilyID: uuid.New(), ClientID: client.ClientID,
		TenantID: tenant.ID, UserID: user.ID, SessionID: session.ID,
		Scopes: []string{"openid"}, AMR: []string{"pwd"}, AuthTime: now,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := st.CreateRefreshToken(ctx, refresh); err != nil {
		t.Fatalf("create refresh: %v", err)
	}
	if !platformIntrospectActive(t, server, access, client.ClientID) {
		t.Fatal("live access token is not active before suspension")
	}
	baseline, err := st.LatestEventSequence(ctx)
	if err != nil {
		t.Fatalf("baseline: %v", err)
	}

	statusPath := "/platform/v1/identities/" + identity.ID.String() + "/status"
	recorder := httptest.NewRecorder()
	server.platformSetIdentityStatus(recorder, platformTestRequest(http.MethodPost, statusPath,
		`{"status":"suspended"}`, map[string]string{"identityID": identity.ID.String()},
		adminPrincipal{Kind: "service", ID: "admin-token"}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("suspend status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// The suspension cut off the existing session and refresh token.
	revokedSession, err := st.SessionByID(ctx, session.ID)
	if err != nil || revokedSession.RevokedAt == nil || revokedSession.RevokeReason != "platform_identity_suspended" {
		t.Fatalf("session after suspension = %+v, %v", revokedSession, err)
	}
	revokedRefresh, err := st.RefreshTokenByHash(ctx, hashToken(rawRefresh))
	if err != nil || revokedRefresh.RevokedAt == nil || revokedRefresh.RevokedReason != "platform_identity_suspended" {
		t.Fatalf("refresh after suspension = %+v, %v", revokedRefresh, err)
	}

	// An access token issued before the suspension no longer introspects as active, even
	// though its signature and JWT lifetime are unchanged.
	if platformIntrospectActive(t, server, access, client.ClientID) {
		t.Fatal("old access token still active after suspension")
	}

	// Refresh fails: the family was revoked together with the session.
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rawRefresh}, "client_id": {client.ClientID}}
	request := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder = httptest.NewRecorder()
	server.token(recorder, request)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "invalid_grant") {
		t.Fatalf("refresh after suspension = %d: %s", recorder.Code, recorder.Body.String())
	}

	// The revoked cookie session is gone entirely.
	request = httptest.NewRequest(http.MethodGet, "/self-service", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(session.ID.String())})
	recorder = httptest.NewRecorder()
	server.sessionOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("revoked session reached the handler")
	})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// A session created while the identity is suspended is rejected with 403 by the
	// session, console and administrative surfaces until the directory is reactivated.
	liveSession := platformEnforcementSession(t, st, user, now.Add(time.Minute))
	for name, handler := range map[string]http.Handler{
		"session": server.sessionOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("suspended identity reached the session handler")
		})),
		"console": server.consoleSession(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			t.Fatal("suspended identity reached the console handler")
		})),
	} {
		request = httptest.NewRequest(http.MethodGet, "/protected", nil)
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(liveSession.ID.String())})
		recorder = httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s status = %d: %s", name, recorder.Code, recorder.Body.String())
		}
	}
	adminAccess, err := server.issuer.SignAccess(atriumoidc.AccessClaims{
		Subject: user.ID.String(), Audience: []string{"atrium"}, Expiry: now.Add(time.Minute).Unix(),
		IssuedAt: now.Unix(), JTI: uuid.NewString(), SessionID: liveSession.ID.String(),
		TenantID: tenant.ID.String(), ClientID: client.ClientID,
		Scope: "atrium.admin openid", AMR: []string{"pwd"}, ACR: "urn:atrium:acr:password",
	})
	if err != nil {
		t.Fatalf("sign admin token: %v", err)
	}
	request = httptest.NewRequest(http.MethodGet, "/admin/v1/users", nil)
	request.Header.Set("Authorization", "Bearer "+adminAccess)
	recorder = httptest.NewRecorder()
	server.adminOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("suspended identity reached the admin handler")
	})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("admin status = %d: %s", recorder.Code, recorder.Body.String())
	}

	// Audit and the domain event carry the revocation counts.
	audit, err := st.QueryAudit(ctx, store.AuditFilter{
		ActionPrefix: "platform.identity.suspended", TargetID: identity.ID.String(), Limit: 10,
	})
	if err != nil || len(audit) == 0 {
		t.Fatalf("suspension audit = %+v, %v", audit, err)
	}
	var detail struct {
		RevokedSessions      int `json:"revoked_sessions"`
		RevokedRefreshTokens int `json:"revoked_refresh_tokens"`
		RevokedAccounts      int `json:"revoked_accounts"`
	}
	if err := json.Unmarshal(audit[len(audit)-1].Detail, &detail); err != nil {
		t.Fatalf("audit detail: %v", err)
	}
	if detail.RevokedSessions != 1 || detail.RevokedRefreshTokens != 1 || detail.RevokedAccounts != 1 {
		t.Fatalf("audit revocation detail = %+v", detail)
	}
	stream, err := st.EventsAfter(ctx, baseline, 100)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	var suspendedEvent *events.PlatformIdentityStatusChanged
	for _, event := range stream {
		if event.Kind != events.KindPlatformIdentitySuspended {
			continue
		}
		var payload events.PlatformIdentityStatusChanged
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("event payload: %v", err)
		}
		suspendedEvent = &payload
	}
	if suspendedEvent == nil || suspendedEvent.RevokedSessions != 1 || suspendedEvent.RevokedRefreshTokens != 1 ||
		suspendedEvent.RevokedAccounts != 1 {
		t.Fatalf("suspended event = %+v", suspendedEvent)
	}

	// Activation restores issuance but never the revoked sessions.
	recorder = httptest.NewRecorder()
	server.platformSetIdentityStatus(recorder, platformTestRequest(http.MethodPost, statusPath,
		`{"status":"active"}`, map[string]string{"identityID": identity.ID.String()},
		adminPrincipal{Kind: "service", ID: "admin-token"}))
	if recorder.Code != http.StatusOK {
		t.Fatalf("activate status = %d: %s", recorder.Code, recorder.Body.String())
	}
	restored, err := st.SessionByID(ctx, session.ID)
	if err != nil || restored.RevokedAt == nil {
		t.Fatalf("activation restored a revoked session: %+v, %v", restored, err)
	}
	if platformIntrospectActive(t, server, access, client.ClientID) {
		t.Fatal("access token bound to the revoked session became active again")
	}
	request = httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder = httptest.NewRecorder()
	server.token(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("refresh after activation = %d: %s", recorder.Code, recorder.Body.String())
	}
	request = httptest.NewRequest(http.MethodGet, "/self-service", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: server.signedValue(session.ID.String())})
	recorder = httptest.NewRecorder()
	server.sessionOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("revoked session came back to life")
	})).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session after activation = %d: %s", recorder.Code, recorder.Body.String())
	}

	// A fresh login (new session) works again because the identity is active.
	if _, err := server.platformIdentityForToken(ctx, tenant.ID, user.ID); err != nil {
		t.Fatalf("active identity lookup: %v", err)
	}
}
