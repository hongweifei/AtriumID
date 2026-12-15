//go:build integration

package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/database/dbtest"
)

func credentialTestServer(t *testing.T) (*Server, *store.Store, time.Time) {
	t.Helper()
	ctx := context.Background()
	dbCfg := dbtest.Config(t)
	st, err := store.Open(ctx, dbCfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.EnsureSchema(ctx); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	cfg := matrixNewServerConfig(t)
	cfg.Token = config.TokenConfig{
		AccessTTL: time.Minute, IDTTL: time.Minute, RefreshTTL: time.Hour,
		AuthorizationTTL: time.Minute, AuthRequestTTL: time.Hour,
		AuthorizationClaims: config.AuthorizationClaimsAlways,
	}
	cfg.Password = config.PasswordConfig{MinLength: 8, MaxLength: 200, ReuseDepth: 3, MinClasses: 1}
	cfg.Session = config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour}
	cfg.RateLimit = config.RateLimitConfig{Window: time.Minute, LoginPerIP: 1000, LoginPerUser: 1000}
	cfg.LoginFailureThreshold = 3
	cfg.LoginLockDuration = time.Minute
	server, err := New(cfg, slog.New(slog.DiscardHandler), st)
	if err != nil {
		t.Fatalf("server: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	server.now = func() time.Time { return now }
	return server, st, now
}

type credentialScenario struct {
	tenantA, tenantB *store.Tenant
	owner, alias     *store.User
	identity         *store.PlatformIdentity
	client           *store.Client
}

func newCredentialScenario(t *testing.T, st *store.Store, now time.Time, ownerPassword, aliasPassword string) credentialScenario {
	t.Helper()
	ctx := context.Background()
	scenario := credentialScenario{}
	for _, target := range []**store.Tenant{&scenario.tenantA, &scenario.tenantB} {
		tenant := &store.Tenant{
			ID: uuid.New(), Slug: "credential-" + uuid.NewString()[:8], Name: "凭据测试",
			Status: "active", CreatedAt: now, UpdatedAt: now,
		}
		if err := st.CreateTenant(ctx, tenant); err != nil {
			t.Fatalf("tenant: %v", err)
		}
		*target = tenant
	}
	email := "credential-login-" + uuid.NewString()[:8] + "@example.test"
	ownerHash, err := auth.HashPassword(ownerPassword)
	if err != nil {
		t.Fatalf("hash owner password: %v", err)
	}
	aliasHash, err := auth.HashPassword(aliasPassword)
	if err != nil {
		t.Fatalf("hash alias password: %v", err)
	}
	scenario.owner = &store.User{
		ID: uuid.New(), TenantID: scenario.tenantA.ID, Username: "owner-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Owner", Status: "active",
		PasswordHash: ownerHash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, scenario.owner); err != nil {
		t.Fatalf("create owner: %v", err)
	}
	scenario.alias = &store.User{
		ID: uuid.New(), TenantID: scenario.tenantB.ID, Username: "alias-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Alias", Status: "active",
		PasswordHash: aliasHash, PasswordUpdatedAt: now, CreatedAt: now.Add(time.Second), UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, scenario.alias); err != nil {
		t.Fatalf("create alias: %v", err)
	}
	scenario.identity, err = st.PlatformIdentityForUser(ctx, scenario.tenantA.ID, scenario.owner.ID)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	owner, err := st.PlatformCredentialUser(ctx, scenario.identity.ID)
	if err != nil || owner.ID != scenario.owner.ID {
		t.Fatalf("credential owner = %+v, %v", owner, err)
	}
	scenario.client = &store.Client{
		ID: uuid.New(), TenantID: scenario.tenantB.ID, ClientID: "credential-" + uuid.NewString()[:8],
		Name: "Credential", IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, scenario.client); err != nil {
		t.Fatalf("client: %v", err)
	}
	return scenario
}

func credentialAuthRequest(t *testing.T, st *store.Store, scenario credentialScenario, now time.Time) *store.AuthRequest {
	t.Helper()
	request := &store.AuthRequest{
		ID: uuid.New(), TenantID: scenario.tenantB.ID, ClientID: scenario.client.ClientID,
		RedirectURI: "https://client.example/cb", Scopes: []string{"openid"},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := st.CreateAuthRequest(context.Background(), request); err != nil {
		t.Fatalf("auth request: %v", err)
	}
	return request
}

func credentialSubmitLogin(t *testing.T, server *Server, request *store.AuthRequest, username, password, code string) *httptest.ResponseRecorder {
	t.Helper()
	csrfRecorder := httptest.NewRecorder()
	csrf := server.setLoginCSRF(csrfRecorder, request.ID.String())
	form := url.Values{
		"rid": {request.ID.String()}, "csrf": {csrf},
		"username": {username}, "password": {password},
	}
	if code != "" {
		form.Set("otp", code)
	}
	httpRequest := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	httpRequest.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range csrfRecorder.Result().Cookies() {
		httpRequest.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	server.loginSubmit(recorder, httpRequest)
	return recorder
}

func credentialLoopbackSessions(t *testing.T, st *store.Store, user *store.User) []store.Session {
	t.Helper()
	sessions, err := st.ListSessions(context.Background(), user.TenantID, user.ID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	return sessions
}

func TestLinkedAccountLoginUsesCredentialOwner(t *testing.T) {
	server, st, now := credentialTestServer(t)
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")

	// The alias account's own hash is deliberately different and must not authenticate.
	response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Owner-Password-42", "")
	if response.Code != http.StatusFound {
		t.Fatalf("linked login status = %d: %s", response.Code, response.Body.String())
	}
	sessions := credentialLoopbackSessions(t, st, scenario.alias)
	if len(sessions) != 1 || sessions[0].TenantID != scenario.tenantB.ID {
		t.Fatalf("session did not belong to the target tenant: %+v", sessions)
	}
	audit, err := st.QueryAudit(context.Background(), store.AuditFilter{
		TenantID: &scenario.tenantB.ID, ActionPrefix: "auth.login.success", Limit: 1,
	})
	if err != nil || len(audit) != 1 {
		t.Fatalf("login audit = %+v, %v", audit, err)
	}
	if audit[0].ActorID != scenario.alias.ID.String() || !strings.Contains(string(audit[0].Detail), scenario.owner.ID.String()) {
		t.Fatalf("audit actor/detail = %+v", audit[0])
	}

	response = credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Alias-Password-99", "")
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("alias-only password status = %d: %s", response.Code, response.Body.String())
	}
}

func TestLinkedAccountMFAChallengeUsesOwnerFactor(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")
	if err := st.SetMFAPolicy(ctx, scenario.tenantB.ID, policy.ScopeTenant, nil, policy.RequirementRequired, nil, nil, now); err != nil {
		t.Fatalf("mfa policy: %v", err)
	}
	secret, _, err := server.totp.NewSecret(scenario.owner.Email)
	if err != nil {
		t.Fatalf("totp secret: %v", err)
	}
	sealed, err := server.fields.Seal([]byte(secret), []byte(scenario.owner.ID.String()))
	if err != nil {
		t.Fatalf("seal totp: %v", err)
	}
	if err := st.UpsertTOTP(ctx, scenario.owner.ID, sealed, now); err != nil {
		t.Fatalf("upsert totp: %v", err)
	}
	if err := st.ConfirmTOTP(ctx, scenario.owner.ID, now); err != nil {
		t.Fatalf("confirm totp: %v", err)
	}
	request := credentialAuthRequest(t, st, scenario, now)
	response := credentialSubmitLogin(t, server, request, scenario.alias.Username, "Owner-Password-42", "")
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "动态验证码") {
		t.Fatalf("mfa challenge status = %d: %s", response.Code, response.Body.String())
	}
	code, err := totp.GenerateCodeCustom(secret, now, totp.ValidateOpts{
		Period: auth.TOTPPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("generate totp: %v", err)
	}
	response = credentialSubmitLogin(t, server, request, scenario.alias.Username, "Owner-Password-42", code)
	if response.Code != http.StatusFound {
		t.Fatalf("mfa login status = %d: %s", response.Code, response.Body.String())
	}
	sessions := credentialLoopbackSessions(t, st, scenario.alias)
	if len(sessions) != 1 || !strings.Contains(strings.Join(sessions[0].AMR, ","), "mfa") {
		t.Fatalf("mfa session = %+v", sessions)
	}
}

func TestLockoutAppliesToCredentialOwner(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")
	for attempt := 0; attempt < 3; attempt++ {
		response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "wrong-password", "")
		if attempt == 2 && response.Code != http.StatusLocked {
			t.Fatalf("lock status = %d: %s", response.Code, response.Body.String())
		}
	}
	owner, err := st.UserByID(ctx, scenario.owner.ID)
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	if owner.LockedUntil == nil || owner.FailedAttempts < 3 {
		t.Fatalf("lockout not recorded on owner: %+v", owner)
	}
	response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Owner-Password-42", "")
	if response.Code != http.StatusLocked {
		t.Fatalf("owner lock did not block linked alias: %d: %s", response.Code, response.Body.String())
	}
}

func credentialCreateSession(t *testing.T, st *store.Store, user *store.User, now time.Time) *store.Session {
	t.Helper()
	session := &store.Session{
		ID: uuid.New(), TenantID: user.TenantID, UserID: user.ID, ClientID: "console",
		AuthTime: now, AMR: []string{"pwd"}, ACR: acrPassword,
		SourceIP: "192.0.2.40", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
	}
	if err := st.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return session
}

func TestSelfServicePasswordChangeRevokesLinkedSessions(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")
	current := credentialCreateSession(t, st, scenario.owner, now)
	otherOwner := credentialCreateSession(t, st, scenario.owner, now)
	otherAlias := credentialCreateSession(t, st, scenario.alias, now)

	cookieRecorder := httptest.NewRecorder()
	server.setSessionCookie(cookieRecorder, current, time.Hour)
	submit := func(values url.Values) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/self-service/password", strings.NewReader(values.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range cookieRecorder.Result().Cookies() {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		server.selfServicePassword(recorder, request)
		return recorder
	}
	mismatched := submit(url.Values{
		"current_password": {"Owner-Password-42"}, "new_password": {"Shared-Password-77"},
		"confirm_password": {"Shared-Password-78"},
	})
	if mismatched.Code != http.StatusBadRequest || !strings.Contains(mismatched.Body.String(), "password_mismatch") {
		t.Fatalf("mismatched confirmation status = %d: %s", mismatched.Code, mismatched.Body.String())
	}
	form := url.Values{"current_password": {"Owner-Password-42"}, "new_password": {"Shared-Password-77"}, "confirm_password": {"Shared-Password-77"}}
	recorder := submit(form)
	if recorder.Code != http.StatusOK {
		t.Fatalf("password change status = %d: %s", recorder.Code, recorder.Body.String())
	}

	owner, err := st.UserByID(ctx, scenario.owner.ID)
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	if matches, err := auth.VerifyPassword(owner.PasswordHash, "Shared-Password-77"); err != nil || !matches {
		t.Fatalf("credential owner password was not updated: %v", err)
	}
	for name, session := range map[string]*store.Session{"owner": otherOwner, "alias": otherAlias} {
		stored, err := st.SessionByID(ctx, session.ID)
		if err != nil || stored.RevokedAt == nil {
			t.Fatalf("%s linked session not revoked: %+v, %v", name, stored, err)
		}
	}
	if stored, err := st.SessionByID(ctx, current.ID); err != nil || stored.RevokedAt != nil {
		t.Fatalf("current session was revoked: %+v, %v", stored, err)
	}

	response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Shared-Password-77", "")
	if response.Code != http.StatusFound {
		t.Fatalf("login with new shared password = %d: %s", response.Code, response.Body.String())
	}
}

func TestPasswordResetUpdatesCredentialOwnerAndCutsLinkedSessions(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")
	ownerSession := credentialCreateSession(t, st, scenario.owner, now)
	aliasSession := credentialCreateSession(t, st, scenario.alias, now)
	rawToken := "reset-" + uuid.NewString()
	if err := st.CreateAccountToken(ctx, &store.AccountToken{
		ID: uuid.New(), TenantID: scenario.tenantB.ID, UserID: scenario.alias.ID,
		Kind: "password_reset", TokenHash: hashToken(rawToken), CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}); err != nil {
		t.Fatalf("reset token: %v", err)
	}

	csrfRecorder := httptest.NewRecorder()
	csrf := server.publicCSRF(csrfRecorder)
	submit := func(values url.Values) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/reset-password", strings.NewReader(values.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, cookie := range csrfRecorder.Result().Cookies() {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		server.resetSubmit(recorder, request)
		return recorder
	}
	mismatched := submit(url.Values{
		"token": {rawToken}, "csrf": {csrf},
		"password": {"Reset-Password-88"}, "confirm_password": {"Reset-Password-89"},
	})
	if mismatched.Code != http.StatusBadRequest || !strings.Contains(mismatched.Body.String(), "两次输入的新密码不一致") {
		t.Fatalf("mismatched confirmation status = %d: %s", mismatched.Code, mismatched.Body.String())
	}
	form := url.Values{"token": {rawToken}, "csrf": {csrf}, "password": {"Reset-Password-88"}, "confirm_password": {"Reset-Password-88"}}
	recorder := submit(form)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "密码已更新") {
		t.Fatalf("reset status = %d: %s", recorder.Code, recorder.Body.String())
	}
	owner, err := st.UserByID(ctx, scenario.owner.ID)
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	if matches, err := auth.VerifyPassword(owner.PasswordHash, "Reset-Password-88"); err != nil || !matches {
		t.Fatalf("reset did not update the credential owner: %v", err)
	}
	for name, session := range map[string]*store.Session{"owner": ownerSession, "alias": aliasSession} {
		stored, err := st.SessionByID(ctx, session.ID)
		if err != nil || stored.RevokedAt == nil {
			t.Fatalf("%s session survived reset: %+v, %v", name, stored, err)
		}
	}
	response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Reset-Password-88", "")
	if response.Code != http.StatusFound {
		t.Fatalf("linked login after reset = %d: %s", response.Code, response.Body.String())
	}
}

