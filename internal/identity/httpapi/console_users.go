package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/aggregate"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

type consoleUsersData struct {
	consoleView
	Users       []store.User
	Query       string
	Status      string
	Page        int
	PageSize    int
	Total       int
	PageCount   int
	PrevURL     string
	NextURL     string
	NewUsername string
	NewPassword string
	Units       []store.OrgUnit
	Roles       []store.Role
}

type consoleUserData struct {
	consoleView
	Target         *store.User
	AllUnits       []store.OrgUnit
	UserUnits      []store.OrgUnit
	UserUnitIDs    []string
	PrimaryOrgUnit string
	Groups         []store.Group
	Bindings       []store.Binding
	Perms          []string
	Sessions       []store.Session
	Roles          []store.Role
	Platform       *store.PlatformIdentity
	Audit          []store.AuditEntry
}

func (s *Server) consoleForbidden(w http.ResponseWriter, r *http.Request, detail string) {
	s.consoleForbiddenf(w, r, "%s", detail)
}

func (s *Server) consoleForbiddenf(w http.ResponseWriter, r *http.Request, format string, args ...any) {
	localizer := i18n.FromContext(r.Context())
	view := s.newConsoleView(r.Context(), "权限不足", "")
	view.Error = localizer.Tf(format, args...)
	s.renderConsole(w, http.StatusForbidden, "console_message", view)
}

// consoleFormRejected answers a rejected form with what was wrong and the way back to
// the page it came from. Input problems are never reported as permissions problems.
func (s *Server) consoleFormRejected(w http.ResponseWriter, r *http.Request, message string) {
	ctx := r.Context()
	localizer := i18n.FromContext(ctx)
	view := s.newConsoleView(ctx, "请求无法继续", "")
	view.Error = localizer.T(message)
	view.Link = consoleFormBackPath(r.URL.Path)
	view.LinkText = localizer.T("返回修改")
	s.renderConsole(w, http.StatusBadRequest, "console_message", view)
}

// consoleFormBackPath maps a mutation route to the page that renders its form.
func consoleFormBackPath(path string) string {
	switch {
	case strings.HasPrefix(path, "/console/clients"):
		return "/console/clients"
	case strings.HasPrefix(path, "/console/users/"):
		return path[:strings.LastIndex(path, "/")]
	case strings.HasPrefix(path, "/console/org-units"), strings.HasPrefix(path, "/console/groups"):
		return "/console/directory"
	case strings.HasPrefix(path, "/console/spaces"):
		return "/console/spaces"
	case strings.HasPrefix(path, "/console/policies"):
		return "/console/policies"
	case strings.HasPrefix(path, "/console/branding"):
		return "/console/branding"
	case strings.HasPrefix(path, "/console/archive"):
		return "/console/archive"
	case strings.HasPrefix(path, "/console/roles"):
		return "/console/roles"
	case strings.HasPrefix(path, "/console/saml"):
		return "/console/saml"
	default:
		return "/console/"
	}
}

// consoleMutation enforces permission, multi-factor strength and the CSRF token.
func (s *Server) consoleMutation(w http.ResponseWriter, r *http.Request, state *consoleContext, permission string) bool {
	if !state.Permissions.Has(permission) {
		s.consoleForbiddenf(w, r, "缺少权限 %s", permission)
		return false
	}
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return false
	}
	if !s.verifyConsoleCSRF(state.Session.ID, r.PostFormValue("csrf")) {
		s.consoleForbidden(w, r, "表单校验失败，请刷新页面后重试。")
		return false
	}
	if !s.consoleMutationsAllowed(r.Context(), state) {
		view := s.newConsoleView(r.Context(), "需要多因素认证", "")
		view.Error = i18n.FromContext(r.Context()).T("租户策略要求多因素认证。请先在自助服务中绑定动态验证码，重新登录后再执行修改操作。")
		s.renderConsole(w, http.StatusForbidden, "console_message", view)
		return false
	}
	return true
}

