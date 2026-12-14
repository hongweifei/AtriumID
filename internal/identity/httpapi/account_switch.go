package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// crossTenantSSOEligible is the server-side decision to reuse an authenticated session for
// a client of another tenant. All inputs are verified facts; a missing link, inactive
// identity or account, stale authentication, or unmet target MFA policy returns false and
// the caller falls back to the normal tenant login.
func crossTenantSSOEligible(sessionTenantID, clientTenantID uuid.UUID, identityActive, targetActive, fresh, mfaSatisfied bool) bool {
	if sessionTenantID == clientTenantID {
		return false
	}
	return identityActive && targetActive && fresh && mfaSatisfied
}

type consoleAccountEntry struct {
	store.PlatformLinkedAccount
	Current     bool
	MFARequired bool
	Ready       bool
}

type consoleAccountsData struct {
	consoleView
	Identity *store.PlatformIdentity
	Accounts []consoleAccountEntry
}

func (s *Server) accountsPageData(ctx context.Context, state *consoleContext) (consoleAccountsData, error) {
	identity, err := s.platformIdentityForToken(ctx, state.Tenant.ID, state.User.ID)
	if err != nil {
		return consoleAccountsData{}, err
	}
	accounts, err := s.st.ActivePlatformLinkedAccounts(ctx, identity.ID)
	if err != nil {
		return consoleAccountsData{}, err
	}
	entries := make([]consoleAccountEntry, 0, len(accounts))
	for _, account := range accounts {
		decision, err := s.mfaDecision(ctx, account.TenantID, account.UserID, policy.LoginContext{})
		if err != nil {
			return consoleAccountsData{}, err
		}
		entries = append(entries, consoleAccountEntry{
			PlatformLinkedAccount: account,
			Current:               account.TenantID == state.Tenant.ID && account.UserID == state.User.ID,
			MFARequired:           decision.Required,
			Ready:                 mfaPolicySatisfied(decision, state.Session.AMR),
		})
	}
	view := s.newConsoleView(ctx, "切换账号", "accounts")
	return consoleAccountsData{consoleView: view, Identity: identity, Accounts: entries}, nil
}

