package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const publicCSRFCookie = "atrium_public_csrf"

type accountPageData struct {
	Locale      string
	Title       string
	Tenant      string
	Username    string
	Email       string
	DisplayName string
	Token       string
	CSRF        string
	Message     string
	Error       string
	Disabled    bool
	Link        string
	LinkText    string
}

func (d accountPageData) LocaleCode() string { return d.Locale }

func (s *Server) publicCSRF(w http.ResponseWriter) string {
	nonce := randomNonce()
	http.SetCookie(w, &http.Cookie{
		Name: publicCSRFCookie, Value: s.signedValue(nonce), Path: "/",
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteLaxMode, MaxAge: 900,
	})
	return s.signedValue(nonce)
}

func (s *Server) verifyPublicCSRF(r *http.Request, submitted string) bool {
	cookie, err := r.Cookie(publicCSRFCookie)
	if err != nil || submitted == "" {
		return false
	}
	if _, ok := s.verifySignedValue(cookie.Value); !ok {
		return false
	}
	return subtleEqual(cookie.Value, submitted)
}

// registrationTarget resolves the tenant public self-registration creates accounts
// in. Self-registration is open only when that tenant is configured, exists, and
// verification mail can be delivered, so the sign-in page, the registration form
// and the account recovery flow share this one check.
func (s *Server) registrationTarget(ctx context.Context) (*store.Tenant, bool) {
	slug := strings.TrimSpace(s.cfg.RegistrationTenant)
	if s.mailer == nil || slug == "" {
		return nil, false
	}
	tenant, err := s.st.TenantBySlug(ctx, slug)
	if err != nil {
		return nil, false
	}
	return tenant, true
}

// registrationAvailable reports whether this deployment accepts self-registration.
func (s *Server) registrationAvailable(ctx context.Context) bool {
	_, ok := s.registrationTarget(ctx)
	return ok
}

func (s *Server) renderAccountPage(w http.ResponseWriter, r *http.Request, status int, name string, data accountPageData) {
	localizer := i18n.FromContext(r.Context())
	data.Locale = localizer.Locale()
	data.Title = localizer.T(data.Title)
	data.Message = localizer.T(data.Message)
	data.Error = localizer.T(data.Error)
	data.LinkText = localizer.T(data.LinkText)
	s.console.Render(w, status, name, data)
}

// renderAccountMessage answers the account-center flows that end on a notice
// page. Those pages carry no other navigation, so each one returns to sign-in.
func (s *Server) renderAccountMessage(w http.ResponseWriter, r *http.Request, status int, data accountPageData) {
	data.Link, data.LinkText = "/login", "返回登录"
	s.renderAccountPage(w, r, status, "message", data)
}

func (s *Server) registerPage(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.registrationTarget(r.Context())
	if !ok {
		s.renderRegistrationClosed(w, r)
		return
	}
	s.renderAccountPage(w, r, http.StatusOK, "register", accountPageData{
		Title: "创建账号", Tenant: tenant.Name, CSRF: s.publicCSRF(w),
	})
}

// renderRegistrationClosed answers every registration entry point when
// self-registration is not open, pointing visitors back at the sign-in page.
func (s *Server) renderRegistrationClosed(w http.ResponseWriter, r *http.Request) {
	s.renderAccountMessage(w, r, http.StatusNotFound, accountPageData{
		Title: "注册", Message: "当前部署未开放自助注册。",
	})
}