func consoleRedirect(w http.ResponseWriter, r *http.Request, target, notice string) {
	if notice != "" {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		target += separator + "notice=" + url.QueryEscape(notice)
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s *Server) usersPageData(ctx context.Context, state *consoleContext, query, status string, page int) (consoleUsersData, error) {
	filters := url.Values{}
	if query != "" {
		filters.Set("q", query)
	}
	if status != "" {
		filters.Set("status", status)
	}
	users, pager, err := loadConsolePage("/console/users", filters, page, consoleUsersPageSize,
		func(limit, offset int) ([]store.User, int, error) {
			return s.st.SearchUsersPage(ctx, state.Tenant.ID, query, status, limit, offset)
		})
	if err != nil {
		return consoleUsersData{}, err
	}
	units, err := s.st.ListOrgUnits(ctx, state.Tenant.ID)
	if err != nil {
		return consoleUsersData{}, err
	}
	roles, err := s.st.ListRoles(ctx, state.Tenant.ID)
	if err != nil {
		return consoleUsersData{}, err
	}
	view := s.newConsoleView(ctx, "用户", "users")
	return consoleUsersData{
		consoleView: view, Users: users, Query: query, Status: status,
		Page: pager.Page, PageSize: pager.PageSize, Total: pager.Total, PageCount: pager.PageCount,
		PrevURL: pager.PrevURL, NextURL: pager.NextURL, Units: units, Roles: roles,
	}, nil
}

func (s *Server) consoleUsers(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := parseListFilter(r.URL.Query().Get("status"), consoleUserStatuses...)
	page := parsePageParam(r.URL.Query().Get("page"))
	data, err := s.usersPageData(ctx, state, query, status, page)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_users", data)
}

func (s *Server) consoleCreateUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.user.create") {
		return
	}
	username := strings.TrimSpace(r.PostFormValue("username"))
	display := strings.TrimSpace(r.PostFormValue("display_name"))
	email := strings.TrimSpace(r.PostFormValue("email"))
	password := r.PostFormValue("password")
	if username == "" || display == "" || email == "" {
		s.renderConsoleFormError(w, r, "console_users", "账号、姓名、邮箱均为必填", func(view *consoleUsersData) {
			view.NewUsername = username
		})
		return
	}
	policySet := s.passwordPolicy()
	attributes := []string{username, email, display}
	if password == "" {
		generated, err := auth.GeneratePassword(policySet, attributes)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		password = generated
	} else if err := policySet.Validate(ctx, auth.PasswordChange{
		New: password, Attributes: attributes, Now: s.now().UTC(), Breach: s.breach,
	}); err != nil {
		s.renderConsoleFormError(w, r, "console_users", i18n.FromContext(r.Context()).Tf("初始口令不符合策略：%s", err), func(view *consoleUsersData) {
			view.NewUsername = username
		})
		return
	}
	hash, err := auth.HashPassword(password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	user := &store.User{
		ID: id.New(), TenantID: state.Tenant.ID, Username: username, Email: email,
		DisplayName: display, Status: "active", PasswordHash: hash,
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	var orgUnit *store.OrgUnit
	if raw := r.PostFormValue("org_unit"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			s.renderConsoleFormError(w, r, "console_users", "组织单元标识无效", nil)
			return
		}
		orgUnit, err = s.st.OrgUnitByID(ctx, state.Tenant.ID, id)
		if err != nil {
			s.renderConsoleFormError(w, r, "console_users", "组织单元不存在", nil)
			return
		}
	}
	var role *store.Role
	var rolePermissions policy.PermissionSet
	if key := r.PostFormValue("role"); key != "" {
		role, err = s.st.RoleByKey(ctx, state.Tenant.ID, key)
		if err != nil {
			s.renderConsoleFormError(w, r, "console_users", "角色不存在", nil)
			return
		}
		rolePermissions, err = s.st.RolePermissions(ctx, role.ID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if err := s.consoleGrantCheck(ctx, state, policy.ScopeTenant, nil, role, rolePermissions); err != nil {
			s.consoleForbidden(w, r, err.Error())
			return
		}
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateUser(ctx, user); err != nil {
			return err
		}
		if orgUnit != nil {
			if err := tx.AddMembership(ctx, user.ID, orgUnit.ID, true, now); err != nil {
				return err
			}
		}
		if role != nil {
			if err := tx.CreateBinding(ctx, &store.Binding{
				ID: id.New(), TenantID: state.Tenant.ID, RoleID: role.ID, RoleKey: role.Key,
				SubjectKind: "user", SubjectID: user.ID, ScopeKind: policy.ScopeTenant, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.user.created", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"username": username, "role": roleKey(role)},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserCreated, events.AggregateUser, user.ID, &state.Tenant.ID, events.UserCreated{
			UserID: user.ID, TenantID: state.Tenant.ID, Username: user.Username,
			Email: user.Email, DisplayName: user.DisplayName,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderConsoleFormError(w, r, "console_users", "账号或邮箱已存在", nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.usersPageData(ctx, state, username, "", 1)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.NewUsername = username
	data.NewPassword = password
	s.renderConsole(w, http.StatusCreated, "console_users", data)
}

func roleKey(role *store.Role) string {
	if role == nil {
		return ""
	}
	return role.Key
}

func (s *Server) renderConsoleFormError(w http.ResponseWriter, r *http.Request, templateName, message string, decorate func(*consoleUsersData)) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	view := s.newConsoleView(ctx, "用户", "users")
	view.Error = i18n.FromContext(ctx).T(message)
	data := consoleUsersData{consoleView: view}
	if state != nil {
		if pageData, err := s.usersPageData(ctx, state, "", "", 1); err == nil {
			data = pageData
			data.Error = view.Error
		}
	}
	if decorate != nil {
		decorate(&data)
	}
	s.renderConsole(w, http.StatusBadRequest, templateName, data)
}

func (s *Server) consoleUser(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	data, err := s.userPageData(ctx, state, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_user", data)
}

// userPageData loads everything the user detail page renders.
func (s *Server) userPageData(ctx context.Context, state *consoleContext, targetID uuid.UUID) (consoleUserData, error) {
	account, err := aggregate.LoadUser(ctx, s.st, state.Tenant.ID, targetID, 10)
	if err != nil {
		return consoleUserData{}, err
	}
	units, err := s.st.ListOrgUnits(ctx, state.Tenant.ID)
	if err != nil {
		return consoleUserData{}, err
	}
	roles, err := s.st.ListRoles(ctx, state.Tenant.ID)
	if err != nil {
		return consoleUserData{}, err
	}
	unitIDs := make([]string, 0, len(account.OrgUnits))
	for _, unit := range account.OrgUnits {
		unitIDs = append(unitIDs, unit.ID.String())
	}
	primary := ""
	if account.PrimaryOrgUnit != nil {
		primary = account.PrimaryOrgUnit.String()
	}
	return consoleUserData{
		consoleView: s.newConsoleView(ctx, account.Account.Username, "users"),
		Target:      &account.Account, AllUnits: units, UserUnits: account.OrgUnits, UserUnitIDs: unitIDs,
		PrimaryOrgUnit: primary, Groups: account.Groups, Bindings: account.Bindings,
		Perms: account.Permissions, Sessions: account.Sessions, Roles: roles,
		Platform: account.Platform, Audit: account.Audit,
	}, nil
}

// consoleUserProfile rewrites the directory attributes of an existing account.
func (s *Server) consoleUserProfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.user.modify") {
		return
	}
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	target, err := s.st.UserByID(ctx, targetID)
	if err != nil || target.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "用户不存在")
		return
	}
	if target.Status == "archived" {
		s.renderUserError(w, r, state, targetID, "已归档账号不能修改资料")
		return
	}
	username, err := normalizeAccountName(r.PostFormValue("username"), "账号")
	if err != nil {
		s.renderUserError(w, r, state, targetID, err.Error())
		return
	}
	display := strings.TrimSpace(r.PostFormValue("display_name"))
	if display == "" {
		s.renderUserError(w, r, state, targetID, "姓名不能为空")
		return
	}
	email, err := normalizeAccountEmail(r.PostFormValue("email"))
	if err != nil {
		s.renderUserError(w, r, state, targetID, err.Error())
		return
	}
	if username == target.Username && email == target.Email && display == target.DisplayName {
		consoleRedirect(w, r, "/console/users/"+target.ID.String(), i18n.FromContext(ctx).T("资料未变化"))
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateUserProfile(ctx, target.ID, username, email, display, now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.user.profile.updated", TargetType: "user", TargetID: target.ID.String(),
			Outcome: "success",
			Detail:  map[string]any{"username": username, "email": email, "display_name": display},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserProfileUpdated, events.AggregateUser, target.ID, &state.Tenant.ID, events.UserProfileUpdated{
			UserID: target.ID, TenantID: state.Tenant.ID, DisplayName: display,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderUserError(w, r, state, targetID, "账号或邮箱已被占用")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/users/"+target.ID.String(), i18n.FromContext(ctx).T("资料已更新"))
}

// renderUserError answers a rejected user-detail form with the page the operator
// submitted from so the alert lands next to the fields.
func (s *Server) renderUserError(w http.ResponseWriter, r *http.Request, state *consoleContext, targetID uuid.UUID, message string) {
	ctx := r.Context()
	data, err := s.userPageData(ctx, state, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Error = i18n.FromContext(ctx).T(message)
	s.renderConsole(w, http.StatusBadRequest, "console_user", data)
}

func (s *Server) consoleGrantCheck(ctx context.Context, state *consoleContext, scopeKind string, scopeID *uuid.UUID, role *store.Role, permissions policy.PermissionSet) error {
	actor, err := s.st.EffectivePermissionsInScope(ctx, state.Tenant.ID, state.User.ID, scopeKind, scopeID)
	if err != nil {
		return err
	}
	return policy.AuthorizeGrant(policy.GrantRequest{
		Actor: actor, ActorIsPlatformAdmin: actor.Has("platform.role.bind"),
		Role: policy.RoleDescriptor{Key: role.Key, PlatformManaged: role.PlatformManaged, Permissions: permissions},
	})
}

func (s *Server) consoleUserStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	status := ""
	switch r.PostFormValue("status") {
	case "active":
		status = "active"
	case "disabled":
		status = "disabled"
	case "archived":
		status = "archived"
	default:
		s.consoleFormRejected(w, r, "不支持的账号状态")
		return
	}
	permission := "identity.user.modify"
	switch status {
	case "disabled":
		permission = "identity.user.disable"
	case "archived":
		permission = "identity.user.archive"
	}
	if !s.consoleMutation(w, r, state, permission) {
		return
	}
	target, err := s.st.UserByID(ctx, targetID)
	if err != nil || target.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "用户不存在")
		return
	}
	now := s.now().UTC()
	var purgeAfter *time.Time
	if status == "archived" {
		deadline := now.Add(s.cfg.ArchivePurgeAfter)
		purgeAfter = &deadline
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetUserStatus(ctx, target.ID, status, now, purgeAfter); err != nil {
			return err
		}
		if status != "active" {
			if _, err := tx.RevokeUserSessions(ctx, state.Tenant.ID, target.ID, status, now); err != nil {
				return err
			}
			if err := tx.RevokeRefreshByUser(ctx, state.Tenant.ID, target.ID, status, now); err != nil {
				return err
			}
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "user." + status, TargetType: "user", TargetID: target.ID.String(),
			Outcome: "success", Detail: map[string]any{"status": status},
		}); err != nil {
			return err
		}
		kind := events.KindUserDisabled
		if status == "archived" {
			kind = events.KindUserArchived
		}
		if status == "active" {
			return nil
		}
		return s.publish(tx, kind, events.AggregateUser, target.ID, &state.Tenant.ID, events.UserLifecycle{
			UserID: target.ID, TenantID: state.Tenant.ID, OccurredAt: now, Reason: "console",
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/users/"+target.ID.String(), i18n.FromContext(r.Context()).Tf("账号状态已更新为 %s", status))
}

func (s *Server) consoleUserRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	if !s.consoleMutation(w, r, state, "identity.user.role.assign") {
		return
	}
	target, err := s.st.UserByID(ctx, targetID)
	if err != nil || target.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "用户不存在")
		return
	}
	roleKey := strings.TrimSpace(r.PostFormValue("role_key"))
	scopeKind := r.PostFormValue("scope_kind")
	if scopeKind == "" {
		scopeKind = policy.ScopeTenant
	}
	var scopeID *uuid.UUID
	switch scopeKind {
	case policy.ScopeTenant:
	case policy.ScopeOrgUnit:
		raw := r.PostFormValue("scope_id")
		id, err := uuid.Parse(raw)
		if err != nil {
			s.consoleFormRejected(w, r, "选择组织单元作为范围")
			return
		}
		if _, err := s.st.OrgUnitByID(ctx, state.Tenant.ID, id); err != nil {
			s.consoleFormRejected(w, r, "组织单元不存在")
			return
		}
		scopeID = &id
	default:
		s.consoleFormRejected(w, r, "范围只能是租户或组织单元")
		return
	}
	role, err := s.st.RoleByKey(ctx, state.Tenant.ID, roleKey)
	if err != nil {
		s.consoleFormRejected(w, r, "角色不存在")
		return
	}
	permissions, err := s.st.RolePermissions(ctx, role.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.consoleGrantCheck(ctx, state, scopeKind, scopeID, role, permissions); err != nil {
		s.consoleForbidden(w, r, err.Error())
		return
	}
	now := s.now().UTC()
	binding := &store.Binding{
		ID: id.New(), TenantID: state.Tenant.ID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: target.ID, ScopeKind: scopeKind, ScopeID: scopeID,
		GrantedBy: &state.User.ID, CreatedAt: now,
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateBinding(ctx, binding); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.assigned", TargetType: "user", TargetID: target.ID.String(),
			Outcome: "success", Detail: map[string]any{"role": role.Key, "scope": scopeKind, "scope_id": scopeID},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleBindingCreated, events.AggregateRoleBinding, binding.ID, &state.Tenant.ID, events.RoleBindingChanged{
			BindingID: binding.ID, TenantID: state.Tenant.ID, RoleKey: role.Key,
			SubjectKind: "user", SubjectID: target.ID, ScopeKind: scopeKind, ScopeID: scopeID,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/users/"+target.ID.String(), "角色已分配")
}

// consoleUserRoleRevoke withdraws one role binding from a user. The console creates
// bindings, so it also has to be able to take them back; the management API exposes the
// same operation as DELETE /admin/v1/users/{userID}/roles/{bindingID}.
func (s *Server) consoleUserRoleRevoke(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	bindingID, err := uuid.Parse(chi.URLParam(r, "bindingID"))
	if err != nil {
		s.consoleFormRejected(w, r, "角色绑定标识无效")
		return
	}
	if !s.consoleMutation(w, r, state, "identity.user.role.assign") {
		return
	}
	target, err := s.st.UserByID(ctx, targetID)
	if err != nil || target.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "用户不存在")
		return
	}
	bindings, err := s.st.BindingsForUser(ctx, state.Tenant.ID, target.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	var binding *store.Binding
	for index := range bindings {
		if bindings[index].ID == bindingID {
			binding = &bindings[index]
			break
		}
	}
	if binding == nil || binding.SubjectKind != "user" || binding.SubjectID != target.ID {
		s.consoleFormRejected(w, r, "角色绑定不存在")
		return
	}
	role, permissions, err := s.roleForGrant(w, r, state.Tenant.ID, binding.RoleKey)
	if err != nil {
		return
	}
	if err := s.consoleGrantCheck(ctx, state, binding.ScopeKind, binding.ScopeID, role, permissions); err != nil {
		s.consoleForbidden(w, r, err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteBinding(ctx, bindingID); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.revoked", TargetType: "user", TargetID: target.ID.String(),
			Outcome: "success", Detail: map[string]any{"role": binding.RoleKey, "binding_id": bindingID},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleBindingRemoved, events.AggregateRoleBinding, bindingID, &state.Tenant.ID, events.RoleBindingChanged{
			BindingID: bindingID, TenantID: state.Tenant.ID, RoleKey: binding.RoleKey,
			SubjectKind: "user", SubjectID: target.ID, ScopeKind: binding.ScopeKind, ScopeID: binding.ScopeID,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/users/"+target.ID.String(), "角色已撤销")
}

func (s *Server) consoleUserMemberships(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	targetID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		s.consoleFormRejected(w, r, "用户标识无效")
		return
	}
	if !s.consoleMutation(w, r, state, "identity.user.modify") {
		return
	}
	target, err := s.st.UserByID(ctx, targetID)
	if err != nil || target.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "用户不存在")
		return
	}
	var unitIDs []uuid.UUID
	for _, raw := range r.PostForm["units"] {
		id, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		if _, err := s.st.OrgUnitByID(ctx, state.Tenant.ID, id); err != nil {
			s.consoleFormRejected(w, r, "组织单元不存在")
			return
		}
		unitIDs = append(unitIDs, id)
	}
	var primary uuid.UUID
	if raw := r.PostFormValue("primary"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			s.consoleFormRejected(w, r, "主组织单元无效")
			return
		}
		for _, candidate := range unitIDs {
			if candidate == id {
				primary = id
			}
		}
		if primary == uuid.Nil {
			s.consoleFormRejected(w, r, "主组织单元必须在已选范围内")
			return
		}
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.ReplaceMemberships(ctx, target.ID, unitIDs, primary, now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.user.moved", TargetType: "user", TargetID: target.ID.String(),
			Outcome: "success", Detail: map[string]any{"org_units": unitIDs, "primary": primary},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserMoved, events.AggregateUser, target.ID, &state.Tenant.ID, events.UserMoved{
			UserID: target.ID, TenantID: state.Tenant.ID, OrgUnits: unitIDs, Primary: primary,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/users/"+target.ID.String(), "组织归属已更新")
}

func (s *Server) consoleRevokeSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	sessionID, err := uuid.Parse(chi.URLParam(r, "sessionID"))
	if err != nil {
		s.consoleFormRejected(w, r, "会话标识无效")
		return
	}
	if !s.consoleMutation(w, r, state, "identity.user.session.revoke") {
		return
	}
	session, err := s.st.SessionByID(ctx, sessionID)
	if err != nil || session.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "会话不存在")
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeSession(ctx, session.ID, "console_revoked", now); err != nil {
			return err
		}
		if err := tx.RevokeRefreshBySession(ctx, session.ID, "console_revoked", now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "auth.session.revoked", TargetType: "session", TargetID: session.ID.String(),
			Outcome: "success", Detail: map[string]any{"reason": "console_revoked"},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindSessionRevoked, events.AggregateSession, session.ID, &state.Tenant.ID, events.SessionRevoked{
			SessionID: session.ID, UserID: session.UserID, TenantID: session.TenantID, Reason: "console_revoked",
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.dispatchBackchannelLogout(ctx, session)
	consoleRedirect(w, r, "/console/users/"+session.UserID.String(), "会话已撤销")
}
