package httpapi

import (
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/detect"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// parseSelfServiceForm accepts both URL-encoded forms and browser FormData
// multipart submissions. net/http's ParseForm does not read multipart bodies.
func parseSelfServiceForm(r *http.Request) error {
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		return r.ParseMultipartForm(1 << 20)
	}
	return r.ParseForm()
}

// selfServiceGuard protects every state-changing self-service call with the page token.
// The page's scripts send it as a header, its forms as a field, so one guard covers both.
func (s *Server) selfServiceGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := parseSelfServiceForm(r); err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
			return
		}
		token := r.PostFormValue("csrf")
		if token == "" {
			token = r.Header.Get("X-CSRF-Token")
		}
		if !s.verifyPublicCSRF(r, token) {
			platform.WriteProblem(w, r, http.StatusForbidden, "page_expired", "页面已过期，请刷新后重试")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) passwordPolicy() auth.PasswordPolicy {
	return auth.PasswordPolicy{
		MinLength:  s.cfg.Password.MinLength,
		MaxLength:  s.cfg.Password.MaxLength,
		ReuseDepth: s.cfg.Password.ReuseDepth,
		MaxAge:     s.cfg.Password.MaxAge,
		MinClasses: s.cfg.Password.MinClasses,
	}
}

func passwordAttributes(user *store.User) []string {
	attributes := []string{user.Username, user.Email, user.DisplayName}
	if index := strings.IndexByte(user.Email, '@'); index > 0 {
		attributes = append(attributes, user.Email[:index])
	}
	return attributes
}

func (s *Server) selfServicePage(w http.ResponseWriter, r *http.Request) {
	session, err := s.currentSession(r)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if session == nil {
		s.renderAccountPage(w, r, http.StatusUnauthorized, "message", accountPageData{
			Title:   "需要先登录",
			Message: "账号自助服务需要登录后使用。请先通过你使用的应用完成登录，再打开此页面。",
		})
		return
	}
	if _, ok := s.resolveSession(w, r, session); !ok {
		return
	}
	ctx := r.Context()
	user, owner, _, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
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
	remaining, err := s.st.CountRecoveryCodes(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissions, err := s.st.EffectivePermissions(ctx, session.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	localizer := i18n.FromContext(ctx)
	data := selfServiceData{
		Locale:            localizer.Locale(),
		Title:             localizer.T("账号自助服务"),
		Notice:            localizer.T(r.URL.Query().Get("notice")),
		CSRF:              s.publicCSRF(w),
		Username:          user.Username,
		DisplayName:       user.DisplayName,
		Email:             user.Email,
		LocalePreference:  user.Locale,
		Locales:           s.supportedLocales(),
		TOTPEnabled:       hasTOTP,
		RecoveryCodes:     remaining,
		Passkeys:          credentials,
		PasswordChanged:   owner.PasswordUpdatedAt,
		SharedCredential:  sharedCredential(user, owner),
		CredentialOwner:   owner.Username,
		ConsoleAccessible: consoleAccessible(permissions),
	}
	s.console.Render(w, http.StatusOK, "selfservice", data)
}

type selfServiceData struct {
	Locale           string
	Title            string
	Notice           string
	CSRF             string
	Username         string
	DisplayName      string
	Email            string
	LocalePreference string
	Locales          []i18n.Locale
	TOTPEnabled      bool
	RecoveryCodes    int
	Passkeys         []store.WebAuthnCredential
	PasswordChanged  time.Time
	// SharedCredential reports that this tenant account authenticates with another linked
	// account's password and MFA factors; the page must say so before any change.
	SharedCredential bool
	CredentialOwner  string
	// ConsoleAccessible reports whether the account holds management permissions,
	// which alone justify offering the console entry from the self-service page.
	ConsoleAccessible bool
}

func (d selfServiceData) LocaleCode() string { return d.Locale }

func (s *Server) selfServiceLocale(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	locale := strings.TrimSpace(r.PostFormValue("locale"))
	if locale != "" && !s.i18n.Bundle.Supports(locale) {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "不支持的语言")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, session.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateUserLocale(ctx, user.ID, locale, now); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: "user", ActorID: user.ID.String(),
			Action: "selfservice.locale.changed", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"locale": locale},
		})
	}); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setLocaleCookie(w, locale)
	http.Redirect(w, r, "/self-service/?notice="+url.QueryEscape("语言偏好已保存"), http.StatusFound)
}

