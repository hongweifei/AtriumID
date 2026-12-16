package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

const consoleLoginCookie = "atrium_console_login"

type consoleContext struct {
	Session     *store.Session
	User        *store.User
	Tenant      *store.Tenant
	Permissions policy.PermissionSet
}

type consoleLoginData struct {
	consoleView
	Tenants    []store.Tenant
	TenantSlug string
}

type consoleContextKey struct{}

func consoleFrom(ctx context.Context) *consoleContext {
	value, _ := ctx.Value(consoleContextKey{}).(*consoleContext)
	return value
}

type navEntry struct {
	Key   string
	Href  string
	Label string
	Group string
}

type navGroup struct {
	Key     string
	Label   string
	Entries []navEntry
}

// consoleNavGroupSpec fixes the sidebar order and the localized section labels.
type consoleNavGroupSpec struct {
	Key   string
	Label string
}

// consoleView is the shared frame of every console page.
type consoleView struct {
	Locale    string
	Title     string
	Active    string
	CSRF      string
	Notice    string
	Error     string
	Nav       []navEntry
	NavGroups []navGroup
	User      *store.User
	Tenant    *store.Tenant
	Perms     policy.PermissionSet
	LoginCSRF string
	ReturnTo  string
	Link      string
	LinkText  string
}

func (v consoleView) Allow(permission string) bool { return v.Perms.Has(permission) }

func (v consoleView) LocaleCode() string { return v.Locale }

// consoleNavGroupSpecs is the operator-facing order of the sidebar. Empty groups
// are removed after permission filtering so a section never renders a bare label.
func consoleNavGroupSpecs() []consoleNavGroupSpec {
	return []consoleNavGroupSpec{
		{Key: "workspace", Label: "工作台"},
		{Key: "identity", Label: "身份与权限"},
		{Key: "apps", Label: "应用接入"},
		{Key: "collab", Label: "协作"},
		{Key: "system", Label: "系统"},
	}
}

func (s *Server) consoleNav() []navEntry {
	return []navEntry{
		{Key: "dashboard", Href: "/console/", Label: "总览", Group: "workspace"},
		{Key: "audit", Href: "/console/audit", Label: "审计", Group: "workspace"},
		{Key: "users", Href: "/console/users", Label: "用户", Group: "identity"},
		{Key: "roles", Href: "/console/roles", Label: "角色管理", Group: "identity"},
		{Key: "directory", Href: "/console/directory", Label: "目录", Group: "identity"},
		{Key: "platform", Href: "/console/platform/identities", Label: "平台身份", Group: "identity"},
		{Key: "clients", Href: "/console/clients", Label: "OIDC 客户端", Group: "apps"},
		{Key: "saml", Href: "/console/saml", Label: "SAML 应用", Group: "apps"},
		{Key: "spaces", Href: "/console/spaces", Label: "空间", Group: "collab"},
		{Key: "matrix", Href: "/console/matrix", Label: "Matrix", Group: "collab"},
		{Key: "policies", Href: "/console/policies", Label: "策略", Group: "system"},
		{Key: "branding", Href: "/console/branding", Label: "品牌", Group: "system"},
		{Key: "installation", Href: "/console/settings", Label: "安装配置", Group: "system"},
		{Key: "config", Href: "/console/config", Label: "应用配置", Group: "system"},
		{Key: "archive", Href: "/console/archive", Label: "归档", Group: "system"},
	}
}