func (s *Server) registerSubmit(w http.ResponseWriter, r *http.Request) {
	tenant, ok := s.registrationTarget(r.Context())
	if !ok {
		s.renderRegistrationClosed(w, r)
		return
	}
	if !s.verifyPublicCSRF(r, r.PostFormValue("csrf")) {
		s.renderRegisterForm(w, r, tenant, http.StatusForbidden, "页面已过期，请重新打开。")
		return
	}
	if !s.allowRateLimit(w, r, "register:ip", s.clientIP(r), s.cfg.RateLimit.RegistrationPerIP) {
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	email := strings.TrimSpace(r.PostFormValue("email"))
	display := strings.TrimSpace(r.PostFormValue("display_name"))
	password := r.PostFormValue("password")
	if username == "" || email == "" || display == "" || password == "" {
		s.renderRegisterForm(w, r, tenant, http.StatusBadRequest, "所有字段均为必填。")
		return
	}
	if password != r.PostFormValue("confirm_password") {
		s.renderRegisterForm(w, r, tenant, http.StatusBadRequest, "两次输入的新密码不一致。")
		return
	}
	policy := s.passwordPolicy()
	if err := policy.Validate(r.Context(), auth.PasswordChange{
		New: password, Attributes: []string{username, email, display}, Now: s.now().UTC(), Breach: s.breach,
	}); err != nil {
		s.renderRegisterForm(w, r, tenant, http.StatusBadRequest, passwordPolicyMessage(err))
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	user := &store.User{
		ID: id.New(), TenantID: tenant.ID, Username: username, Email: email, DisplayName: display,
		Status: "pending", PasswordHash: hash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	role, err := s.st.RoleByKey(r.Context(), tenant.ID, "member")
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.CreateUser(r.Context(), user); err != nil {
			return err
		}
		if err := tx.CreateBinding(r.Context(), &store.Binding{
			ID: id.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
			SubjectKind: "user", SubjectID: user.ID, ScopeKind: "tenant", CreatedAt: now,
		}); err != nil {
			return err
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &tenant.ID, ActorType: "anonymous", ActorID: username,
			Action: "identity.registration.requested", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success",
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderRegisterForm(w, r, tenant, http.StatusConflict, "账号或邮箱已存在。")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	token, err := s.accountToken(r.Context(), tenant, user, "email_verification", 24*time.Hour)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	link := strings.TrimSuffix(s.cfg.Issuer.String(), "/") + "/verify-email?token=" + url.QueryEscape(token)
	if err := s.mailer.SendVerification(r.Context(), i18n.FromContext(r.Context()).Locale(), email, link); err != nil {
		s.log.ErrorContext(r.Context(), "send verification mail", "error", err)
		s.renderAccountMessage(w, r, http.StatusServiceUnavailable, accountPageData{Title: "创建账号", Message: "账号已创建，但验证邮件发送失败，请联系管理员。"})
		return
	}
	s.renderAccountMessage(w, r, http.StatusOK, accountPageData{Title: "检查邮箱", Message: "验证邮件已发送，请打开邮件中的链接完成注册。"})
}

// renderRegisterForm answers a rejected registration with the same page and keeps what
// the visitor already typed, so a duplicate name or weak password costs one correction.
func (s *Server) renderRegisterForm(w http.ResponseWriter, r *http.Request, tenant *store.Tenant, status int, message string) {
	s.renderAccountPage(w, r, status, "register", accountPageData{
		Title: "创建账号", Tenant: tenant.Name, Error: message, CSRF: s.publicCSRF(w),
		Username:    strings.TrimSpace(r.PostFormValue("username")),
		DisplayName: strings.TrimSpace(r.PostFormValue("display_name")),
		Email:       strings.TrimSpace(r.PostFormValue("email")),
	})
}

func (s *Server) verifyEmail(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		s.renderAccountMessage(w, r, http.StatusBadRequest, accountPageData{Title: "邮箱验证", Error: "缺少验证令牌。"})
		return
	}
	consumed, err := s.st.ConsumeAccountToken(r.Context(), "email_verification", hashToken(token), s.now().UTC())
	if err != nil {
		s.renderAccountMessage(w, r, http.StatusBadRequest, accountPageData{Title: "邮箱验证", Error: "验证链接无效或已过期。"})
		return
	}
	user, err := s.st.UserByID(r.Context(), consumed.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.SetUserStatus(r.Context(), user.ID, "active", now, nil); err != nil {
			return err
		}
		if err := tx.SetUserEmailVerified(r.Context(), user.ID, now); err != nil {
			return err
		}
		confirmation, err := tx.ConfirmPlatformIdentityEmail(r.Context(), user.ID, user.Email, now)
		if err != nil {
			return err
		}
		if err := s.publish(tx, events.KindUserCreated, events.AggregateUser, user.ID, &user.TenantID, events.UserCreated{
			UserID: user.ID, TenantID: user.TenantID, Username: user.Username, Email: user.Email, DisplayName: user.DisplayName,
		}); err != nil {
			return err
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: "anonymous", ActorID: user.Username,
			Action: "identity.email.verified", TargetType: "user", TargetID: user.ID.String(), Outcome: "success",
		}); err != nil {
			return err
		}
		if !confirmation.Changed {
			return nil
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: "anonymous", ActorID: user.Username,
			Action: "platform.identity.email.confirmed", TargetType: "platform_identity",
			TargetID: confirmation.CanonicalID.String(), Outcome: "success",
			Detail: map[string]any{
				"user_id": user.ID, "email": confirmation.Email,
				"merged_ids": confirmation.MergedIDs, "linked": confirmation.Linked,
				"moved_memberships": confirmation.MovedMemberships, "conflicts": confirmation.Conflicts,
			},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.renderAccountMessage(w, r, http.StatusOK, accountPageData{Title: "邮箱已验证", Message: "账号已激活，可以返回登录。"})
}

func (s *Server) accountToken(ctx context.Context, tenant *store.Tenant, user *store.User, kind string, ttl time.Duration) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	if err := s.st.CreateAccountToken(ctx, &store.AccountToken{
		ID: id.New(), TenantID: tenant.ID, UserID: user.ID, Kind: kind,
		TokenHash: hashToken(token), CreatedAt: now, ExpiresAt: now.Add(ttl),
	}); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Server) forgotPage(w http.ResponseWriter, r *http.Request) {
	s.renderAccountPage(w, r, http.StatusOK, "forgot", accountPageData{
		Title: "找回密码", CSRF: s.publicCSRF(w), Disabled: s.mailer == nil,
	})
}

func (s *Server) forgotSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.verifyPublicCSRF(r, r.PostFormValue("csrf")) {
		s.renderAccountPage(w, r, http.StatusForbidden, "forgot", accountPageData{Title: "找回密码", Error: "页面已过期，请重新打开。", CSRF: s.publicCSRF(w)})
		return
	}
	if !s.allowRateLimit(w, r, "forgot:ip", s.clientIP(r), s.cfg.RateLimit.ForgotPasswordPerIP) {
		return
	}
	email := strings.TrimSpace(r.PostFormValue("email"))
	if email != "" && !s.allowRateLimit(w, r, "forgot:email", email, s.cfg.RateLimit.ForgotPasswordPerEmail) {
		return
	}
	tenant, ok := s.registrationTarget(r.Context())
	if ok && email != "" {
		if user, err := s.st.UserByEmail(r.Context(), tenant.ID, email); err == nil && user.Status == "active" {
			_ = s.st.InvalidateAccountTokens(r.Context(), user.ID, "password_reset", s.now().UTC())
			if token, tokenErr := s.accountToken(r.Context(), tenant, user, "password_reset", time.Hour); tokenErr == nil {
				link := strings.TrimSuffix(s.cfg.Issuer.String(), "/") + "/reset-password?token=" + url.QueryEscape(token)
				if mailErr := s.mailer.SendPasswordReset(r.Context(), i18n.FromContext(r.Context()).Locale(), user.Email, link); mailErr != nil {
					s.log.ErrorContext(r.Context(), "send reset mail", "error", mailErr)
				}
			}
		}
	}
	s.renderAccountMessage(w, r, http.StatusOK, accountPageData{Title: "检查邮箱", Message: "如果该邮箱对应有效账号，重置邮件已经发送。"})
}

func (s *Server) resetPage(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		s.renderAccountMessage(w, r, http.StatusBadRequest, accountPageData{Title: "重置密码", Error: "缺少重置令牌。"})
		return
	}
	s.renderAccountPage(w, r, http.StatusOK, "reset", accountPageData{Title: "设置新密码", Token: token, CSRF: s.publicCSRF(w)})
}

func (s *Server) resetSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.verifyPublicCSRF(r, r.PostFormValue("csrf")) {
		s.renderAccountPage(w, r, http.StatusForbidden, "reset", accountPageData{Title: "设置新密码", Token: r.PostFormValue("token"), Error: "页面已过期，请重新打开。", CSRF: s.publicCSRF(w)})
		return
	}
	token := strings.TrimSpace(r.PostFormValue("token"))
	now := s.now().UTC()
	pending, err := s.st.AccountTokenByHash(r.Context(), "password_reset", hashToken(token), now)
	if err != nil {
		s.renderAccountMessage(w, r, http.StatusBadRequest, accountPageData{Title: "重置密码", Error: "重置链接无效或已过期。"})
		return
	}
	user, err := s.st.UserByID(r.Context(), pending.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	owner, identity, err := s.credentialOwnerFor(r.Context(), user)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	password := r.PostFormValue("password")
	if password != r.PostFormValue("confirm_password") {
		s.renderAccountPage(w, r, http.StatusBadRequest, "reset", accountPageData{Title: "设置新密码", Token: token, Error: "两次输入的新密码不一致", CSRF: s.publicCSRF(w)})
		return
	}
	history, err := s.st.PasswordHistory(r.Context(), owner.ID, s.cfg.Password.ReuseDepth+1)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	policy := s.passwordPolicy()
	if err := policy.Validate(r.Context(), auth.PasswordChange{
		New: password, Attributes: passwordAttributes(owner), History: history,
		ChangedAt: owner.PasswordUpdatedAt, Now: s.now().UTC(), Breach: s.breach,
	}); err != nil {
		s.renderAccountPage(w, r, http.StatusBadRequest, "reset", accountPageData{Title: "设置新密码", Token: token, Error: passwordPolicyMessage(err), CSRF: s.publicCSRF(w)})
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if _, err := s.st.ConsumeAccountToken(r.Context(), "password_reset", hashToken(token), now); err != nil {
		s.renderAccountMessage(w, r, http.StatusBadRequest, accountPageData{Title: "重置密码", Error: "重置链接已被使用。"})
		return
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.RecordPasswordChange(r.Context(), owner.ID, hash, now, s.cfg.Password.ReuseDepth); err != nil {
			return err
		}
		revokedSessions := 0
		if identity != nil {
			revoked, err := s.revokeCredentialSessions(r.Context(), tx, identity, uuid.Nil, "password_reset")
			if err != nil {
				return err
			}
			revokedSessions = len(revoked)
		} else {
			revoked, err := tx.RevokeUserSessions(r.Context(), user.TenantID, user.ID, "password_reset", now)
			if err != nil {
				return err
			}
			revokedSessions = len(revoked)
			if err := tx.RevokeRefreshByUser(r.Context(), user.TenantID, user.ID, "password_reset", now); err != nil {
				return err
			}
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: "anonymous", ActorID: user.Username,
			Action: "identity.password.reset", TargetType: "user", TargetID: user.ID.String(), Outcome: "success",
			Detail: loginCredentialDetail(credentialUserID(identity, owner), map[string]any{"revoked_sessions": revokedSessions}),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.renderAccountMessage(w, r, http.StatusOK, accountPageData{Title: "密码已更新", Message: "密码已更新，所有旧会话均已下线。可以返回登录。"})
}