func TestAdminPasswordResetUpdatesCredentialOwner(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	scenario := newCredentialScenario(t, st, now, "Owner-Password-42", "Alias-Password-99")
	ownerSession := credentialCreateSession(t, st, scenario.owner, now)
	aliasSession := credentialCreateSession(t, st, scenario.alias, now)

	recorder := httptest.NewRecorder()
	request := platformTestRequest(http.MethodPost,
		"/admin/v1/users/"+scenario.alias.ID.String()+"/password",
		`{"password":"Admin-Reset-66"}`,
		map[string]string{"userID": scenario.alias.ID.String()},
		adminPrincipal{Kind: "service"},
	)
	server.adminResetUserPassword(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("admin reset status = %d: %s", recorder.Code, recorder.Body.String())
	}
	owner, err := st.UserByID(ctx, scenario.owner.ID)
	if err != nil {
		t.Fatalf("owner: %v", err)
	}
	if matches, err := auth.VerifyPassword(owner.PasswordHash, "Admin-Reset-66"); err != nil || !matches {
		t.Fatalf("admin reset did not update the credential owner: %v", err)
	}
	if alias, err := st.UserByID(ctx, scenario.alias.ID); err != nil {
		t.Fatalf("alias: %v", err)
	} else if matches, err := auth.VerifyPassword(alias.PasswordHash, "Admin-Reset-66"); err != nil || matches {
		t.Fatalf("admin reset wrote the tenant account hash: %v", err)
	}
	for name, session := range map[string]*store.Session{"owner": ownerSession, "alias": aliasSession} {
		stored, err := st.SessionByID(ctx, session.ID)
		if err != nil || stored.RevokedAt == nil {
			t.Fatalf("%s session survived admin reset: %+v, %v", name, stored, err)
		}
	}
	response := credentialSubmitLogin(t, server, credentialAuthRequest(t, st, scenario, now), scenario.alias.Username, "Admin-Reset-66", "")
	if response.Code != http.StatusFound {
		t.Fatalf("linked login after admin reset = %d: %s", response.Code, response.Body.String())
	}
	audit, err := st.QueryAudit(ctx, store.AuditFilter{
		TenantID: &scenario.tenantB.ID, ActionPrefix: "identity.password.admin_reset", Limit: 1,
	})
	if err != nil || len(audit) != 1 || !strings.Contains(string(audit[0].Detail), scenario.owner.ID.String()) {
		t.Fatalf("admin reset audit = %+v, %v", audit, err)
	}
}

