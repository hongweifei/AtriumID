package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

// roleAPIView is the administrative representation of a role and its permission set.
type roleAPIView struct {
	ID              uuid.UUID  `json:"id"`
	TenantID        *uuid.UUID `json:"tenant_id"`
	Key             string     `json:"key"`
	Name            string     `json:"name"`
	Description     string     `json:"description"`
	PlatformManaged bool       `json:"platform_managed"`
	CreatedAt       time.Time  `json:"created_at"`
	Permissions     []string   `json:"permissions"`
}

func roleAPIViews(roles []store.Role, index map[uuid.UUID][]string) []roleAPIView {
	out := make([]roleAPIView, 0, len(roles))
	for _, role := range roles {
		permissions := index[role.ID]
		if permissions == nil {
			permissions = []string{}
		}
		out = append(out, roleAPIView{
			ID: role.ID, TenantID: role.TenantID, Key: role.Key, Name: role.Name,
			Description: role.Description, PlatformManaged: role.PlatformManaged,
			CreatedAt: role.CreatedAt, Permissions: permissions,
		})
	}
	return out
}

// authorizeRoleAdmin enforces identity.role.manage inside a tenant and returns the
// permissions the caller may delegate. A nil ceiling belongs to a platform service
// credential, which may grant anything in the catalogue.
func (s *Server) authorizeRoleAdmin(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) (policy.PermissionSet, bool) {
	if !s.authorizeAdmin(w, r, tenantID, "identity.role.manage") {
		return nil, false
	}
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return nil, true
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
		return nil, false
	}
	permissions, err := s.st.EffectivePermissions(r.Context(), tenantID, userID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	return permissions, true
}

// roleCatalogue loads the assignable permissions and their key set.
func (s *Server) roleCatalogue(ctx context.Context) ([]store.Permission, policy.PermissionSet, error) {
	permissions, err := s.st.ListPermissions(ctx)
	if err != nil {
		return nil, nil, err
	}
	set := make(policy.PermissionSet, len(permissions))
	for _, permission := range permissions {
		set[permission.Key] = struct{}{}
	}
	return permissions, set, nil
}

// validateRolePermissions resolves submitted keys against the catalogue and the
// caller's delegation ceiling, and returns them normalised.
func (s *Server) validateRolePermissions(w http.ResponseWriter, r *http.Request, catalogue policy.PermissionSet, ceiling policy.PermissionSet, keys []string) ([]string, bool) {
	normalized := policy.NormalizePermissionKeys(keys)
	requested := policy.NewPermissionSet(normalized...)
	var unknown []string
	for _, key := range normalized {
		if !catalogue.Has(key) {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "权限不存在：%s", strings.Join(unknown, ", "))
		return nil, false
	}
	if ceiling != nil {
		if missing := requested.Missing(ceiling); len(missing) > 0 {
			platform.WriteProblemf(w, r, http.StatusForbidden, "permission_ceiling",
				"不能授予超出自身权限的权限：%s", strings.Join(missing, ", "))
			return nil, false
		}
	}
	return normalized, true
}

// tenantRoleForMutation loads a tenant-defined role, rejecting builtin and foreign roles.
func (s *Server) tenantRoleForMutation(w http.ResponseWriter, r *http.Request) (*store.Role, policy.PermissionSet, bool) {
	roleID, err := uuid.Parse(chi.URLParam(r, "roleID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "roleID 无效")
		return nil, nil, false
	}
	role, err := s.st.RoleByID(r.Context(), roleID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "角色不存在")
			return nil, nil, false
		}
		platform.InternalError(w, r, s.log, err)
		return nil, nil, false
	}
	if !role.TenantDefined() {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "平台内置角色不可修改")
		return nil, nil, false
	}
	ceiling, ok := s.authorizeRoleAdmin(w, r, *role.TenantID)
	if !ok {
		return nil, nil, false
	}
	return role, ceiling, true
}