func (s *Server) renderConsoleAccounts(w http.ResponseWriter, r *http.Request, state *consoleContext, status int, message string) {
	data, err := s.accountsPageData(r.Context(), state)
	if err != nil {
		if errors.Is(err, errPlatformIdentityMissing) || errors.Is(err, errPlatformIdentityInactive) {
			s.consoleForbidden(w, r, "平台身份不可用，无法切换账号")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Error = message
	s.renderConsole(w, status, "console_accounts", data)
}

func (s *Server) consoleAccounts(w http.ResponseWriter, r *http.Request) {
	state := consoleFrom(r.Context())
	data, err := s.accountsPageData(r.Context(), state)
	if err != nil {
		if errors.Is(err, errPlatformIdentityMissing) || errors.Is(err, errPlatformIdentityInactive) {
			s.consoleForbidden(w, r, "平台身份不可用，无法切换账号")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_accounts", data)
}

// consoleCSRFOnly enforces the console CSRF token without requiring a management
// permission, for account actions every signed-in console user may perform.
func (s *Server) consoleCSRFOnly(w http.ResponseWriter, r *http.Request, state *consoleContext) bool {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return false
	}
	if !s.verifyConsoleCSRF(state.Session.ID, r.PostFormValue("csrf")) {
		s.consoleForbidden(w, r, "表单校验失败，请刷新页面后重试。")
		return false
	}
	return true
}

func (s *Server) consoleSwitchAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleCSRFOnly(w, r, state) {
		return
	}
	tenantID, tenantErr := uuid.Parse(r.PostFormValue("tenant_id"))
	userID, userErr := uuid.Parse(r.PostFormValue("user_id"))
	if tenantErr != nil || userErr != nil {
		s.renderConsoleAccounts(w, r, state, http.StatusBadRequest, "目标账号标识无效")
		return
	}
	identity, err := s.platformIdentityForToken(ctx, state.Tenant.ID, state.User.ID)
	if err != nil {
		s.consoleForbidden(w, r, "平台身份不可用，无法切换账号")
		return
	}
	target, err := s.st.ActivePlatformLinkedAccount(ctx, identity.ID, tenantID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderConsoleAccounts(w, r, state, http.StatusForbidden, "目标账号不可用，或未关联到当前平台身份")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if target.TenantID == state.Tenant.ID && target.UserID == state.User.ID {
		http.Redirect(w, r, "/console/", http.StatusFound)
		return
	}
	satisfied, err := s.sessionMeetsMFAForUser(ctx, state.Session, target.TenantID, target.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !satisfied {
		s.renderConsoleAccounts(w, r, state, http.StatusForbidden, "目标租户要求多因素认证；请退出后使用该租户账号完成验证")
		return
	}
	targetPermissions, err := s.st.EffectivePermissions(ctx, target.TenantID, target.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	var created *store.Session
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		created, err = s.rotateTenantSession(ctx, tx, r, state.Session, target, "console", "tenant_switched")
		if err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &target.TenantID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "session.tenant_switched", TargetType: "session", TargetID: created.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"platform_identity_id": identity.ID.String(),
				"from_tenant_id":       state.Tenant.ID.String(),
				"from_user_id":         state.User.ID.String(),
				"to_tenant_id":         target.TenantID.String(),
				"to_user_id":           target.UserID.String(),
			},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, created, s.cfg.Session.IdleTTL)
	s.dispatchBackchannelLogout(ctx, state.Session)
	redirectTo := "/console/"
	notice := "已切换租户账号"
	if !consoleAccessible(targetPermissions) {
		redirectTo = "/console/accounts"
		notice = "已切换租户账号；该账号没有控制台管理权限"
	}
	consoleRedirect(w, r, redirectTo, notice)
}

// rotateTenantSession revokes the current tenant session and its refresh tokens, then
// creates a session for the target account with the same authentication strength and
// auth_time. It must run inside a transaction.
func (s *Server) rotateTenantSession(ctx context.Context, tx *store.Store, r *http.Request, current *store.Session, target *store.PlatformLinkedAccount, clientID, reason string) (*store.Session, error) {
	now := s.now().UTC()
	if err := tx.RevokeSession(ctx, current.ID, reason, now); err != nil {
		return nil, err
	}
	if err := tx.RevokeRefreshBySession(ctx, current.ID, reason, now); err != nil {
		return nil, err
	}
	user := &store.User{ID: target.UserID, TenantID: target.TenantID}
	return s.newSessionAt(ctx, tx, user, clientID, current.AMR, current.ACR, current.AuthTime, r)
}

// linkedTenantSSO reuses the current authenticated session for a client of another tenant
// when a linked active account exists and its MFA policy is satisfied. It returns
// switched=false for an ordinary login fallback.
func (s *Server) linkedTenantSSO(ctx context.Context, r *http.Request, current *store.Session, client *store.Client, fresh bool) (*store.Session, bool, error) {
	identity, err := s.st.PlatformIdentityForUser(ctx, current.TenantID, current.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if identity.Status != "active" {
		return nil, false, errPlatformIdentityInactive
	}
	currentUser, err := s.st.UserByID(ctx, current.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if currentUser.TenantID != current.TenantID || currentUser.Status != "active" {
		return nil, false, nil
	}
	target, err := s.st.ActivePlatformLinkedAccountForTenant(ctx, identity.ID, client.TenantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, nil
		}
		return nil, false, err
	}
	mfaSatisfied, err := s.sessionMeetsMFAForUser(ctx, current, target.TenantID, target.UserID)
	if err != nil {
		return nil, false, err
	}
	if !crossTenantSSOEligible(current.TenantID, client.TenantID, identity.Status == "active", true, fresh, mfaSatisfied) {
		return nil, false, nil
	}
	var created *store.Session
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		created, err = s.rotateTenantSession(ctx, tx, r, current, target, client.ClientID, "tenant_sso")
		if err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &target.TenantID, ActorType: "user", ActorID: current.UserID.String(),
			Action: "session.tenant_sso", TargetType: "session", TargetID: created.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"platform_identity_id": identity.ID.String(),
				"from_tenant_id":       current.TenantID.String(),
				"from_user_id":         current.UserID.String(),
				"to_tenant_id":         target.TenantID.String(),
				"to_user_id":           target.UserID.String(),
				"client_id":            client.ClientID,
			},
		})
	})
	if err != nil {
		return nil, false, err
	}
	s.dispatchBackchannelLogout(ctx, current)
	return created, true, nil
}
