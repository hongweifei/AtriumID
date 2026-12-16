package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// consoleRoleView pairs a role with its permission set and whether the operator may edit it.
type consoleRoleView struct {
	Role     store.Role
	Perms    []string
	Editable bool
}

type consoleRolesData struct {
	consoleView
	Roles       []consoleRoleView
	Builtin     []consoleRoleView
	Permissions []store.Permission
	Query       string
	Total       int
	Page        int
	PageCount   int
	PrevURL     string
	NextURL     string
}

const consoleRolesPageSize = 20

func consoleRoleViews(roles []store.Role, index map[uuid.UUID][]string, actor policy.PermissionSet) []consoleRoleView {
	out := make([]consoleRoleView, 0, len(roles))
	for _, role := range roles {
		perms := index[role.ID]
		if perms == nil {
			perms = []string{}
		}
		editable := role.TenantDefined() && policy.NewPermissionSet(perms...).SubsetOf(actor)
		out = append(out, consoleRoleView{Role: role, Perms: perms, Editable: editable})
	}
	return out
}

// consoleRolesView loads one page of the role catalogue scoped to the operator's tenant.
func (s *Server) consoleRolesView(ctx context.Context, state *consoleContext, term string, page int) (consoleRolesData, error) {
	term = strings.TrimSpace(term)
	filters := url.Values{}
	if term != "" {
		filters.Set("q", term)
	}
	roles, pageState, err := loadConsolePage("/console/roles", filters, page, consoleRolesPageSize,
		func(limit, offset int) ([]store.Role, int, error) {
			return s.st.ListRolesPage(ctx, state.Tenant.ID, term, limit, offset)
		})
	if err != nil {
		return consoleRolesData{}, err
	}
	allRoles, err := s.st.ListRoles(ctx, state.Tenant.ID)
	if err != nil {
		return consoleRolesData{}, err
	}
	index, err := s.st.RolePermissionIndex(ctx, state.Tenant.ID)
	if err != nil {
		return consoleRolesData{}, err
	}
	catalogue, err := s.st.ListPermissions(ctx)
	if err != nil {
		return consoleRolesData{}, err
	}
	grantable := make([]store.Permission, 0, len(catalogue))
	for _, permission := range catalogue {
		if state.Permissions.Has(permission.Key) {
			grantable = append(grantable, permission)
		}
	}
	var tenantRoles, builtinRoles []store.Role
	for _, role := range roles {
		if role.TenantDefined() {
			tenantRoles = append(tenantRoles, role)
		}
	}
	for _, role := range allRoles {
		if !role.TenantDefined() {
			builtinRoles = append(builtinRoles, role)
		}
	}
	return consoleRolesData{
		Roles:       consoleRoleViews(tenantRoles, index, state.Permissions),
		Builtin:     consoleRoleViews(builtinRoles, index, state.Permissions),
		Permissions: grantable,
		Query:       term,
		Total:       pageState.Total,
		Page:        pageState.Page,
		PageCount:   pageState.PageCount,
		PrevURL:     pageState.PrevURL,
		NextURL:     pageState.NextURL,
	}, nil
}

func (s *Server) consoleRoles(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "identity.role.read") {
		return
	}
	data, err := s.consoleRolesView(ctx, state, r.URL.Query().Get("q"), parsePageParam(r.URL.Query().Get("page")))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	view := s.newConsoleView(ctx, "角色管理", "roles")
	view.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	data.consoleView = view
	s.renderConsole(w, http.StatusOK, "console_roles", data)
}

func (s *Server) renderConsoleRoleError(w http.ResponseWriter, r *http.Request, message string) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	data, err := s.consoleRolesView(ctx, state, r.URL.Query().Get("q"), parsePageParam(r.URL.Query().Get("page")))
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	view := s.newConsoleView(ctx, "角色管理", "roles")
	view.Error = i18n.FromContext(ctx).T(message)
	data.consoleView = view
	s.renderConsole(w, http.StatusBadRequest, "console_roles", data)
}

// roleKeyFromName derives a role key the policy accepts: underscores instead of
// hyphens, a leading letter when the name starts with a digit, and a random suffix for
// names without ASCII words.
func roleKeyFromName(name string) string {
	slug := strings.Trim(strings.ReplaceAll(slugIdentifier(name), "-", "_"), "_")
	if slug == "" {
		raw := strings.ReplaceAll(id.New().String(), "-", "")
		return "role_" + raw[len(raw)-8:]
	}
	if slug[0] >= '0' && slug[0] <= '9' {
		slug = "role_" + slug
	}
	if len(slug) > 64 {
		slug = slug[:64]
	}
	return slug
}

func validateConsoleRole(key, name, description string) (string, bool) {
	if name == "" {
		return "请填写角色名称", false
	}
	if key == "" {
		return "角色标识无效，请使用小写字母、数字、下划线或点号，例如 billing.viewer", false
	}
	if err := policy.ValidateRoleKey(key); err != nil {
		return "角色标识无效，请使用小写字母、数字、下划线或点号，例如 billing.viewer", false
	}
	if err := policy.ValidateRoleName(name); err != nil {
		return "角色名称不能为空", false
	}
	if err := policy.ValidateRoleDescription(description); err != nil {
		return "角色描述过长", false
	}
	return "", true
}

