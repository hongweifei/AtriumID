package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

const (
	acrPassword = "urn:atrium:acr:pwd"
	acrHardware = "urn:atrium:acr:hwk"
	acrMFA      = "urn:atrium:acr:mfa"
)

type pageData struct {
	Locale           string
	Title            string
	TenantName       string
	ClientName       string
	Error            string
	Username         string
	RID              string
	CSRF             string
	MFAChallenge     bool
	PasskeyAvailable bool
	// RegistrationAvailable reports whether the sign-in page should offer
	// self-registration; it mirrors the check the registration form uses.
	RegistrationAvailable bool
	Providers             []LoginProvider
	Secret                string
	OTPAuthURI            string
	Message               string
	Link                  string
	LinkText              string
	BrandName             string
	BrandColor            string
	LogoData              string
	SupportEmail          string
}

func (d pageData) LocaleCode() string { return d.Locale }

func (s *Server) render(w http.ResponseWriter, status int, name string, data pageData) {
	s.console.Render(w, status, name, data)
}

func (s *Server) renderMessage(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	localizer := i18n.FromContext(r.Context())
	s.render(w, status, "message", pageData{
		Locale: localizer.Locale(), Title: localizer.T(title), Message: localizer.T(message),
	})
}

// renderLoginPage renders the sign-in and enrollment cards for one authorisation
// request. Their submission ends at the client callback, so the client origin is an
// allowed form target; otherwise the browser cancels that redirect.
func (s *Server) renderLoginPage(w http.ResponseWriter, status int, name string, view pageData, request *store.AuthRequest) {
	s.console.RenderWithFormAction(w, status, name, view, clientFormActionSource(request.RedirectURI))
}

// setLoginCSRF binds the authorisation request to this browser.
func (s *Server) setLoginCSRF(w http.ResponseWriter, rid string) string {
	signed := s.signedValue(rid)
	http.SetCookie(w, &http.Cookie{
		Name:     loginCookieName,
		Value:    signed,
		Path:     "/login",
		HttpOnly: true,
		Secure:   !s.cfg.InsecureHTTP,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(s.cfg.Token.AuthRequestTTL.Seconds()),
	})
	return signed
}

func (s *Server) verifyLoginCSRF(r *http.Request, rid, submitted string) bool {
	cookie, err := r.Cookie(loginCookieName)
	if err != nil {
		return false
	}
	value, ok := s.verifySignedValue(cookie.Value)
	if !ok || value != rid {
		return false
	}
	return subtleEqual(cookie.Value, submitted)
}

func subtleEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	rid, err := uuid.Parse(r.URL.Query().Get("rid"))
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "登录请求无效", "链接缺少有效的登录请求标识，请重新从应用发起登录。")
		return
	}
	request, err := s.st.AuthRequestByID(r.Context(), rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, r, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
		return
	}
	client, err := s.st.ClientByClientID(r.Context(), request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	tenant, err := s.st.TenantByID(r.Context(), request.TenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	localizer := s.localizerForTenant(r, tenant.Locale)
	s.renderLoginPage(w, http.StatusOK, "login", pageData{
		Locale:                localizer.Locale(),
		Title:                 localizer.T("登录"),
		TenantName:            tenant.Name,
		ClientName:            client.Name,
		RID:                   request.ID.String(),
		CSRF:                  s.setLoginCSRF(w, request.ID.String()),
		PasskeyAvailable:      true,
		Providers:             s.loginProviders(),
		BrandName:             firstNonEmpty(tenant.BrandName, tenant.Name),
		BrandColor:            tenant.BrandColor,
		LogoData:              tenant.LogoData,
		SupportEmail:          tenant.SupportEmail,
		RegistrationAvailable: s.registrationAvailable(r.Context()),
	}, request)
}

// LoginProvider is one external login button on the sign-in page.
type LoginProvider struct {
	ID    string
	Label string
}

func (s *Server) loginProviders() []LoginProvider {
	order := []string{"oidc", "github", "qq", "wechat"}
	providers := make([]LoginProvider, 0, len(s.upstreams))
	for _, providerID := range order {
		provider, ok := s.upstreams[providerID]
		if !ok {
			continue
		}
		providers = append(providers, LoginProvider{ID: provider.ID(), Label: provider.Label()})
	}
	return providers
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ridRaw := r.PostFormValue("rid")
	rid, err := uuid.Parse(ridRaw)
	if err != nil || !s.verifyLoginCSRF(r, ridRaw, r.PostFormValue("csrf")) {
		s.renderMessage(w, r, http.StatusForbidden, "请求已过期", "页面校验失败，请重新从应用发起登录。")
		return
	}
	if !s.allowRateLimit(w, r, "login:ip", s.clientIP(r), s.cfg.RateLimit.LoginPerIP) {
		return
	}
	ctx := r.Context()
	request, err := s.st.AuthRequestByID(ctx, rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, r, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
		return
	}
	client, err := s.st.ClientByClientID(ctx, request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	tenant, err := s.st.TenantByID(ctx, request.TenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	if username != "" && !s.allowRateLimit(w, r, "login:user", username, s.cfg.RateLimit.LoginPerUser) {
		return
	}
	password := r.PostFormValue("password")
	otp := strings.TrimSpace(r.PostFormValue("otp"))
	localizer := s.localizerForTenant(r, tenant.Locale)
	view := pageData{
		Locale:                localizer.Locale(),
		Title:                 localizer.T("登录"),
		TenantName:            tenant.Name,
		ClientName:            client.Name,
		Username:              username,
		RID:                   request.ID.String(),
		CSRF:                  s.setLoginCSRF(w, request.ID.String()),
		PasskeyAvailable:      true,
		RegistrationAvailable: s.registrationAvailable(ctx),
	}
	user, err := s.st.UserByUsername(ctx, request.TenantID, username)
	if err != nil {
		if err != store.ErrNotFound {
			platform.InternalError(w, r, s.log, err)
			return
		}
		s.dummyVerify(password)
		s.recordLoginFailure(ctx, r, request, username, uuid.Nil, "", uuid.Nil)
		s.recordLoginOutcome("invalid_credentials")
		view.Error = "账号或密码不正确"
		view.PasskeyAvailable = false
		s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
		return
	}
	if user.Status != "active" {
		s.recordDeniedLogin(ctx, r, user, request, "账号状态为 "+user.Status, uuid.Nil)
		view.Error = "账号当前不可用，请联系管理员"
		s.renderLoginPage(w, http.StatusForbidden, "login", view, request)
		return
	}
	owner, identity, err := s.credentialOwnerFor(ctx, user)
	if err != nil {
		if errors.Is(err, errPlatformCredentialUnavailable) {
			s.recordDeniedLogin(ctx, r, user, request, "共享凭据主账号不可用", uuid.Nil)
			view.Error = "账号的共享凭据不可用，请联系管理员"
			s.renderLoginPage(w, http.StatusForbidden, "login", view, request)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	ownerID := credentialUserID(identity, owner)
	if strings.TrimSpace(owner.PasswordHash) == "" {
		s.recordDeniedLogin(ctx, r, user, request, "账号尚未设置口令", ownerID)
		view.Error = "该账号尚未设置口令，请联系管理员设置后再登录"
		s.renderLoginPage(w, http.StatusForbidden, "login", view, request)
		return
	}
	now := s.now().UTC()
	if owner.LockedUntil != nil && now.Before(*owner.LockedUntil) {
		s.recordDeniedLogin(ctx, r, user, request, "账号处于锁定状态", ownerID)
		view.Error = "连续失败次数过多，账号已被临时锁定"
		s.renderLoginPage(w, http.StatusLocked, "login", view, request)
		return
	}
	matches, err := auth.VerifyPassword(owner.PasswordHash, password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		s.recordLoginFailure(ctx, r, request, username, user.ID, user.Username, ownerID)
		s.recordLoginOutcome("invalid_credentials")
		_, lockedUntil, lockErr := s.st.RecordLoginFailure(ctx, owner.ID, now, s.cfg.LoginFailureThreshold, s.cfg.LoginLockDuration)
		if lockErr != nil {
			platform.InternalError(w, r, s.log, lockErr)
			return
		}
		if lockedUntil != nil && now.Before(*lockedUntil) {
			s.recordDeniedLogin(ctx, r, user, request, "账号在连续失败后锁定", ownerID)
			view.Error = "连续失败次数过多，账号已被临时锁定"
			s.renderLoginPage(w, http.StatusLocked, "login", view, request)
			return
		}
		view.Error = "账号或密码不正确"
		s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
		return
	}
	if auth.PasswordExpired(owner.PasswordUpdatedAt, now, s.cfg.Password.MaxAge) {
		s.recordDeniedLogin(ctx, r, user, request, "密码已过期", ownerID)
		view.Error = "密码已过期，请通过找回密码重置后再登录"
		s.renderLoginPage(w, http.StatusForbidden, "login", view, request)
		return
	}
	if err := s.st.ClearLoginFailures(ctx, owner.ID); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	deviceID := s.deviceID(w, r)
	observation := detect.Observation{
		TenantID:  user.TenantID,
		UserID:    user.ID,
		Username:  user.Username,
		IP:        s.clientIP(r),
		Country:   s.country(r),
		DeviceID:  deviceID,
		UserAgent: r.UserAgent(),
		Locale:    i18n.FromContext(ctx).Locale(),
	}
	device, err := s.detect.RecordSuccess(ctx, observation)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	decision, err := s.mfaDecision(ctx, user.TenantID, user.ID, policy.LoginContext{
		NewDevice:       device.NewDevice,
		UnusualLocation: device.UnusualLocation,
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
	credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	amr := []string{"pwd"}
	switch {
	case decision.Required && hasTOTP:
		if otp == "" {
			view.MFAChallenge = true
			view.Error = "请输入动态验证码"
			view.PasskeyAvailable = len(credentials) > 0
			s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
			return
		}
		method, err := s.verifySecondFactor(ctx, owner.ID, factor, otp)
		if err != nil {
			s.recordLoginFailure(ctx, r, request, username, user.ID, user.Username, ownerID)
			s.recordLoginOutcome("mfa_failure")
			view.MFAChallenge = true
			view.Error = "动态验证码无效"
			s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
			return
		}
		amr = append(amr, method, "mfa")
	case decision.Required && len(credentials) > 0:
		view.Error = "该账号要求通行密钥验证，请使用通行密钥登录"
		s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
		return
	case decision.Required:
		if err := s.beginTOTPEnrollment(ctx, w, request, owner, client, tenant, &view); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		s.renderLoginPage(w, http.StatusOK, "enroll", view, request)
		return
	case hasTOTP && otp != "":
		method, err := s.verifySecondFactor(ctx, owner.ID, factor, otp)
		if err != nil {
			s.recordLoginOutcome("mfa_failure")
			view.MFAChallenge = true
			view.Error = "动态验证码无效"
			s.renderLoginPage(w, http.StatusUnauthorized, "login", view, request)
			return
		}
		amr = append(amr, method, "mfa")
	}
	acr := acrPassword
	if len(amr) > 1 {
		acr = acrMFA
	}
	session, err := s.completeLogin(ctx, r, user, ownerID, client, request, amr, acr)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
		platform.InternalError(w, r, s.log, err)
	}
}

// completeLogin persists the session and attaches the subject to the authorisation request.
func (s *Server) completeLogin(ctx context.Context, r *http.Request, user *store.User, credentialUserID uuid.UUID, client *store.Client, request *store.AuthRequest, amr []string, acr string) (*store.Session, error) {
	var session *store.Session
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		created, err := s.newSession(ctx, tx, user, client.ClientID, amr, acr, r)
		if err != nil {
			return err
		}
		session = created
		if err := tx.SetAuthRequestUser(ctx, request.ID, user.ID, created.ID, created.AuthTime, amr, acr); err != nil {
			return err
		}
		request.UserID = &user.ID
		request.SessionID = &created.ID
		request.AuthTime = &created.AuthTime
		request.AMR = amr
		request.ACR = acr
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "auth.login.success",
			TargetType: "session",
			TargetID:   created.ID.String(),
			Outcome:    "success",
			Detail: loginCredentialDetail(credentialUserID, map[string]any{
				"amr": amr, "acr": acr, "client_id": client.ClientID,
			}),
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.recordLoginOutcome("success")
	return session, nil
}

func (s *Server) recordLoginFailure(ctx context.Context, r *http.Request, request *store.AuthRequest, username string, userID uuid.UUID, canonical string, credentialUserID uuid.UUID) {
	tenantID := request.TenantID
	observation := detect.Observation{
		TenantID: tenantID,
		UserID:   userID,
		Username: username,
		IP:       s.clientIP(r),
		Country:  s.country(r),
		Locale:   i18n.FromContext(ctx).Locale(),
	}
	if err := s.detect.RecordFailure(ctx, observation, "password"); err != nil {
		s.log.ErrorContext(ctx, "detection record failed", "error", err)
	}
	if userID == uuid.Nil {
		var existing uuid.UUID
		if user, err := s.st.UserByUsername(ctx, tenantID, username); err == nil {
			existing = user.ID
		}
		userID = existing
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &tenantID,
			ActorType:  "user",
			ActorID:    userID.String(),
			Action:     "auth.login.failure",
			TargetType: "user",
			TargetID:   username,
			Outcome:    "failure",
			Detail:     loginCredentialDetail(credentialUserID, map[string]any{"reason": "invalid_credentials"}),
		})
	})
	if err != nil {
		s.log.ErrorContext(ctx, "audit login failure", "error", err)
	}
}

func (s *Server) recordDeniedLogin(ctx context.Context, r *http.Request, user *store.User, request *store.AuthRequest, reason string, credentialUserID uuid.UUID) {
	s.recordLoginOutcome("denied")
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "auth.login.denied",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "denied",
			Detail:     loginCredentialDetail(credentialUserID, map[string]any{"reason": reason}),
		})
	})
	if err != nil {
		s.log.ErrorContext(ctx, "audit denied login", "error", err)
	}
}