func TestPasswordlessCredentialOwnerRejectsPasswordLogin(t *testing.T) {
	server, st, now := credentialTestServer(t)
	ctx := context.Background()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "passwordless-" + uuid.NewString()[:8], Name: "无口令测试",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	email := "passwordless-login-" + uuid.NewString()[:8] + "@example.test"
	user := &store.User{
		ID: uuid.New(), TenantID: tenant.ID, Username: "passwordless-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Passwordless", Status: "active",
		PasswordHash: "", PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(ctx, user); err != nil {
		t.Fatalf("create user: %v", err)
	}
	client := &store.Client{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: "passwordless-" + uuid.NewString()[:8],
		Name: "Passwordless", IsPublic: true, RedirectURIs: []string{"https://client.example/cb"},
		GrantTypes: []string{"authorization_code"}, Scopes: []string{"openid"}, CreatedAt: now,
	}
	if err := st.CreateClient(ctx, client); err != nil {
		t.Fatalf("client: %v", err)
	}
	request := &store.AuthRequest{
		ID: uuid.New(), TenantID: tenant.ID, ClientID: client.ClientID,
		RedirectURI: "https://client.example/cb", Scopes: []string{"openid"},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := st.CreateAuthRequest(ctx, request); err != nil {
		t.Fatalf("auth request: %v", err)
	}
	response := credentialSubmitLogin(t, server, request, user.Username, "any-password", "")
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "尚未设置口令") {
		t.Fatalf("passwordless login status = %d: %s", response.Code, response.Body.String())
	}
}