// consoleRolePermissions turns submitted checkboxes into the caller's grantable set.
func consoleRolePermissions(values []string, grantable policy.PermissionSet) (policy.PermissionSet, bool) {
	set := policy.PermissionSet{}
	for _, raw := range values {
		key := strings.TrimSpace(raw)
		if key == "" {
			continue
		}
		if !grantable.Has(key) {
			return nil, false
		}
		set[key] = struct{}{}
	}
	return set, true
}

func (s *Server) consoleCreateRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.role.manage") {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	description := strings.TrimSpace(r.PostFormValue("description"))
	if key == "" && name != "" {
		key = roleKeyFromName(name)
	}
	if message, ok := validateConsoleRole(key, name, description); !ok {
		s.renderConsoleRoleError(w, r, message)
		return
	}
	permissions, ok := consoleRolePermissions(r.PostForm["permissions"], state.Permissions)
	if !ok {
		s.consoleForbidden(w, r, "只能授予自己持有的权限")
		return
	}
	permissionKeys := permissions.Sorted()
	if _, err := s.st.RoleByKey(ctx, state.Tenant.ID, key); err == nil {
		s.renderConsoleRoleError(w, r, "角色标识已存在")
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	role := &store.Role{
		ID: id.New(), TenantID: &state.Tenant.ID, Key: key, Name: name,
		Description: description, CreatedAt: now,
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateRole(ctx, role); err != nil {
			return err
		}
		if err := tx.ReplaceRolePermissions(ctx, role.ID, permissionKeys); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.created", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": role.Name, "permissions": permissionKeys},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleCreated, events.AggregateRole, role.ID, &state.Tenant.ID, events.RoleChanged{
			RoleID: role.ID, TenantID: state.Tenant.ID, Key: role.Key, Name: role.Name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderConsoleRoleError(w, r, "角色标识已存在")
			return
		}
		if store.IsForeignKeyViolation(err) {
			s.renderConsoleRoleError(w, r, "权限不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/roles", "角色已创建")
}

// consoleRoleForMutation resolves a tenant-defined role of the operator's own tenant.
func (s *Server) consoleRoleForMutation(w http.ResponseWriter, r *http.Request, state *consoleContext) (*store.Role, bool) {
	roleID, err := uuid.Parse(chi.URLParam(r, "roleID"))
	if err != nil {
		s.consoleFormRejected(w, r, "角色标识无效")
		return nil, false
	}
	role, err := s.st.RoleByID(r.Context(), roleID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "角色不存在")
			return nil, false
		}
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	if !role.TenantDefined() {
		s.consoleFormRejected(w, r, "平台内置角色不可修改")
		return nil, false
	}
	if *role.TenantID != state.Tenant.ID {
		s.consoleFormRejected(w, r, "角色不存在")
		return nil, false
	}
	return role, true
}

func (s *Server) consoleUpdateRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.role.manage") {
		return
	}
	role, ok := s.consoleRoleForMutation(w, r, state)
	if !ok {
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	description := strings.TrimSpace(r.PostFormValue("description"))
	if name == "" {
		s.renderConsoleRoleError(w, r, "角色名称不能为空")
		return
	}
	if message, ok := validateConsoleRole(role.Key, name, description); !ok {
		s.renderConsoleRoleError(w, r, message)
		return
	}
	permissions, err := s.st.RolePermissions(ctx, role.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissionKeys := permissions.Sorted()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateRoleAttributes(ctx, role.ID, name, description); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.updated", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": name, "description": description},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleUpdated, events.AggregateRole, role.ID, &state.Tenant.ID, events.RoleChanged{
			RoleID: role.ID, TenantID: state.Tenant.ID, Key: role.Key, Name: name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "角色不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/roles", "角色已更新")
}

func (s *Server) consoleRolePermissions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.role.manage") {
		return
	}
	role, ok := s.consoleRoleForMutation(w, r, state)
	if !ok {
		return
	}
	permissions, ok := consoleRolePermissions(r.PostForm["permissions"], state.Permissions)
	if !ok {
		s.consoleForbidden(w, r, "只能授予自己持有的权限")
		return
	}
	permissionKeys := permissions.Sorted()
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.ReplaceRolePermissions(ctx, role.ID, permissionKeys); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.permissions_changed", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "permissions": permissionKeys},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRolePermissionsChanged, events.AggregateRole, role.ID, &state.Tenant.ID, events.RoleChanged{
			RoleID: role.ID, TenantID: state.Tenant.ID, Key: role.Key, Name: role.Name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if store.IsForeignKeyViolation(err) {
			s.consoleForbidden(w, r, "权限不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/roles", "角色权限已更新")
}

func (s *Server) consoleDeleteRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "identity.role.manage") {
		return
	}
	role, ok := s.consoleRoleForMutation(w, r, state)
	if !ok {
		return
	}
	permissions, err := s.st.RolePermissions(ctx, role.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteRole(ctx, role.ID); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "identity.role.deleted", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": role.Name, "permissions": permissions.Sorted()},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleDeleted, events.AggregateRole, role.ID, &state.Tenant.ID, events.RoleChanged{
			RoleID: role.ID, TenantID: state.Tenant.ID, Key: role.Key, Name: role.Name, Permissions: permissions.Sorted(),
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "角色不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/roles", "角色已删除")
}