// verifySecondFactor accepts a TOTP code or a recovery code.
func (s *Server) verifySecondFactor(ctx context.Context, userID uuid.UUID, factor *store.TOTPFactor, candidate string) (string, error) {
	if factor != nil {
		secret, err := s.fields.Open(factor.SecretCiphertext, []byte(userID.String()))
		if err != nil {
			return "", err
		}
		step, err := s.totp.Validate(string(secret), candidate, s.now().UTC(), factor.LastUsedStep)
		if err == nil {
			if err := s.st.BumpTOTPStep(ctx, userID, step); err != nil {
				return "", err
			}
			return "otp", nil
		}
	}
	used, err := s.st.ConsumeRecoveryCode(ctx, userID, auth.HashRecoveryCode(candidate), s.now().UTC())
	if err != nil {
		return "", err
	}
	if !used {
		return "", auth.ErrInvalidFactor
	}
	return "recovery", nil
}

// beginTOTPEnrollment provisions a secret and renders the binding form.
func (s *Server) beginTOTPEnrollment(ctx context.Context, w http.ResponseWriter, request *store.AuthRequest, owner *store.User, client *store.Client, tenant *store.Tenant, view *pageData) error {
	secret, uri, err := s.totp.NewSecret(owner.Email)
	if err != nil {
		return err
	}
	sealed, err := s.fields.Seal([]byte(secret), []byte(owner.ID.String()))
	if err != nil {
		return err
	}
	if err := s.st.SetAuthRequestPendingTOTP(ctx, request.ID, sealed); err != nil {
		return err
	}
	view.Secret = secret
	view.OTPAuthURI = uri
	view.RID = request.ID.String()
	view.CSRF = s.setLoginCSRF(w, request.ID.String())
	return nil
}