func (s *Server) selfServiceLoginHistory(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	authEntries, err := s.st.QueryAudit(r.Context(), store.AuditFilter{
		TenantID: &session.TenantID, ActorID: session.UserID.String(), ActionPrefix: "auth.login", Limit: 50,
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleEntries, err := s.st.QueryAudit(r.Context(), store.AuditFilter{
		TenantID: &session.TenantID, ActorID: session.UserID.String(), ActionPrefix: "console.login", Limit: 50,
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	entries := append(authEntries, consoleEntries...)
	sort.Slice(entries, func(i, j int) bool { return entries[i].OccurredAt.After(entries[j].OccurredAt) })
	if len(entries) > 50 {
		entries = entries[:50]
	}
	localizer := i18n.FromContext(r.Context())
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, map[string]any{
			"occurred_at":  entry.OccurredAt,
			"action":       entry.Action,
			"action_name":  console.ActionName(localizer, entry.Action),
			"outcome":      entry.Outcome,
			"outcome_name": console.OutcomeName(localizer, entry.Outcome),
			"source_ip":    entry.SourceIP,
			"detail":       entry.Detail,
		})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"entries": out})
}

func (s *Server) selfServicePassword(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	current := r.PostFormValue("current_password")
	next := r.PostFormValue("new_password")
	if next != r.PostFormValue("confirm_password") {
		platform.WriteProblem(w, r, http.StatusBadRequest, "password_mismatch", "两次输入的新密码不一致")
		return
	}
	matches, err := auth.VerifyPassword(owner.PasswordHash, current)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "当前密码不正确")
		return
	}
	history, err := s.st.PasswordHistory(ctx, owner.ID, s.cfg.Password.ReuseDepth+1)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	policy := s.passwordPolicy()
	if err := policy.Validate(ctx, auth.PasswordChange{
		New:        next,
		Attributes: passwordAttributes(owner),
		History:    history,
		ChangedAt:  owner.PasswordUpdatedAt,
		Now:        s.now().UTC(),
		Breach:     s.breach,
	}); err != nil {
		status := http.StatusBadRequest
		if err == auth.ErrPasswordBreached {
			status = http.StatusUnprocessableEntity
		}
		platform.WriteProblem(w, r, status, "password_policy", passwordPolicyMessage(err))
		return
	}
	hash, err := auth.HashPassword(next)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	credentialID := credentialUserID(identity, owner)
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RecordPasswordChange(ctx, owner.ID, hash, now, s.cfg.Password.ReuseDepth); err != nil {
			return err
		}
		revokedSessions := 0
		if identity != nil {
			revoked, err := s.revokeCredentialSessions(ctx, tx, identity, session.ID, "password_changed")
			if err != nil {
				return err
			}
			revokedSessions = len(revoked)
		} else {
			revoked, err := tx.RevokeOtherSessions(ctx, user.TenantID, user.ID, session.ID, "password_changed", now)
			if err != nil {
				return err
			}
			revokedSessions = len(revoked)
			for _, id := range revoked {
				if err := s.publish(tx, events.KindSessionRevoked, events.AggregateSession, id, &user.TenantID, events.SessionRevoked{
					SessionID: id, UserID: user.ID, TenantID: user.TenantID, Reason: "password_changed",
				}); err != nil {
					return err
				}
			}
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "selfservice.password.changed",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialID, map[string]any{"revoked_sessions": revokedSessions}),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "changed", "revoked_sessions": true})
}

