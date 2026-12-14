package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/migrations"
)

func switchTestServer(t *testing.T) (*Server, *store.Store, time.Time) {
	t.Helper()
	dsn := os.Getenv("ATRIUM_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("ATRIUM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st, err := store.Open(ctx, dsn, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Migrate(ctx, migrations.FS); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	st.SetEmailLinkPolicy(store.EmailLinkAll)
	bundle, err := i18n.New()
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatalf("console renderer: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	server := &Server{
		st: st, log: slog.New(slog.DiscardHandler), now: func() time.Time { return now },
		console: renderer, cookieKey: []byte("account-switch-integration-key"),
		cfg: &config.Config{
			InsecureHTTP: true,
			Session:      config.SessionConfig{IdleTTL: time.Hour, AbsoluteTTL: 24 * time.Hour},
		},
	}
	return server, st, now
}

func switchTenant(t *testing.T, st *store.Store, now time.Time) *store.Tenant {
	t.Helper()
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "switch-" + uuid.NewString()[:8], Name: "切换测试 " + uuid.NewString()[:4],
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(context.Background(), tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	return tenant
}

func switchUser(t *testing.T, st *store.Store, tenantID uuid.UUID, email string, now time.Time) *store.User {
	t.Helper()
	user := &store.User{
		ID: uuid.New(), TenantID: tenantID, Username: "switch-" + uuid.NewString()[:8],
		Email: email, DisplayName: "Switch User", Status: "active",
		PasswordHash:      "$argon2id$v=19$m=65536,t=3,p=4$c2FsdA$aGFzaA",
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateUser(context.Background(), user); err != nil {
		t.Fatalf("user: %v", err)
	}
	return user
}

func switchSession(t *testing.T, st *store.Store, user *store.User, amr []string, now time.Time) *store.Session {
	t.Helper()
	session := &store.Session{
		ID: uuid.New(), TenantID: user.TenantID, UserID: user.ID, ClientID: "console",
		AuthTime: now.Add(-10 * time.Minute), AMR: amr, ACR: acrPassword,
		SourceIP: "192.0.2.30", CreatedAt: now, LastSeenAt: now,
		IdleExpiresAt: now.Add(time.Hour), AbsoluteExpiresAt: now.Add(24 * time.Hour),
	}
	if err := st.CreateSession(context.Background(), session); err != nil {
		t.Fatalf("session: %v", err)
	}
	return session
}

type switchScenario struct {
	tenantA, tenantB *store.Tenant
	userA, userB     *store.User
	identity         *store.PlatformIdentity
}

func newSwitchScenario(t *testing.T, st *store.Store, now time.Time) switchScenario {
	t.Helper()
	tenantA, tenantB := switchTenant(t, st, now), switchTenant(t, st, now)
	email := "switch-" + uuid.NewString()[:8] + "@example.test"
	userA := switchUser(t, st, tenantA.ID, email, now)
	userB := switchUser(t, st, tenantB.ID, email, now)
	identity, err := st.PlatformIdentityForUser(context.Background(), tenantA.ID, userA.ID)
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	linked, err := st.PlatformIdentityForUser(context.Background(), tenantB.ID, userB.ID)
	if err != nil || linked.ID != identity.ID {
		t.Fatalf("accounts not linked: %+v, %v", linked, err)
	}
	return switchScenario{tenantA: tenantA, tenantB: tenantB, userA: userA, userB: userB, identity: identity}
}

func switchRequest(server *Server, session *store.Session, tenant *store.Tenant, user *store.User, targetTenant *store.Tenant, targetUser *store.User, csrf string) *http.Request {
	form := url.Values{
		"tenant_id": {targetTenant.ID.String()},
		"user_id":   {targetUser.ID.String()},
	}
	if csrf != "" {
		form.Set("csrf", csrf)
	}
	request := httptest.NewRequest(http.MethodPost, "/console/accounts/switch", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	state := &consoleContext{
		Session: session, User: user, Tenant: tenant,
		Permissions: policy.NewPermissionSet("identity.user.read"),
	}
	return request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
}

func switchCookieSession(t *testing.T, server *Server, recorder *httptest.ResponseRecorder) *store.Session {
	t.Helper()
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name != sessionCookieName {
			continue
		}
		raw, ok := server.verifySignedValue(cookie.Value)
		if !ok {
			t.Fatalf("session cookie signature invalid")
		}
		sessionID, err := uuid.Parse(raw)
		if err != nil {
			t.Fatalf("session cookie id: %v", err)
		}
		session, err := server.st.SessionByID(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("load switched session: %v", err)
		}
		return session
	}
	return nil
}

func TestConsoleSwitchAccountValidation(t *testing.T) {
	server, st, now := switchTestServer(t)
	ctx := context.Background()

	t.Run("linked account switches", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		session := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		recorder := httptest.NewRecorder()
		server.consoleSwitchAccount(recorder, switchRequest(server, session, scenario.tenantA, scenario.userA, scenario.tenantB, scenario.userB, server.consoleCSRF(session.ID)))
		if recorder.Code != http.StatusFound {
			t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
		}
		created := switchCookieSession(t, server, recorder)
		if created == nil || created.TenantID != scenario.tenantB.ID || created.UserID != scenario.userB.ID {
			t.Fatalf("switched session = %+v", created)
		}
		old, err := st.SessionByID(ctx, session.ID)
		if err != nil || old.RevokedAt == nil {
			t.Fatalf("old session not revoked: %+v, %v", old, err)
		}
		audits, err := st.QueryAudit(ctx, store.AuditFilter{TenantID: &scenario.tenantB.ID, ActionPrefix: "session.tenant_switched", Limit: 10})
		if err != nil || len(audits) != 1 {
			t.Fatalf("switch audit = %+v, %v", audits, err)
		}
	})

	t.Run("unlinked target rejected", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		tenantC := switchTenant(t, st, now)
		userC := switchUser(t, st, tenantC.ID, "other-"+uuid.NewString()[:8]+"@example.test", now)
		session := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		recorder := httptest.NewRecorder()
		server.consoleSwitchAccount(recorder, switchRequest(server, session, scenario.tenantA, scenario.userA, tenantC, userC, server.consoleCSRF(session.ID)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", recorder.Code)
		}
		old, err := st.SessionByID(ctx, session.ID)
		if err != nil || old.RevokedAt != nil {
			t.Fatalf("unlinked switch touched the current session: %+v, %v", old, err)
		}
	})

	t.Run("disabled target rejected", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		disabled := switchUser(t, st, scenario.tenantB.ID, scenario.userB.Email, now)
		if err := st.SetUserStatus(ctx, disabled.ID, "disabled", now, nil); err != nil {
			t.Fatalf("disable target: %v", err)
		}
		session := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		recorder := httptest.NewRecorder()
		server.consoleSwitchAccount(recorder, switchRequest(server, session, scenario.tenantA, scenario.userA, scenario.tenantB, disabled, server.consoleCSRF(session.ID)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", recorder.Code)
		}
	})

	t.Run("suspended identity rejected", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		if err := st.SetPlatformIdentityStatus(ctx, scenario.identity.ID, "suspended", now); err != nil {
			t.Fatalf("suspend identity: %v", err)
		}
		session := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		recorder := httptest.NewRecorder()
		server.consoleSwitchAccount(recorder, switchRequest(server, session, scenario.tenantA, scenario.userA, scenario.tenantB, scenario.userB, server.consoleCSRF(session.ID)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", recorder.Code)
		}
	})

	t.Run("target mfa policy rejected", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		if err := st.SetMFAPolicy(ctx, scenario.tenantB.ID, policy.ScopeTenant, nil, policy.RequirementRequired, nil, nil, now); err != nil {
			t.Fatalf("mfa policy: %v", err)
		}
		session := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		recorder := httptest.NewRecorder()
		server.consoleSwitchAccount(recorder, switchRequest(server, session, scenario.tenantA, scenario.userA, scenario.tenantB, scenario.userB, server.consoleCSRF(session.ID)))
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", recorder.Code)
		}
	})
}

func TestLinkedTenantSSO(t *testing.T) {
	server, st, now := switchTestServer(t)
	ctx := context.Background()
	request := func() *http.Request {
		return httptest.NewRequest(http.MethodGet, "/authorize", nil)
	}

	t.Run("linked account reuses session", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		session := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		client := &store.Client{ClientID: "b-client-" + uuid.NewString()[:8], TenantID: scenario.tenantB.ID}
		switched, didSwitch, err := server.linkedTenantSSO(ctx, request(), session, client, true)
		if err != nil || !didSwitch || switched == nil {
			t.Fatalf("switch = %+v, %v, %v", switched, didSwitch, err)
		}
		if switched.TenantID != scenario.tenantB.ID || switched.UserID != scenario.userB.ID {
			t.Fatalf("switched session = %+v", switched)
		}
		if switched.AuthTime != session.AuthTime {
			t.Fatalf("auth_time changed: %v -> %v", session.AuthTime, switched.AuthTime)
		}
		old, err := st.SessionByID(ctx, session.ID)
		if err != nil || old.RevokedAt == nil {
			t.Fatalf("old session not revoked: %+v, %v", old, err)
		}
		audits, err := st.QueryAudit(ctx, store.AuditFilter{TenantID: &scenario.tenantB.ID, ActionPrefix: "session.tenant_sso", Limit: 10})
		if err != nil || len(audits) != 1 {
			t.Fatalf("sso audit = %+v, %v", audits, err)
		}
	})

	t.Run("missing link falls back to login", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		tenantC := switchTenant(t, st, now)
		session := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		client := &store.Client{ClientID: "c-client", TenantID: tenantC.ID}
		if _, didSwitch, err := server.linkedTenantSSO(ctx, request(), session, client, true); err != nil || didSwitch {
			t.Fatalf("unlinked switch = %v, %v", didSwitch, err)
		}
	})

	t.Run("stale session falls back to login", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		session := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		client := &store.Client{ClientID: "b-client", TenantID: scenario.tenantB.ID}
		if _, didSwitch, err := server.linkedTenantSSO(ctx, request(), session, client, false); err != nil || didSwitch {
			t.Fatalf("stale switch = %v, %v", didSwitch, err)
		}
	})

	t.Run("disabled target falls back to login", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		if err := st.SetUserStatus(ctx, scenario.userB.ID, "disabled", now, nil); err != nil {
			t.Fatalf("disable target: %v", err)
		}
		session := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		client := &store.Client{ClientID: "b-client", TenantID: scenario.tenantB.ID}
		if _, didSwitch, err := server.linkedTenantSSO(ctx, request(), session, client, true); err != nil || didSwitch {
			t.Fatalf("disabled switch = %v, %v", didSwitch, err)
		}
	})

	t.Run("suspended identity blocks sso", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		if err := st.SetPlatformIdentityStatus(ctx, scenario.identity.ID, "suspended", now); err != nil {
			t.Fatalf("suspend identity: %v", err)
		}
		session := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		client := &store.Client{ClientID: "b-client", TenantID: scenario.tenantB.ID}
		if _, didSwitch, err := server.linkedTenantSSO(ctx, request(), session, client, true); !errors.Is(err, errPlatformIdentityInactive) || didSwitch {
			t.Fatalf("suspended switch = %v, %v", didSwitch, err)
		}
	})

	t.Run("target mfa policy blocks weak session", func(t *testing.T) {
		scenario := newSwitchScenario(t, st, now)
		if err := st.SetMFAPolicy(ctx, scenario.tenantB.ID, policy.ScopeTenant, nil, policy.RequirementRequired, nil, nil, now); err != nil {
			t.Fatalf("mfa policy: %v", err)
		}
		client := &store.Client{ClientID: "b-client", TenantID: scenario.tenantB.ID}
		weak := switchSession(t, st, scenario.userA, []string{"pwd"}, now)
		if _, didSwitch, err := server.linkedTenantSSO(ctx, request(), weak, client, true); err != nil || didSwitch {
			t.Fatalf("weak switch = %v, %v", didSwitch, err)
		}
		strong := switchSession(t, st, scenario.userA, []string{"pwd", "otp", "mfa"}, now)
		switched, didSwitch, err := server.linkedTenantSSO(ctx, request(), strong, client, true)
		if err != nil || !didSwitch || switched == nil {
			t.Fatalf("strong switch = %+v, %v, %v", switched, didSwitch, err)
		}
	})
}