func (s *Server) loginEnroll(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ridRaw := r.PostFormValue("rid")
	rid, err := uuid.Parse(ridRaw)
	if err != nil || !s.verifyLoginCSRF(r, ridRaw, r.PostFormValue("csrf")) {
		s.renderMessage(w, r, http.StatusForbidden, "请求已过期", "页面校验失败，请重新从应用发起登录。")
		return
	}
	ctx := r.Context()
	request, err := s.st.AuthRequestByID(ctx, rid)
	if err != nil || request.UserID == nil || len(request.PendingTOTPSecret) == 0 || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, r, http.StatusGone, "绑定请求已失效", "请重新登录以完成绑定。")
		return
	}
	user, err := s.st.UserByID(ctx, *request.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	owner, identity, err := s.credentialOwnerFor(ctx, user)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	credentialID := credentialUserID(identity, owner)
	client, err := s.st.ClientByClientID(ctx, request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	secret, err := s.fields.Open(request.PendingTOTPSecret, []byte(owner.ID.String()))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	step, err := s.totp.Validate(string(secret), strings.TrimSpace(r.PostFormValue("code")), s.now().UTC(), 0)
	if err != nil {
		tenant, err := s.st.TenantByID(ctx, request.TenantID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		localizer := i18n.FromContext(ctx)
		view := pageData{
			Locale:     localizer.Locale(),
			Title:      localizer.T("绑定动态验证码"),
			TenantName: tenant.Name,
			ClientName: client.Name,
			RID:        request.ID.String(),
			CSRF:       s.setLoginCSRF(w, request.ID.String()),
			Error:      localizer.T("验证码不正确，请核对验证器时间后重试"),
			Secret:     string(secret),
			OTPAuthURI: s.totp.URI(owner.Email, string(secret)),
		}
		s.renderLoginPage(w, http.StatusUnauthorized, "enroll", view, request)
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpsertTOTP(ctx, owner.ID, request.PendingTOTPSecret, s.now().UTC()); err != nil {
			return err
		}
		if err := tx.ConfirmTOTP(ctx, owner.ID, s.now().UTC()); err != nil {
			return err
		}
		if err := tx.BumpTOTPStep(ctx, owner.ID, step); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "mfa.totp.enrolled",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialID, nil),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	session, err := s.completeLogin(ctx, r, user, credentialID, client, request, []string{"pwd", "otp", "mfa"}, acrMFA)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
		platform.InternalError(w, r, s.log, err)
	}
}