func (s *Server) newConsoleView(ctx context.Context, title, active string) consoleView {
	state := consoleFrom(ctx)
	localizer := i18n.FromContext(ctx)
	view := consoleView{Locale: localizer.Locale(), Title: localizer.T(title), Active: active}
	if state != nil {
		view.User = state.User
		view.Tenant = state.Tenant
		view.Perms = state.Permissions
		view.CSRF = s.consoleCSRF(state.Session.ID)
	}
	required := map[string]string{
		"users":        "identity.user.read",
		"roles":        "identity.role.read",
		"directory":    "identity.user.read",
		"policies":     "policy.e2ee.read",
		"archive":      "archive.legal_hold.manage",
		"clients":      "oidc.client.manage",
		"saml":         "saml.sp.read",
		"branding":     "deployment.settings.read",
		"matrix":       "deployment.settings.read",
		"installation": "deployment.settings.read",
		"config":       "deployment.settings.read",
		"spaces":       "collab.space.manage",
		"audit":        "audit.read",
		"platform":     "platform.identity.read",
	}
	groups := make([]navGroup, 0, len(consoleNavGroupSpecs()))
	groupIndex := make(map[string]int, len(groups))
	for _, spec := range consoleNavGroupSpecs() {
		groupIndex[spec.Key] = len(groups)
		groups = append(groups, navGroup{Key: spec.Key, Label: localizer.T(spec.Label)})
	}
	for _, entry := range s.consoleNav() {
		entry.Label = localizer.T(entry.Label)
		permission, restricted := required[entry.Key]
		if restricted && !view.Perms.Has(permission) {
			continue
		}
		view.Nav = append(view.Nav, entry)
		if index, ok := groupIndex[entry.Group]; ok {
			groups[index].Entries = append(groups[index].Entries, entry)
		}
	}
	for _, group := range groups {
		if len(group.Entries) > 0 {
			view.NavGroups = append(view.NavGroups, group)
		}
	}
	return view
}

func (s *Server) renderConsole(w http.ResponseWriter, status int, name string, data any) {
	s.console.Render(w, status, name, data)
}

func (s *Server) consoleCSRF(sessionID uuid.UUID) string {
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte("console:" + sessionID.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyConsoleCSRF(sessionID uuid.UUID, submitted string) bool {
	if submitted == "" {
		return false
	}
	return hmac.Equal([]byte(s.consoleCSRF(sessionID)), []byte(submitted))
}

// consoleAccessible reports whether a permission set can reach at least one management page.
func consoleAccessible(permissions policy.PermissionSet) bool {
	return permissions.Has("identity.user.read") || permissions.Has("platform.tenant.manage") ||
		permissions.Has("identity.role.read") || permissions.Has("archive.legal_hold.manage") ||
		permissions.Has("platform.identity.read") || permissions.Has("deployment.settings.read") ||
		permissions.Has("saml.sp.read") || permissions.Has("saml.sp.manage")
}

// consolePermissionlessPath lists console routes that any active account may use. The
// account switcher must remain reachable from a tenant account without management
// permissions so a user can switch back or sign out.
func consolePermissionlessPath(path string) bool {
	switch path {
	case "/console/accounts", "/console/accounts/switch", "/console/logout":
		return true
	default:
		return false
	}
}

// consoleSession resolves the signed-in operator and the permissions held in the tenant.
func (s *Server) consoleSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := s.currentSession(r)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if session == nil {
			http.Redirect(w, r, "/console/login", http.StatusFound)
			return
		}
		user, err := s.st.UserByID(r.Context(), session.UserID)
		if err != nil {
			http.Redirect(w, r, "/console/login", http.StatusFound)
			return
		}
		if user.Status != "active" {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "账号当前不可用")
			return
		}
		if !s.requirePlatformIdentityActive(w, r, user.TenantID, user.ID) {
			return
		}
		tenant, err := s.st.TenantByID(r.Context(), session.TenantID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		permissions, err := s.st.EffectivePermissions(r.Context(), tenant.ID, user.ID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !consoleAccessible(permissions) && !consolePermissionlessPath(r.URL.Path) {
			localizer := i18n.FromContext(r.Context())
			s.renderConsole(w, http.StatusForbidden, "console_message", consoleView{
				Locale: localizer.Locale(), Title: localizer.T("没有控制台权限"),
				Error: localizer.T("当前账号没有任何目录或审计权限，请联系租户管理员分配角色。"),
			})
			return
		}
		if err := s.st.TouchSession(r.Context(), session.ID, s.now().UTC(), s.now().UTC().Add(s.cfg.Session.IdleTTL)); err != nil {
			s.log.WarnContext(r.Context(), "console session touch failed", "error", err)
		}
		state := &consoleContext{Session: session, User: user, Tenant: tenant, Permissions: permissions}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), consoleContextKey{}, state)))
	})
}

// consoleMutationsAllowed blocks privileged writes until the session satisfies the tenant
// MFA policy, including the sensitive-operation trigger.
func (s *Server) consoleMutationsAllowed(ctx context.Context, state *consoleContext) bool {
	decision, err := s.mfaDecision(ctx, state.Tenant.ID, state.User.ID, policy.LoginContext{SensitiveOperation: true})
	if err != nil {
		return false
	}
	return mfaPolicySatisfied(decision, state.Session.AMR)
}