func (s *Server) selfServiceMFAStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	_, owner, _, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	factor, err := s.st.TOTPFactor(ctx, owner.ID)
	hasTOTP := err == nil && factor.ConfirmedAt != nil
	if err != nil && err != store.ErrNotFound {
		platform.InternalError(w, r, s.log, err)
		return
	}
	remaining, err := s.st.CountRecoveryCodes(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	credentials, err := s.st.WebAuthnCredentials(ctx, owner.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	passkeys := make([]map[string]any, 0, len(credentials))
	for _, credential := range credentials {
		passkeys = append(passkeys, map[string]any{
			"id":           credential.ID,
			"name":         credential.Name,
			"created_at":   credential.CreatedAt,
			"last_used_at": credential.LastUsedAt,
		})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"totp_enabled":             hasTOTP,
		"recovery_codes_remaining": remaining,
		"passkeys":                 passkeys,
	})
}

func (s *Server) selfServiceTOTPBegin(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	_, owner, _, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if factor, err := s.st.TOTPFactor(ctx, owner.ID); err == nil && factor.ConfirmedAt != nil {
		matches, err := auth.VerifyPassword(owner.PasswordHash, r.PostFormValue("password"))
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !matches {
			platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "重新绑定动态验证码需要校验密码")
			return
		}
	} else if err != nil && err != store.ErrNotFound {
		platform.InternalError(w, r, s.log, err)
		return
	}
	secret, uri, err := s.totp.NewSecret(owner.Email)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	sealed, err := s.fields.Seal([]byte(secret), []byte(owner.ID.String()))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.st.UpsertTOTP(ctx, owner.ID, sealed, s.now().UTC()); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"secret": secret, "otpauth_uri": uri})
}

func (s *Server) selfServiceTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	factor, err := s.st.TOTPFactor(ctx, owner.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_request", "尚未开始绑定动态验证码")
		return
	}
	secret, err := s.fields.Open(factor.SecretCiphertext, []byte(owner.ID.String()))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	step, err := s.totp.Validate(string(secret), strings.TrimSpace(r.PostFormValue("code")), s.now().UTC(), 0)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_grant", "验证码不正确")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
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
			Detail:     loginCredentialDetail(credentialUserID(identity, owner), nil),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "enrolled"})
}

func (s *Server) selfServiceTOTPDelete(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	matches, err := auth.VerifyPassword(owner.PasswordHash, r.PostFormValue("password"))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "密码不正确")
		return
	}
	factor, factorErr := s.st.TOTPFactor(ctx, owner.ID)
	if factorErr != nil && factorErr != store.ErrNotFound {
		platform.InternalError(w, r, s.log, factorErr)
		return
	}
	if factorErr == nil && factor.ConfirmedAt != nil {
		if _, err := s.verifySecondFactor(ctx, owner.ID, factor, strings.TrimSpace(r.PostFormValue("otp"))); err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "动态验证码不正确")
			return
		}
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteTOTP(ctx, owner.ID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "mfa.totp.removed",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialUserID(identity, owner), nil),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}

func (s *Server) selfServiceRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	user, owner, identity, err := s.credentialOwnerForSession(ctx, session)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	matches, err := auth.VerifyPassword(owner.PasswordHash, r.PostFormValue("password"))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !matches {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_grant", "密码不正确")
		return
	}
	codes, hashes, err := auth.GenerateRecoveryCodes()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if _, err := tx.ReplaceRecoveryCodes(ctx, owner.ID, hashes); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "mfa.recovery_codes.regenerated",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "success",
			Detail:     loginCredentialDetail(credentialUserID(identity, owner), map[string]any{"count": len(codes)}),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"codes": codes})
}

func (s *Server) selfServiceRecoveryRequest(w http.ResponseWriter, r *http.Request) {
	session, ok := s.requireSession(w, r)
	if !ok {
		return
	}
	if err := parseSelfServiceForm(r); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, session.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	reason := strings.TrimSpace(r.PostFormValue("reason"))
	if len(reason) > 2000 {
		reason = reason[:2000]
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "selfservice.recovery.requested",
			TargetType: "user",
			TargetID:   user.Username,
			Outcome:    "success",
			Detail:     map[string]any{"reason": reason},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.detect.Alert(ctx, detect.Signal{
		Kind: "account_recovery_requested", Severity: "notice", TenantID: user.TenantID,
		UserID: user.ID, Username: user.Username, IP: s.clientIP(r),
		DetectedAt: s.now().UTC(), Detail: reason,
	}); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}