func (s *Server) adminListRoles(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "identity.role.read") {
		return
	}
	ctx := r.Context()
	roles, err := s.st.ListRoles(ctx, tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	index, err := s.st.RolePermissionIndex(ctx, tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	catalogue, _, err := s.roleCatalogue(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	var tenantRoles, platformRoles []store.Role
	for _, role := range roles {
		if role.TenantDefined() {
			tenantRoles = append(tenantRoles, role)
		} else {
			platformRoles = append(platformRoles, role)
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"roles":          roleAPIViews(tenantRoles, index),
		"platform_roles": roleAPIViews(platformRoles, index),
		"permissions":    catalogue,
	})
}

type roleCreateRequest struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Permissions []string  `json:"permissions"`
}

func (s *Server) adminCreateRole(w http.ResponseWriter, r *http.Request) {
	var request roleCreateRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ceiling, ok := s.authorizeRoleAdmin(w, r, request.TenantID)
	if !ok {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	key := strings.TrimSpace(request.Key)
	name := strings.TrimSpace(request.Name)
	description := strings.TrimSpace(request.Description)
	if err := policy.ValidateRoleKey(key); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色标识无效，请使用小写字母、数字、下划线或点号，例如 billing.viewer")
		return
	}
	if err := policy.ValidateRoleName(name); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色名称为必填")
		return
	}
	if err := policy.ValidateRoleDescription(description); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色描述过长")
		return
	}
	ctx := r.Context()
	_, catalogue, err := s.roleCatalogue(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissionKeys, ok := s.validateRolePermissions(w, r, catalogue, ceiling, request.Permissions)
	if !ok {
		return
	}
	// RoleByKey falls back to the platform catalogue, which also reserves builtin keys.
	if _, err := s.st.RoleByKey(ctx, request.TenantID, key); err == nil {
		platform.WriteProblem(w, r, http.StatusConflict, "conflict", "角色标识已存在")
		return
	} else if err != store.ErrNotFound {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	role := &store.Role{
		ID: id.New(), TenantID: &request.TenantID, Key: key, Name: name,
		Description: description, CreatedAt: now,
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateRole(ctx, role); err != nil {
			return err
		}
		if err := tx.ReplaceRolePermissions(ctx, role.ID, permissionKeys); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.created", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": role.Name, "permissions": permissionKeys},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleCreated, events.AggregateRole, role.ID, &request.TenantID, events.RoleChanged{
			RoleID: role.ID, TenantID: request.TenantID, Key: role.Key, Name: role.Name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "角色标识已存在")
			return
		}
		if store.IsForeignKeyViolation(err) {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "权限不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, roleAPIView{
		ID: role.ID, TenantID: role.TenantID, Key: role.Key, Name: role.Name,
		Description: role.Description, PlatformManaged: role.PlatformManaged,
		CreatedAt: role.CreatedAt, Permissions: permissionKeys,
	})
}

type roleUpdateRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
}

func (s *Server) adminUpdateRole(w http.ResponseWriter, r *http.Request) {
	var request roleUpdateRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Name == nil && request.Description == nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "至少提供 name 或 description")
		return
	}
	role, _, ok := s.tenantRoleForMutation(w, r)
	if !ok {
		return
	}
	name := role.Name
	if request.Name != nil {
		name = strings.TrimSpace(*request.Name)
		if err := policy.ValidateRoleName(name); err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色名称不能为空")
			return
		}
	}
	description := role.Description
	if request.Description != nil {
		description = strings.TrimSpace(*request.Description)
		if err := policy.ValidateRoleDescription(description); err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色描述过长")
			return
		}
	}
	ctx := r.Context()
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
			TenantID: role.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.updated", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": name, "description": description},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleUpdated, events.AggregateRole, role.ID, role.TenantID, events.RoleChanged{
			RoleID: role.ID, TenantID: *role.TenantID, Key: role.Key, Name: name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "角色不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, roleAPIView{
		ID: role.ID, TenantID: role.TenantID, Key: role.Key, Name: name, Description: description,
		PlatformManaged: role.PlatformManaged, CreatedAt: role.CreatedAt, Permissions: permissionKeys,
	})
}

type rolePermissionsRequest struct {
	Permissions []string `json:"permissions"`
}

func (s *Server) adminPutRolePermissions(w http.ResponseWriter, r *http.Request) {
	var request rolePermissionsRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Permissions == nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "permissions 必填")
		return
	}
	role, ceiling, ok := s.tenantRoleForMutation(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	_, catalogue, err := s.roleCatalogue(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissionKeys, ok := s.validateRolePermissions(w, r, catalogue, ceiling, request.Permissions)
	if !ok {
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.ReplaceRolePermissions(ctx, role.ID, permissionKeys); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: role.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.permissions_changed", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "permissions": permissionKeys},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRolePermissionsChanged, events.AggregateRole, role.ID, role.TenantID, events.RoleChanged{
			RoleID: role.ID, TenantID: *role.TenantID, Key: role.Key, Name: role.Name, Permissions: permissionKeys,
		})
	})
	if err != nil {
		if store.IsForeignKeyViolation(err) {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "权限不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"role_id": role.ID, "permissions": permissionKeys})
}

func (s *Server) adminDeleteRole(w http.ResponseWriter, r *http.Request) {
	role, _, ok := s.tenantRoleForMutation(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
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
			TenantID: role.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.deleted", TargetType: "role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": role.Key, "name": role.Name, "permissions": permissions.Sorted()},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleDeleted, events.AggregateRole, role.ID, role.TenantID, events.RoleChanged{
			RoleID: role.ID, TenantID: *role.TenantID, Key: role.Key, Name: role.Name, Permissions: permissions.Sorted(),
		})
	})
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "角色不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