// safeSAMLLoginReturnTo only accepts a local SAML endpoint as the post-login
// destination. This keeps the interactive login from becoming an open redirect.
func safeSAMLLoginReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || parsed.User != nil {
		return ""
	}
	if !strings.HasPrefix(parsed.Path, "/saml/") {
		return ""
	}
	for _, char := range raw {
		if char < 0x20 || char == 0x7f {
			return ""
		}
	}
	return parsed.RequestURI()
}

// samlReturnToTenant extracts the tenant slug of a /saml/<slug>/... URL.
func samlReturnToTenant(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "saml" {
		return ""
	}
	return parts[1]
}

func (s *Server) consoleLoginPage(w http.ResponseWriter, r *http.Request) {
	returnTo := safeSAMLLoginReturnTo(r.URL.Query().Get("return_to"))
	tenantSlug := strings.TrimSpace(r.URL.Query().Get("tenant"))
	if session, err := s.currentSession(r); err == nil && session != nil {
		// A session belonging to another tenant must not bounce back to the
		// SAML endpoint: that would loop through this page forever.
		sameTenant := true
		if returnTo != "" {
			slug := tenantSlug
			if slug == "" {
				slug = samlReturnToTenant(returnTo)
			}
			if tenant, lookupErr := s.st.TenantBySlug(r.Context(), slug); lookupErr == nil {
				sameTenant = tenant.ID == session.TenantID
			} else {
				sameTenant = false
			}
		}
		if returnTo != "" && sameTenant {
			http.Redirect(w, r, returnTo, http.StatusFound)
			return
		}
		if returnTo == "" {
			http.Redirect(w, r, "/console/", http.StatusFound)
			return
		}
	}
	s.renderConsoleLogin(w, r, http.StatusOK, consoleView{
		Title: "管理控制台登录", ReturnTo: returnTo,
	}, tenantSlug)
}

func randomNonce() string {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		panic(fmt.Sprintf("server: nonce entropy: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (s *Server) verifyLoginNonce(r *http.Request, submitted string) bool {
	cookie, err := r.Cookie(consoleLoginCookie)
	if err != nil {
		return false
	}
	if _, ok := s.verifySignedValue(cookie.Value); !ok {
		return false
	}
	return subtleEqual(cookie.Value, submitted)
}

// consoleLoginToken issues the nonce for one console login form and stores the
// same value in the cookie its submission is checked against. Rendering is the
// only place that issues it: a form carrying a token the browser does not hold
// is rejected as expired, so every render replaces both halves together.
func (s *Server) consoleLoginToken(w http.ResponseWriter) string {
	nonce := randomNonce()
	signed := s.signedValue(nonce)
	http.SetCookie(w, &http.Cookie{
		Name: consoleLoginCookie, Value: signed, Path: "/console",
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteStrictMode, MaxAge: 600,
	})
	return signed
}

func (s *Server) renderConsoleLogin(w http.ResponseWriter, r *http.Request, status int, view consoleView, tenantSlug string) {
	view.LoginCSRF = s.consoleLoginToken(w)
	localizer := i18n.FromContext(r.Context())
	view.Locale = localizer.Locale()
	view.Title = localizer.T(view.Title)
	view.Error = localizer.T(view.Error)
	tenants, err := s.st.LoginTenants(r.Context())
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.renderConsole(w, status, "console_login", consoleLoginData{
		consoleView: view, Tenants: tenants, TenantSlug: tenantSlug,
	})
}

func (s *Server) consoleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	tenantSlug := strings.TrimSpace(r.PostFormValue("tenant_slug"))
	returnTo := safeSAMLLoginReturnTo(r.PostFormValue("return_to"))
	if !s.verifyLoginNonce(r, r.PostFormValue("csrf")) {
		s.renderConsoleLogin(w, r, http.StatusForbidden, consoleView{
			Title: "管理控制台登录", Error: "页面已过期，请重新打开登录页。",
			ReturnTo: returnTo,
		}, tenantSlug)
		return
	}
	if !s.allowRateLimit(w, r, "console-login:ip", s.clientIP(r), s.cfg.RateLimit.LoginPerIP) {
		return
	}
	ctx := r.Context()
	username := strings.TrimSpace(r.PostFormValue("username"))
	if username != "" && !s.allowRateLimit(w, r, "console-login:user", username, s.cfg.RateLimit.LoginPerUser) {
		return
	}
	password := r.PostFormValue("password")
	otp := strings.TrimSpace(r.PostFormValue("otp"))
	view := consoleView{Title: "管理控制台登录", ReturnTo: returnTo}
	tenant, err := s.st.TenantBySlug(ctx, tenantSlug)
	if err != nil {
		view.Error = "租户标识或账号不正确"
		s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
		return
	}
	user, err := s.st.UserByUsername(ctx, tenant.ID, username)
	if err != nil {
		s.dummyVerify(password)
		s.consoleRecordFailure(ctx, r, tenant.ID, username, uuid.Nil, uuid.Nil)
		view.Error = "租户标识或账号不正确"
		s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
		return
	}
	now := s.now().UTC()
	if user.Status != "active" {
		s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", uuid.Nil)
		view.Error = "账号当前不可用"
		s.renderConsoleLogin(w, r, http.StatusForbidden, view, tenantSlug)
		return
	}
	owner, identity, err := s.credentialOwnerFor(ctx, user)
	if err != nil {
		if errors.Is(err, errPlatformCredentialUnavailable) {
			s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", uuid.Nil)
			view.Error = "账号的共享凭据不可用，请联系管理员"
			s.renderConsoleLogin(w, r, http.StatusForbidden, view, tenantSlug)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	ownerID := credentialUserID(identity, owner)
	if strings.TrimSpace(owner.PasswordHash) == "" {
		s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", ownerID)
		view.Error = "该账号尚未设置口令，请联系管理员设置后再登录"
		s.renderConsoleLogin(w, r, http.StatusForbidden, view, tenantSlug)
		return
	}
	if owner.LockedUntil != nil && now.Before(*owner.LockedUntil) {
		s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", ownerID)
		view.Error = "连续失败次数过多，账号已被临时锁定"
		s.renderConsoleLogin(w, r, http.StatusLocked, view, tenantSlug)
		return
	}
	matches, err := auth.VerifyPassword(owner.PasswordHash, password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		s.consoleRecordFailure(ctx, r, tenant.ID, username, user.ID, ownerID)
		if _, locked, lockErr := s.st.RecordLoginFailure(ctx, owner.ID, now, s.cfg.LoginFailureThreshold, s.cfg.LoginLockDuration); lockErr == nil && locked != nil {
			view.Error = "连续失败次数过多，账号已被临时锁定"
			s.renderConsoleLogin(w, r, http.StatusLocked, view, tenantSlug)
			return
		}
		view.Error = "租户标识或账号不正确"
		s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
		return
	}
	if auth.PasswordExpired(owner.PasswordUpdatedAt, now, s.cfg.Password.MaxAge) {
		s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", ownerID)
		view.Error = "密码已过期，请通过找回密码重置后再登录"
		s.renderConsoleLogin(w, r, http.StatusForbidden, view, tenantSlug)
		return
	}
	if err := s.st.ClearLoginFailures(ctx, owner.ID); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	deviceID := s.deviceID(w, r)
	device, err := s.detect.RecordSuccess(ctx, detect.Observation{
		TenantID: tenant.ID, UserID: user.ID, Username: user.Username,
		IP: s.clientIP(r), Country: s.country(r), DeviceID: deviceID, UserAgent: r.UserAgent(),
		Locale: i18n.FromContext(ctx).Locale(),
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	decision, err := s.mfaDecision(ctx, tenant.ID, user.ID, policy.LoginContext{
		NewDevice: device.NewDevice, UnusualLocation: device.UnusualLocation,
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	factor, factorErr := s.st.TOTPFactor(ctx, owner.ID)
	hasTOTP := factorErr == nil && factor.ConfirmedAt != nil
	if factorErr != nil && factorErr != store.ErrNotFound {
		platform.InternalError(w, r, s.log, factorErr)
		return
	}
	amr := []string{"pwd"}
	switch {
	case decision.Required && hasTOTP:
		if otp == "" {
			view.Error = "该登录需要动态验证码"
			s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
			return
		}
		method, err := s.verifySecondFactor(ctx, owner.ID, factor, otp)
		if err != nil {
			s.consoleRecordFailure(ctx, r, tenant.ID, username, user.ID, ownerID)
			view.Error = "动态验证码无效"
			s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
			return
		}
		amr = append(amr, method, "mfa")
	case decision.Required:
		// The console has no passkey flow, so an account without TOTP cannot satisfy
		// the requirement here; refuse instead of minting a password-only session.
		s.consoleAuditLogin(ctx, r, &tenant.ID, user.ID, username, "denied", ownerID)
		view.Error = "该账号要求多因素验证，但尚未绑定动态验证码，请联系管理员完成绑定后再登录"
		s.renderConsoleLogin(w, r, http.StatusForbidden, view, tenantSlug)
		return
	case hasTOTP && otp != "":
		method, err := s.verifySecondFactor(ctx, owner.ID, factor, otp)
		if err != nil {
			s.consoleRecordFailure(ctx, r, tenant.ID, username, user.ID, ownerID)
			view.Error = "动态验证码无效"
			s.renderConsoleLogin(w, r, http.StatusUnauthorized, view, tenantSlug)
			return
		}
		amr = append(amr, method, "mfa")
	}
	acr := acrPassword
	if len(amr) > 1 {
		acr = acrMFA
	}
	var session *store.Session
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		created, err := s.newSession(ctx, tx, user, "console", amr, acr, r)
		if err != nil {
			return err
		}
		session = created
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenant.ID, ActorType: "user", ActorID: user.ID.String(),
			Action: "console.login.success", TargetType: "session", TargetID: created.ID.String(),
			Outcome: "success", Detail: loginCredentialDetail(ownerID, map[string]any{"amr": amr}),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	target := "/console/"
	if returnTo != "" && strings.HasPrefix(returnTo, "/saml/"+url.PathEscape(tenant.Slug)+"/") {
		target = returnTo
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) consoleRecordFailure(ctx context.Context, r *http.Request, tenantID uuid.UUID, username string, userID, credentialUserID uuid.UUID) {
	observation := detect.Observation{TenantID: tenantID, UserID: userID, Username: username, IP: s.clientIP(r), Country: s.country(r), Locale: i18n.FromContext(ctx).Locale()}
	if err := s.detect.RecordFailure(ctx, observation, "password"); err != nil {
		s.log.ErrorContext(ctx, "detection record failed", "error", err)
	}
	s.consoleAuditLogin(ctx, r, &tenantID, userID, username, "failure", credentialUserID)
}

func (s *Server) consoleAuditLogin(ctx context.Context, r *http.Request, tenantID *uuid.UUID, userID uuid.UUID, username, outcome string, credentialUserID uuid.UUID) {
	action := "console.login." + outcome
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: tenantID, ActorType: "user", ActorID: userID.String(),
			Action: action, TargetType: "user", TargetID: username, Outcome: outcome,
			Detail: loginCredentialDetail(credentialUserID, nil),
		})
	})
	if err != nil {
		s.log.ErrorContext(ctx, "console login audit failed", "error", err)
	}
}

func (s *Server) consoleLogout(w http.ResponseWriter, r *http.Request) {
	state := consoleFrom(r.Context())
	if state != nil {
		if err := s.revokeSession(r.Context(), r, state.Session, "console_logout"); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
	}
	s.clearSessionCookie(w)
	http.Redirect(w, r, "/console/login", http.StatusFound)
}

type dashboardData struct {
	consoleView
	Stats      store.TenantStats
	E2EE       policy.Level
	MFA        policy.Requirement
	Recent     []auditRow
	MFAWarning bool
}

func (s *Server) consoleDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	stats, err := s.st.TenantStats(ctx, state.Tenant.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	level, err := s.st.E2EEPolicy(ctx, state.Tenant.ID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	requirement, _, _, err := s.st.MFARequirements(ctx, state.Tenant.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	// Recent audit entries are only loaded for operators allowed to read the audit log.
	var recent []auditRow
	if state.Permissions.Has("audit.read") {
		entries, err := s.st.RecentAudit(ctx, store.AuditFilter{TenantID: &state.Tenant.ID, Limit: 10})
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if recent, err = s.auditRows(ctx, state.Tenant.ID, entries); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
	}
	data := dashboardData{
		consoleView: s.newConsoleView(ctx, "总览", "dashboard"),
		Stats:       stats, E2EE: level, MFA: requirement, Recent: recent,
		MFAWarning: !s.consoleMutationsAllowed(ctx, state),
	}
	s.renderConsole(w, http.StatusOK, "console_dashboard", data)
}
