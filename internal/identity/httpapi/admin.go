package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/audit"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

type adminPrincipal struct {
	Kind     string
	ID       string
	TenantID *uuid.UUID
	Session  *store.Session
}

type principalKey struct{}

func principalFrom(ctx context.Context) adminPrincipal {
	value, _ := ctx.Value(principalKey{}).(adminPrincipal)
	return value
}

var errAdminUnauthorized = errors.New("server: administrative credential missing or invalid")

func (s *Server) authenticateAdmin(r *http.Request) (adminPrincipal, error) {
	token := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	}
	if token == "" {
		token = r.Header.Get("X-Atrium-Admin-Token")
	}
	if token == "" {
		return adminPrincipal{}, errAdminUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(digest[:], s.cfg.AdminTokenHash) == 1 {
		return adminPrincipal{Kind: "service", ID: "admin-token"}, nil
	}
	claims, err := s.issuer.VerifyAccess(token)
	if err != nil {
		return adminPrincipal{}, errAdminUnauthorized
	}
	if !hasScope(strings.Fields(claims.Scope), "atrium.admin") {
		return adminPrincipal{}, errAdminUnauthorized
	}
	tenantID, err := uuid.Parse(claims.TenantID)
	if err != nil {
		return adminPrincipal{}, errAdminUnauthorized
	}
	ctx := r.Context()
	revoked, err := s.st.AccessTokenRevoked(ctx, claims.JTI, s.now().UTC())
	if err != nil || revoked {
		return adminPrincipal{}, errAdminUnauthorized
	}
	session, err := s.adminClaimsSession(ctx, claims)
	if err != nil {
		return adminPrincipal{}, errAdminUnauthorized
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return adminPrincipal{}, errAdminUnauthorized
	}
	identity, err := s.st.PlatformIdentityForUser(ctx, tenantID, userID)
	if err != nil {
		return adminPrincipal{}, errAdminUnauthorized
	}
	if identity.Status != "active" {
		return adminPrincipal{}, errAdminIdentityInactive
	}
	return adminPrincipal{Kind: "user", ID: claims.Subject, TenantID: &tenantID, Session: session}, nil
}

var (
	errAdminSessionInvalid   = errors.New("server: administrative token session is invalid")
	errAdminIdentityInactive = errors.New("server: administrative identity is not active")
)

// adminSessionID validates the sid claim without touching the store.
func adminSessionID(claims *oidc.AccessClaims) (uuid.UUID, error) {
	if claims == nil || strings.TrimSpace(claims.SessionID) == "" {
		return uuid.Nil, errAdminSessionInvalid
	}
	id, err := uuid.Parse(claims.SessionID)
	if err != nil {
		return uuid.Nil, errAdminSessionInvalid
	}
	return id, nil
}

// adminClaimsMatchSession prevents a signed token from naming another user's session.
func adminClaimsMatchSession(claims *oidc.AccessClaims, session *store.Session) bool {
	if claims == nil || session == nil {
		return false
	}
	userID, err := uuid.Parse(claims.Subject)
	if err != nil {
		return false
	}
	tenantID, err := uuid.Parse(claims.TenantID)
	if err != nil {
		return false
	}
	return session.UserID == userID && session.TenantID == tenantID
}

// adminClaimsSession resolves a live session bound to the access token.
func (s *Server) adminClaimsSession(ctx context.Context, claims *oidc.AccessClaims) (*store.Session, error) {
	sessionID, err := adminSessionID(claims)
	if err != nil {
		return nil, err
	}
	session, err := s.st.SessionByID(ctx, sessionID)
	if err != nil || !s.sessionLive(session) {
		return nil, errAdminSessionInvalid
	}
	if !adminClaimsMatchSession(claims, session) {
		return nil, errAdminSessionInvalid
	}
	return session, nil
}

func (s *Server) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, err := s.authenticateAdmin(r)
		if err != nil {
			if errors.Is(err, errAdminIdentityInactive) {
				platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "平台身份已暂停，管理接口拒绝访问")
				return
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-admin"`)
			platform.WriteProblem(w, r, http.StatusUnauthorized, "unauthorized", "管理接口需要有效的服务凭据")
			return
		}
		if principal.Kind == "user" {
			satisfied, err := s.sessionMeetsMFA(r.Context(), principal.Session, *principal.TenantID)
			if err != nil {
				platform.InternalError(w, r, s.log, err)
				return
			}
			if !satisfied {
				platform.WriteProblem(w, r, http.StatusForbidden, "mfa_required", "管理调用要求当前会话完成多因素认证，请重新登录并完成验证")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
	})
}

// authorizeAdmin enforces a permission inside a tenant, or returns the tenant scope the caller may act on.
func (s *Server) authorizeAdmin(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, permission string) bool {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return true
	}
	if principal.TenantID == nil || *principal.TenantID != tenantID {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "不能操作其他租户的资源")
		return false
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
		return false
	}
	permissions, err := s.st.EffectivePermissions(r.Context(), tenantID, userID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return false
	}
	if !permissions.Has(permission) {
		platform.WriteProblemf(w, r, http.StatusForbidden, "forbidden", "缺少权限 %s", permission)
		return false
	}
	return true
}

func decodeBody(r *http.Request, target any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("server: read body: %w", err)
	}
	if len(body) == 0 {
		return errors.New("server: empty body")
	}
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

func (s *Server) adminAuditActor(r *http.Request) (string, string) {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return "service", principal.ID
	}
	return "user", principal.ID
}

type tenantRequest struct {
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	AdminUsername string `json:"admin_username"`
	AdminEmail    string `json:"admin_email"`
	AdminPassword string `json:"admin_password"`
}

func (s *Server) adminCreateTenant(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	if principal.Kind != "service" {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "只有平台服务凭据可以创建租户")
		return
	}
	var request tenantRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Slug == "" || request.Name == "" || request.AdminUsername == "" || request.AdminPassword == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "slug、name、admin_username、admin_password 均为必填")
		return
	}
	ctx := r.Context()
	passwordPolicy := s.passwordPolicy()
	if err := passwordPolicy.Validate(ctx, auth.PasswordChange{
		New:        request.AdminPassword,
		Attributes: []string{request.AdminUsername, request.AdminEmail, request.Name},
		Now:        s.now().UTC(),
		Breach:     s.breach,
	}); err != nil {
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "password_policy", err.Error())
		return
	}
	hash, err := auth.HashPassword(request.AdminPassword)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	tenant := &store.Tenant{ID: id.New(), Slug: request.Slug, Name: request.Name, Status: "active", CreatedAt: now, UpdatedAt: now}
	adminUser := &store.User{
		ID: id.New(), TenantID: tenant.ID, Username: request.AdminUsername,
		Email: request.AdminEmail, DisplayName: request.AdminUsername,
		Status: "active", PasswordHash: hash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	var binding *store.Binding
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateTenant(ctx, tenant); err != nil {
			return err
		}
		if err := tx.CreateUser(ctx, adminUser); err != nil {
			return err
		}
		if _, err := tx.SetE2EEPolicy(ctx, tenant.ID, "tenant", nil, policy.LevelRequired, &adminUser.ID, now); err != nil {
			return err
		}
		role, err := tx.RoleByKey(ctx, tenant.ID, "tenant.admin")
		if err != nil {
			return err
		}
		binding = &store.Binding{
			ID: id.New(), TenantID: tenant.ID, RoleID: role.ID, RoleKey: role.Key,
			SubjectKind: "user", SubjectID: adminUser.ID, ScopeKind: "tenant", CreatedAt: now,
		}
		if err := tx.CreateBinding(ctx, binding); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenant.ID, ActorType: "service", ActorID: principal.ID,
			Action: "tenant.created", TargetType: "tenant", TargetID: tenant.ID.String(),
			Outcome: "success", Detail: map[string]any{"slug": tenant.Slug, "admin": adminUser.Username},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserCreated, events.AggregateUser, adminUser.ID, &tenant.ID, events.UserCreated{
			UserID: adminUser.ID, TenantID: tenant.ID, Username: adminUser.Username,
			Email: adminUser.Email, DisplayName: adminUser.DisplayName,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "租户标识或管理员账号已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"tenant_id": tenant.ID, "admin_user_id": adminUser.ID, "binding_id": binding.ID,
	})
}

func (s *Server) adminListTenants(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	if principal.Kind != "service" {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "只有平台服务凭据可以枚举租户")
		return
	}
	tenants, err := s.st.ListTenants(r.Context())
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"tenants": tenants})
}

type orgUnitRequest struct {
	TenantID  uuid.UUID `json:"tenant_id"`
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	ParentKey string    `json:"parent_key"`
}

func (s *Server) adminCreateOrgUnit(w http.ResponseWriter, r *http.Request) {
	var request orgUnitRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "directory.org_unit.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	ctx := r.Context()
	unit := &store.OrgUnit{
		ID: id.New(), TenantID: request.TenantID, Key: request.Key, Name: request.Name,
		Path: "/" + request.Key, CreatedAt: s.now().UTC(),
	}
	if request.ParentKey != "" {
		parent, err := s.st.OrgUnitByKey(ctx, request.TenantID, request.ParentKey)
		if err != nil {
			if err == store.ErrNotFound {
				platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "父组织单元不存在")
				return
			}
			platform.InternalError(w, r, s.log, err)
			return
		}
		unit.ParentID = &parent.ID
		unit.Path = parent.Path + "/" + request.Key
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateOrgUnit(ctx, unit); err != nil {
			return err
		}
		actorType, actorID := s.adminAuditActor(r)
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType, ActorID: actorID,
			Action: "directory.org_unit.created", TargetType: "org_unit",
			TargetID: unit.ID.String(), Outcome: "success", Detail: map[string]any{"key": unit.Key, "path": unit.Path},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "组织单元标识已存在")
			return
		}
		if store.IsForeignKeyViolation(err) {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "引用的父组织单元不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, unit)
}

type groupRequest struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Key      string    `json:"key"`
	Name     string    `json:"name"`
}

func (s *Server) adminCreateGroup(w http.ResponseWriter, r *http.Request) {
	var request groupRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "directory.group.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	ctx := r.Context()
	group := &store.Group{ID: id.New(), TenantID: request.TenantID, Key: request.Key, Name: request.Name, CreatedAt: s.now().UTC()}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateGroup(ctx, group); err != nil {
			return err
		}
		actorType, actorID := s.adminAuditActor(r)
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType, ActorID: actorID,
			Action: "directory.group.created", TargetType: "group",
			TargetID: group.ID.String(), Outcome: "success", Detail: map[string]any{"key": group.Key},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "用户组标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, group)
}

type groupMemberRequest struct {
	TenantID uuid.UUID `json:"tenant_id"`
	GroupKey string    `json:"group_key"`
	UserID   uuid.UUID `json:"user_id"`
	Present  bool      `json:"present"`
}

func (s *Server) adminChangeGroupMember(w http.ResponseWriter, r *http.Request) {
	var request groupMemberRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "directory.group.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	ctx := r.Context()
	group, err := s.st.GroupByKey(ctx, request.TenantID, request.GroupKey)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户组不存在")
		return
	}
	now := s.now().UTC()
	changed := false
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		var err error
		if request.Present {
			changed, err = tx.AddGroupMember(ctx, group.ID, request.UserID, now)
		} else {
			changed, err = tx.RemoveGroupMember(ctx, group.ID, request.UserID)
		}
		if err != nil {
			return err
		}
		actorType, actorID := s.adminAuditActor(r)
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType, ActorID: actorID,
			Action: "directory.group.member_changed", TargetType: "group",
			TargetID: group.ID.String(), Outcome: "success",
			Detail: map[string]any{"user_id": request.UserID.String(), "present": request.Present, "changed": changed},
		}); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &request.TenantID, events.GroupMemberChanged{
			GroupID: group.ID, UserID: request.UserID, TenantID: request.TenantID, Present: request.Present,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"changed": changed})
}

type userRequest struct {
	TenantID    uuid.UUID `json:"tenant_id"`
	Username    string    `json:"username"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	Password    string    `json:"password"`
	OrgUnitKeys []string  `json:"org_unit_keys"`
	GroupKeys   []string  `json:"group_keys"`
	RoleKeys    []string  `json:"role_keys"`
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request) {
	var request userRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "identity.user.create") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	if request.Username == "" || request.Email == "" || request.DisplayName == "" || request.Password == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "username、email、display_name、password 均为必填")
		return
	}
	ctx := r.Context()
	passwordPolicy := s.passwordPolicy()
	if err := passwordPolicy.Validate(ctx, auth.PasswordChange{
		New:        request.Password,
		Attributes: []string{request.Username, request.Email, request.DisplayName},
		Now:        s.now().UTC(),
		Breach:     s.breach,
	}); err != nil {
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "password_policy", err.Error())
		return
	}
	hash, err := auth.HashPassword(request.Password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	user := &store.User{
		ID: id.New(), TenantID: request.TenantID, Username: request.Username, Email: request.Email,
		DisplayName: request.DisplayName, Status: "active", PasswordHash: hash,
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	var units []*store.OrgUnit
	for _, key := range request.OrgUnitKeys {
		unit, err := s.st.OrgUnitByKey(ctx, request.TenantID, key)
		if err != nil {
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "组织单元不存在: %s", key)
			return
		}
		units = append(units, unit)
	}
	var groups []*store.Group
	for _, key := range request.GroupKeys {
		group, err := s.st.GroupByKey(ctx, request.TenantID, key)
		if err != nil {
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "用户组不存在: %s", key)
			return
		}
		groups = append(groups, group)
	}
	var roles []*store.Role
	for _, key := range request.RoleKeys {
		role, permissions, err := s.roleForGrant(w, r, request.TenantID, key)
		if err != nil {
			return
		}
		if err := s.checkGrant(r, request.TenantID, policy.ScopeTenant, nil, role, permissions); err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "permission_ceiling", err.Error())
			return
		}
		roles = append(roles, role)
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateUser(ctx, user); err != nil {
			return err
		}
		for index, unit := range units {
			if err := tx.AddMembership(ctx, user.ID, unit.ID, index == 0, now); err != nil {
				return err
			}
		}
		for _, group := range groups {
			if _, err := tx.AddGroupMember(ctx, group.ID, user.ID, now); err != nil {
				return err
			}
		}
		for _, role := range roles {
			binding := &store.Binding{
				ID: id.New(), TenantID: request.TenantID, RoleID: role.ID, RoleKey: role.Key,
				SubjectKind: "user", SubjectID: user.ID, ScopeKind: "tenant", CreatedAt: now,
			}
			if err := tx.CreateBinding(ctx, binding); err != nil {
				return err
			}
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.user.created", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"username": user.Username, "roles": request.RoleKeys},
		}); err != nil {
			return err
		}
		unitIDs := make([]uuid.UUID, 0, len(units))
		for _, unit := range units {
			unitIDs = append(unitIDs, unit.ID)
		}
		groupIDs := make([]uuid.UUID, 0, len(groups))
		for _, group := range groups {
			groupIDs = append(groupIDs, group.ID)
		}
		return s.publish(tx, events.KindUserCreated, events.AggregateUser, user.ID, &request.TenantID, events.UserCreated{
			UserID: user.ID, TenantID: request.TenantID, Username: user.Username, Email: user.Email,
			DisplayName: user.DisplayName, OrgUnits: unitIDs, Groups: groupIDs,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "用户名或邮箱已存在")
			return
		}
		if store.IsForeignKeyViolation(err) {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "引用的组织单元、用户组或角色不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{"user_id": user.ID, "username": user.Username})
}

func (s *Server) requireTenant(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) bool {
	if _, err := s.st.TenantByID(r.Context(), tenantID); err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "租户不存在")
			return false
		}
		platform.InternalError(w, r, s.log, err)
		return false
	}
	return true
}

func actorType(r *http.Request) string {
	if principalFrom(r.Context()).Kind == "service" {
		return "service"
	}
	return "user"
}

func actorID(r *http.Request) string { return principalFrom(r.Context()).ID }

func (s *Server) roleForGrant(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID, key string) (*store.Role, policy.PermissionSet, error) {
	role, err := s.st.RoleByKey(r.Context(), tenantID, key)
	if err != nil {
		platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "角色不存在: %s", key)
		return nil, nil, err
	}
	permissions, err := s.st.RolePermissions(r.Context(), role.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil, nil, err
	}
	return role, permissions, nil
}

// checkGrant verifies the delegation rules in the scope the role is being bound to.
func (s *Server) checkGrant(r *http.Request, tenantID uuid.UUID, scopeKind string, scopeID *uuid.UUID, role *store.Role, permissions policy.PermissionSet) error {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return nil
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		return err
	}
	actor, err := s.st.EffectivePermissionsInScope(r.Context(), tenantID, userID, scopeKind, scopeID)
	if err != nil {
		return err
	}
	return policy.AuthorizeGrant(policy.GrantRequest{
		Actor:                actor,
		ActorIsPlatformAdmin: actor.Has("platform.role.bind"),
		Role: policy.RoleDescriptor{
			Key:             role.Key,
			PlatformManaged: role.PlatformManaged,
			Permissions:     permissions,
		},
	})
}

func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "identity.user.read") {
		return
	}
	var after *uuid.UUID
	if raw := r.URL.Query().Get("after"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "after 无效")
			return
		}
		after = &parsed
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 500 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 500 之间")
			return
		}
		limit = parsed
	}
	users, err := s.st.ListUsers(r.Context(), tenantID, after, limit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	next := ""
	if len(users) == limit {
		next = users[len(users)-1].ID.String()
	}
	out := make([]map[string]any, 0, len(users))
	for _, user := range users {
		out = append(out, map[string]any{
			"id": user.ID, "tenant_id": user.TenantID, "username": user.Username,
			"email": user.Email, "display_name": user.DisplayName, "locale": user.Locale, "status": user.Status,
			"created_at": user.CreatedAt, "updated_at": user.UpdatedAt,
			"disabled_at": user.DisabledAt, "archived_at": user.ArchivedAt,
			"locked_until": user.LockedUntil,
		})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"users": out, "next_cursor": next})
}

func (s *Server) adminGetUser(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.read") {
		return
	}
	units, err := s.st.OrgUnitsForUser(ctx, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	groups, err := s.st.GroupsForUser(ctx, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	bindings, err := s.st.BindingsForUser(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissions, err := s.st.EffectivePermissions(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	level, err := s.st.E2EEPolicy(ctx, user.TenantID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"user": map[string]any{
			"id": user.ID, "tenant_id": user.TenantID, "username": user.Username, "email": user.Email,
			"display_name": user.DisplayName, "locale": user.Locale, "status": user.Status,
			"password_updated_at": user.PasswordUpdatedAt, "created_at": user.CreatedAt,
			"updated_at": user.UpdatedAt, "disabled_at": user.DisabledAt,
			"archived_at": user.ArchivedAt, "purge_after": user.PurgeAfter,
		},
		"org_units": units, "groups": groups, "role_bindings": bindings,
		"permissions": permissions.Sorted(), "e2ee_policy": level,
	})
}

func (s *Server) adminDisableUser(w http.ResponseWriter, r *http.Request) {
	s.adminTerminateUser(w, r, "disabled", "user.disabled", events.KindUserDisabled)
}

// adminActivateUser re-enables a disabled or pending account.
func (s *Server) adminActivateUser(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.modify") {
		return
	}
	if user.Status == "archived" {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_state", "已归档账号不能直接激活")
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetUserStatus(ctx, user.ID, "active", now, nil); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "user.activated", TargetType: "user", TargetID: user.ID.String(), Outcome: "success",
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"user_id": user.ID, "status": "active"})
}

func (s *Server) adminArchiveUser(w http.ResponseWriter, r *http.Request) {
	s.adminTerminateUser(w, r, "archived", "user.archived", events.KindUserArchived)
}

func (s *Server) adminTerminateUser(w http.ResponseWriter, r *http.Request, status, action, eventKind string) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = decodeBody(r, &body)
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	permission := "identity.user.disable"
	if status == "archived" {
		permission = "identity.user.archive"
	}
	if !s.authorizeAdmin(w, r, user.TenantID, permission) {
		return
	}
	now := s.now().UTC()
	var purgeAfter *time.Time
	if status == "archived" {
		deadline := now.Add(s.cfg.ArchivePurgeAfter)
		purgeAfter = &deadline
	}
	var revoked []uuid.UUID
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetUserStatus(ctx, user.ID, status, now, purgeAfter); err != nil {
			return err
		}
		sessions, err := tx.RevokeUserSessions(ctx, user.TenantID, user.ID, status, now)
		if err != nil {
			return err
		}
		revoked = sessions
		if err := tx.RevokeRefreshByUser(ctx, user.TenantID, user.ID, status, now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: action, TargetType: "user", TargetID: user.ID.String(), Outcome: "success",
			Detail: map[string]any{"reason": body.Reason, "revoked_sessions": len(revoked)},
		}); err != nil {
			return err
		}
		return s.publish(tx, eventKind, events.AggregateUser, user.ID, &user.TenantID, events.UserLifecycle{
			UserID: user.ID, TenantID: user.TenantID, OccurredAt: now, Reason: body.Reason,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	for _, sessionID := range revoked {
		if session, err := s.st.SessionByID(ctx, sessionID); err == nil {
			s.dispatchBackchannelLogout(ctx, session)
		}
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"user_id": user.ID, "status": status, "revoked_sessions": len(revoked)})
}

// adminResetUserPassword sets the shared credential's password for any linked account.
// The tenant account id selects the person; the credential owner is the only row written.
func (s *Server) adminResetUserPassword(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeBody(r, &body); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.modify") {
		return
	}
	if body.Password == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "password 为必填")
		return
	}
	owner, identity, err := s.credentialOwnerFor(ctx, user)
	if err != nil {
		if errors.Is(err, errPlatformCredentialUnavailable) {
			platform.WriteProblem(w, r, http.StatusConflict, "invalid_state", "该身份没有可用的凭据主账号")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.passwordPolicy().Validate(ctx, auth.PasswordChange{
		New: body.Password, Attributes: passwordAttributes(owner), Now: s.now().UTC(), Breach: s.breach,
	}); err != nil {
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "password_policy", err.Error())
		return
	}
	hash, err := auth.HashPassword(body.Password)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	credentialID := credentialUserID(identity, owner)
	var revoked []store.Session
	revokedSessions := 0
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RecordPasswordChange(ctx, owner.ID, hash, now, s.cfg.Password.ReuseDepth); err != nil {
			return err
		}
		if identity != nil {
			sessions, err := s.revokeCredentialSessions(ctx, tx, identity, uuid.Nil, "admin_password_reset")
			if err != nil {
				return err
			}
			revoked = sessions
			revokedSessions = len(sessions)
		} else {
			ids, err := tx.RevokeUserSessions(ctx, user.TenantID, user.ID, "admin_password_reset", now)
			if err != nil {
				return err
			}
			revokedSessions = len(ids)
			if err := tx.RevokeRefreshByUser(ctx, user.TenantID, user.ID, "admin_password_reset", now); err != nil {
				return err
			}
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.password.admin_reset", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: loginCredentialDetail(credentialID, map[string]any{"revoked_sessions": revokedSessions}),
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	for _, session := range revoked {
		s.dispatchBackchannelLogout(ctx, &session)
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"user_id": user.ID, "credential_user_id": owner.ID, "revoked_sessions": revokedSessions,
	})
}

type roleAssignmentRequest struct {
	RoleKey   string     `json:"role_key"`
	ScopeKind string     `json:"scope_kind"`
	ScopeID   *uuid.UUID `json:"scope_id"`
}

func (s *Server) adminAssignRole(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	var request roleAssignmentRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.role.assign") {
		return
	}
	role, permissions, err := s.roleForGrant(w, r, user.TenantID, request.RoleKey)
	if err != nil {
		return
	}
	if request.ScopeKind == "" {
		request.ScopeKind = policy.ScopeTenant
	}
	switch request.ScopeKind {
	case policy.ScopeTenant:
		request.ScopeID = nil
	case policy.ScopeOrgUnit, policy.ScopeSpace:
		if request.ScopeID == nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "非租户范围必须提供 scope_id")
			return
		}
	default:
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "scope_kind 必须是 tenant、org_unit 或 space")
		return
	}
	if err := s.checkGrant(r, user.TenantID, request.ScopeKind, request.ScopeID, role, permissions); err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "permission_ceiling", err.Error())
		return
	}
	now := s.now().UTC()
	binding := &store.Binding{
		ID: id.New(), TenantID: user.TenantID, RoleID: role.ID, RoleKey: role.Key,
		SubjectKind: "user", SubjectID: user.ID, ScopeKind: request.ScopeKind,
		ScopeID: request.ScopeID, GrantedBy: grantedBy(r), CreatedAt: now,
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateBinding(ctx, binding); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.assigned", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"role": role.Key, "scope_kind": request.ScopeKind, "scope_id": request.ScopeID,
				"permissions": permissions.Sorted(),
			},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleBindingCreated, events.AggregateRoleBinding, binding.ID, &user.TenantID, events.RoleBindingChanged{
			BindingID: binding.ID, TenantID: user.TenantID, RoleKey: role.Key,
			SubjectKind: "user", SubjectID: user.ID, ScopeKind: request.ScopeKind, ScopeID: request.ScopeID,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, binding)
}

func grantedBy(r *http.Request) *uuid.UUID {
	principal := principalFrom(r.Context())
	if principal.Kind != "user" {
		return nil
	}
	id, err := uuid.Parse(principal.ID)
	if err != nil {
		return nil
	}
	return &id
}

func (s *Server) adminRemoveRole(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	bindingID, err := uuid.Parse(chi.URLParam(r, "bindingID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "bindingID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.role.assign") {
		return
	}
	bindings, err := s.st.BindingsForUser(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	var target *store.Binding
	for index := range bindings {
		if bindings[index].ID == bindingID {
			target = &bindings[index]
			break
		}
	}
	if target == nil || target.SubjectKind != "user" || target.SubjectID != user.ID {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "角色绑定不存在")
		return
	}
	role, permissions, err := s.roleForGrant(w, r, user.TenantID, target.RoleKey)
	if err != nil {
		return
	}
	if err := s.checkGrant(r, user.TenantID, target.ScopeKind, target.ScopeID, role, permissions); err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "permission_ceiling", err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteBinding(ctx, bindingID); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.role.revoked", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"role": target.RoleKey, "binding_id": bindingID},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindRoleBindingRemoved, events.AggregateRoleBinding, bindingID, &user.TenantID, events.RoleBindingChanged{
			BindingID: bindingID, TenantID: user.TenantID, RoleKey: target.RoleKey,
			SubjectKind: "user", SubjectID: user.ID, ScopeKind: target.ScopeKind, ScopeID: target.ScopeID,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

func (s *Server) adminAuthorizationView(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.export.read") {
		return
	}
	units, err := s.st.OrgUnitsForUser(ctx, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	groups, err := s.st.GroupsForUser(ctx, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	bindings, err := s.st.BindingsForUser(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	permissions, err := s.st.EffectivePermissions(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	level, err := s.st.E2EEPolicy(ctx, user.TenantID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	sequence, err := s.st.LatestEventSequence(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"sequence":      sequence,
		"etag":          fmt.Sprintf("\"seq-%d\"", sequence),
		"user_id":       user.ID,
		"status":        user.Status,
		"org_units":     units,
		"groups":        groups,
		"role_bindings": bindings,
		"permissions":   permissions.Sorted(),
		"e2ee_policy":   level,
	})
}

type moveRequest struct {
	OrgUnitKeys []string `json:"org_unit_keys"`
	PrimaryKey  string   `json:"primary_key"`
}

func (s *Server) adminMoveUser(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	var request moveRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.modify") {
		return
	}
	var ids []uuid.UUID
	var primary uuid.UUID
	for _, key := range request.OrgUnitKeys {
		unit, err := s.st.OrgUnitByKey(ctx, user.TenantID, key)
		if err != nil {
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "组织单元不存在: %s", key)
			return
		}
		ids = append(ids, unit.ID)
		if key == request.PrimaryKey || (request.PrimaryKey == "" && len(ids) == 1) {
			primary = unit.ID
		}
	}
	if len(ids) > 0 && primary == uuid.Nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "primary_key 必须是 org_unit_keys 中的一项")
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.ReplaceMemberships(ctx, user.ID, ids, primary, now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "identity.user.moved", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"org_units": request.OrgUnitKeys, "primary": request.PrimaryKey},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserMoved, events.AggregateUser, user.ID, &user.TenantID, events.UserMoved{
			UserID: user.ID, TenantID: user.TenantID, OrgUnits: ids, Primary: primary,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"user_id": user.ID, "org_units": ids})
}

func (s *Server) adminListSessions(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.session.revoke") {
		return
	}
	sessions, err := s.st.ListSessions(ctx, user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (s *Server) adminRevokeSession(w http.ResponseWriter, r *http.Request) {
	sessionID, err := uuid.Parse(chi.URLParam(r, "sessionID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "sessionID 无效")
		return
	}
	ctx := r.Context()
	session, err := s.st.SessionByID(ctx, sessionID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "会话不存在")
		return
	}
	if !s.authorizeAdmin(w, r, session.TenantID, "identity.user.session.revoke") {
		return
	}
	if err := s.revokeSession(ctx, r, session, "administrator_revoked"); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.dispatchBackchannelLogout(ctx, session)
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

type clientRequest struct {
	TenantID                         uuid.UUID `json:"tenant_id"`
	ClientID                         string    `json:"client_id"`
	Name                             string    `json:"name"`
	RedirectURIs                     []string  `json:"redirect_uris"`
	PostLogoutRedirectURIs           []string  `json:"post_logout_redirect_uris"`
	GrantTypes                       []string  `json:"grant_types"`
	Scopes                           []string  `json:"scopes"`
	IsPublic                         bool      `json:"is_public"`
	BackchannelLogoutURI             string    `json:"backchannel_logout_uri"`
	BackchannelLogoutSessionRequired bool      `json:"backchannel_logout_session_required"`
}

func (s *Server) adminCreateClient(w http.ResponseWriter, r *http.Request) {
	var request clientRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "oidc.client.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	if request.ClientID == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "client_id 必填")
		return
	}
	if request.Name == "" {
		request.Name = request.ClientID
	}
	request.GrantTypes = normalizeClientValues(request.GrantTypes)
	if len(request.GrantTypes) == 0 {
		request.GrantTypes = []string{"authorization_code"}
	}
	if clientGrantsRequireRedirects(request.GrantTypes) && len(request.RedirectURIs) == 0 {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "authorization_code 客户端需要 redirect_uris")
		return
	}
	if len(request.Scopes) == 0 {
		request.Scopes = defaultClientScopes(request.GrantTypes)
	}
	if request.PostLogoutRedirectURIs == nil {
		request.PostLogoutRedirectURIs = []string{}
	}
	client := &store.Client{
		ID:                               id.New(),
		TenantID:                         request.TenantID,
		ClientID:                         request.ClientID,
		Name:                             request.Name,
		IsPublic:                         request.IsPublic,
		RedirectURIs:                     request.RedirectURIs,
		PostLogoutRedirectURIs:           request.PostLogoutRedirectURIs,
		GrantTypes:                       request.GrantTypes,
		Scopes:                           request.Scopes,
		RequirePKCE:                      true,
		BackchannelLogoutURI:             request.BackchannelLogoutURI,
		BackchannelLogoutSessionRequired: request.BackchannelLogoutSessionRequired,
		CreatedAt:                        s.now().UTC(),
	}
	secret := ""
	if !request.IsPublic {
		generated, err := randomToken()
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		secret = generated
		digest := sha256.Sum256([]byte(generated))
		client.SecretHash = digest[:]
	}
	if err := validateClientSettings(client); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_client_metadata", err.Error())
		return
	}
	err := s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.CreateClient(r.Context(), client); err != nil {
			return err
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "oidc.client.created", TargetType: "client", TargetID: client.ClientID,
			Outcome: "success", Detail: map[string]any{"redirect_uris": request.RedirectURIs, "public": request.IsPublic},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "client_id 已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"client_id": client.ClientID, "client_secret": secret, "is_public": client.IsPublic,
	})
}

func (s *Server) adminListClients(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "oidc.client.manage") {
		return
	}
	clients, err := s.st.ListClients(r.Context(), tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	out := make([]map[string]any, 0, len(clients))
	for _, client := range clients {
		out = append(out, map[string]any{
			"client_id": client.ClientID, "name": client.Name, "is_public": client.IsPublic,
			"redirect_uris": client.RedirectURIs, "grant_types": client.GrantTypes,
			"scopes": client.Scopes, "backchannel_logout_uri": client.BackchannelLogoutURI,
		})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"clients": out})
}

func (s *Server) adminDeleteClient(w http.ResponseWriter, r *http.Request) {
	clientID := chi.URLParam(r, "clientID")
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "oidc.client.manage") {
		return
	}
	ctx := r.Context()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteClient(ctx, tenantID, clientID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "oidc.client.deleted", TargetType: "client", TargetID: clientID, Outcome: "success",
		})
	})
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "客户端不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

type clientRegistrationTokenRequest struct {
	TenantID uuid.UUID `json:"tenant_id"`
	Label    string    `json:"label"`
}

func (s *Server) adminCreateClientRegistrationToken(w http.ResponseWriter, r *http.Request) {
	var request clientRegistrationTokenRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "oidc.client.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	token, err := randomToken()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	record := &store.ClientRegistrationToken{
		ID: id.New(), TenantID: request.TenantID, Label: strings.TrimSpace(request.Label),
		CreatedAt: s.now().UTC(),
	}
	if principal := principalFrom(r.Context()); principal.Kind == "user" {
		if userID, err := uuid.Parse(principal.ID); err == nil {
			record.CreatedBy = &userID
		}
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.CreateClientRegistrationToken(r.Context(), record, hashToken(token)); err != nil {
			return err
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "oidc.client.registration_token.created", TargetType: "registration_token",
			TargetID: record.ID.String(), Outcome: "success", Detail: map[string]any{"label": record.Label},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"id": record.ID, "tenant_id": record.TenantID, "label": record.Label,
		"created_at": record.CreatedAt, "token": token,
	})
}

func (s *Server) adminListClientRegistrationTokens(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "oidc.client.manage") {
		return
	}
	tokens, err := s.st.ListClientRegistrationTokens(r.Context(), tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) adminRevokeClientRegistrationToken(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "oidc.client.manage") {
		return
	}
	tokenID, err := uuid.Parse(chi.URLParam(r, "tokenID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "令牌标识无效")
		return
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.RevokeClientRegistrationToken(r.Context(), tenantID, tokenID, s.now().UTC()); err != nil {
			return err
		}
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &tenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "oidc.client.registration_token.revoked", TargetType: "registration_token",
			TargetID: tokenID.String(), Outcome: "success",
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "令牌不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

type spaceBindingRequest struct {
	SubjectKind string    `json:"subject_kind"`
	SubjectID   uuid.UUID `json:"subject_id"`
	PowerLevel  int       `json:"power_level"`
}

type spaceRequest struct {
	TenantID    uuid.UUID             `json:"tenant_id"`
	Key         string                `json:"key"`
	Name        string                `json:"name"`
	EncryptRoom bool                  `json:"encrypt_room"`
	Bindings    []spaceBindingRequest `json:"bindings"`
}

func (s *Server) adminCreateSpace(w http.ResponseWriter, r *http.Request) {
	var request spaceRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "collab.space.manage") {
		return
	}
	if !s.requireTenant(w, r, request.TenantID) {
		return
	}
	ctx := r.Context()
	level, err := s.st.E2EEPolicy(ctx, request.TenantID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	content, err := policy.EncryptionContent(level, request.EncryptRoom)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusConflict, "e2ee_forbidden", "当前租户策略禁止创建加密空间")
		return
	}
	now := s.now().UTC()
	space := &store.Space{
		ID: id.New(), TenantID: request.TenantID, Key: request.Key, Name: request.Name,
		Status: "pending", Encrypted: content != nil, CreatedAt: now, UpdatedAt: now,
	}
	bindings := make([]store.SpaceBinding, 0, len(request.Bindings))
	for _, binding := range request.Bindings {
		switch binding.SubjectKind {
		case "org_unit", "group", "role":
		default:
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "subject_kind 必须是 org_unit、group 或 role")
			return
		}
		if binding.PowerLevel < 0 || binding.PowerLevel > 100 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "power_level 必须在 0 到 100 之间")
			return
		}
		bindings = append(bindings, store.SpaceBinding{
			SpaceID: space.ID, SubjectKind: binding.SubjectKind,
			SubjectID: binding.SubjectID, PowerLevel: binding.PowerLevel,
		})
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateSpace(ctx, space); err != nil {
			return err
		}
		if err := tx.ReplaceSpaceBindings(ctx, space.ID, bindings); err != nil {
			return err
		}
		actor := grantedBy(r)
		actorIDValue := uuid.Nil
		if actor != nil {
			actorIDValue = *actor
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "collab.space.created", TargetType: "space", TargetID: space.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"key": space.Key, "e2ee_policy": level, "encrypted": content != nil,
			},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindSpaceCreated, events.AggregateSpace, space.ID, &request.TenantID, events.SpaceCreated{
			SpaceID: space.ID, TenantID: request.TenantID, Key: space.Key, Name: space.Name,
			EncryptRoom: content != nil, ActorID: actorIDValue,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			platform.WriteProblem(w, r, http.StatusConflict, "conflict", "空间标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"space_id": space.ID, "status": space.Status, "encrypted": content != nil,
	})
}

func (s *Server) adminListSpaces(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "collab.space.manage") {
		return
	}
	spaces, err := s.st.ListSpaces(r.Context(), tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"spaces": spaces})
}

func (s *Server) adminGetE2EEPolicy(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(r.URL.Query().Get("tenant_id"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "policy.e2ee.read") {
		return
	}
	var spaceID *uuid.UUID
	if raw := r.URL.Query().Get("space_id"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "space_id 无效")
			return
		}
		spaceID = &parsed
	}
	level, err := s.st.E2EEPolicy(r.Context(), tenantID, spaceID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"tenant_id": tenantID, "space_id": spaceID, "policy": level,
	})
}

type e2eePolicyRequest struct {
	TenantID  uuid.UUID  `json:"tenant_id"`
	ScopeKind string     `json:"scope_kind"`
	ScopeID   *uuid.UUID `json:"scope_id"`
	Policy    string     `json:"policy"`
}

func (s *Server) adminPutE2EEPolicy(w http.ResponseWriter, r *http.Request) {
	var request e2eePolicyRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "policy.e2ee.write") {
		return
	}
	if request.ScopeKind == "" {
		request.ScopeKind = "tenant"
	}
	switch request.ScopeKind {
	case "tenant":
		request.ScopeID = nil
	case "space":
		if request.ScopeID == nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "空间策略必须提供 scope_id")
			return
		}
	default:
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "scope_kind 必须是 tenant 或 space")
		return
	}
	level, err := policy.ParseLevel(request.Policy)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "policy 必须是 required、allowed 或 forbidden")
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	actor := grantedBy(r)
	actorIDValue := uuid.Nil
	if actor != nil {
		actorIDValue = *actor
	}
	var previous policy.Level
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		var err error
		previous, err = tx.SetE2EEPolicy(ctx, request.TenantID, request.ScopeKind, request.ScopeID, level, actor, now)
		if err != nil {
			return err
		}
		targetType, targetID := "tenant", request.TenantID.String()
		if request.ScopeKind == "space" && request.ScopeID != nil {
			targetType, targetID = "space", request.ScopeID.String()
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "policy.e2ee.changed", TargetType: targetType, TargetID: targetID,
			Outcome: "success", Detail: map[string]any{
				"scope_kind": request.ScopeKind, "scope_id": request.ScopeID,
				"previous": previous, "current": level, "effective_at": now,
			},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindE2EEPolicyChanged, events.AggregatePolicy, request.TenantID, &request.TenantID, events.E2EEPolicyChanged{
			TenantID: request.TenantID, ScopeKind: request.ScopeKind, ScopeID: request.ScopeID,
			Previous: string(previous), Current: string(level), ActorID: actorIDValue, EffectiveAt: now,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"previous": previous, "current": level})
}

type mfaPolicyRequest struct {
	TenantID    uuid.UUID  `json:"tenant_id"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeID     *uuid.UUID `json:"scope_id"`
	Requirement string     `json:"requirement"`
	Triggers    []string   `json:"triggers"`
}

func (s *Server) adminPutMFAPolicy(w http.ResponseWriter, r *http.Request) {
	var request mfaPolicyRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.authorizeAdmin(w, r, request.TenantID, "policy.mfa.write") {
		return
	}
	if request.ScopeKind == "" {
		request.ScopeKind = "tenant"
	}
	switch request.ScopeKind {
	case "tenant":
		request.ScopeID = nil
	case "role":
		if request.ScopeID == nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "角色策略必须提供 scope_id")
			return
		}
	default:
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "scope_kind 必须是 tenant 或 role")
		return
	}
	requirement, err := policy.ParseRequirement(request.Requirement)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "requirement 必须是 required、optional 或 disabled")
		return
	}
	valid := map[policy.Trigger]struct{}{
		policy.TriggerNewDevice: {}, policy.TriggerGeoAnomaly: {}, policy.TriggerSensitiveOp: {},
	}
	for _, trigger := range request.Triggers {
		if _, ok := valid[policy.Trigger(trigger)]; !ok {
			platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "未知的触发条件: %s", trigger)
			return
		}
	}
	ctx := r.Context()
	actor := grantedBy(r)
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetMFAPolicy(ctx, request.TenantID, request.ScopeKind, request.ScopeID, requirement, request.Triggers, actor, s.now().UTC()); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &request.TenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "policy.mfa.changed", TargetType: "policy", TargetID: request.TenantID.String(),
			Outcome: "success", Detail: map[string]any{
				"scope_kind": request.ScopeKind, "scope_id": request.ScopeID,
				"requirement": requirement, "triggers": request.Triggers,
			},
		}); err != nil {
			return err
		}
		actorIDValue := uuid.Nil
		if actor != nil {
			actorIDValue = *actor
		}
		return s.publish(tx, events.KindMFAPolicyChanged, events.AggregatePolicy, request.TenantID, &request.TenantID, events.MFAPolicyChanged{
			TenantID: request.TenantID, ScopeKind: request.ScopeKind, ScopeID: request.ScopeID,
			Requirement: string(requirement), Triggers: request.Triggers, ActorID: actorIDValue,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"requirement": requirement, "triggers": request.Triggers})
}

func (s *Server) adminEvents(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	after := int64(0)
	if raw := r.URL.Query().Get("after"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "after 必须是非负整数")
			return
		}
		after = parsed
	}
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 1000 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 1000 之间")
			return
		}
		limit = parsed
	}
	var tenantID *uuid.UUID
	if principal.Kind == "user" {
		tenantID = principal.TenantID
		if tenantID == nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
			return
		}
		userID, err := uuid.Parse(principal.ID)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
			return
		}
		permissions, err := s.st.EffectivePermissions(r.Context(), *tenantID, userID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !permissions.Has("audit.read") {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 audit.read")
			return
		}
	} else if raw := r.URL.Query().Get("tenant_id"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
			return
		}
		tenantID = &parsed
	}
	eventsList, err := s.st.EventsAfter(r.Context(), after, limit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	out := make([]map[string]any, 0, len(eventsList))
	next := after
	for _, event := range eventsList {
		next = event.Seq
		if tenantID != nil && (event.TenantID == nil || *event.TenantID != *tenantID) {
			continue
		}
		out = append(out, map[string]any{
			"sequence": event.Seq, "event_id": event.ID, "kind": event.Kind,
			"tenant_id": event.TenantID, "aggregate_type": event.AggregateType,
			"aggregate_id": event.AggregateID, "payload": event.Payload, "occurred_at": event.OccurredAt,
		})
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"events": out, "next_cursor": next})
}

// adminDeadLetters exposes recorded Matrix application failures. Replay and clearing are
// deliberately not implemented; the sync consumer keeps its cursor and retries the event.
func (s *Server) adminDeadLetters(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	query := r.URL.Query()
	after := int64(0)
	if raw := query.Get("after"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "after 必须是非负整数")
			return
		}
		after = parsed
	}
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 1000 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 1000 之间")
			return
		}
		limit = parsed
	}
	var tenantID *uuid.UUID
	if principal.Kind == "user" {
		if principal.TenantID == nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
			return
		}
		tenantID = principal.TenantID
		userID, err := uuid.Parse(principal.ID)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
			return
		}
		permissions, err := s.st.EffectivePermissions(r.Context(), *tenantID, userID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !permissions.Has("audit.read") {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 audit.read")
			return
		}
	} else if raw := query.Get("tenant_id"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
			return
		}
		tenantID = &parsed
	}
	deadLetters, err := s.st.MatrixDeadLetters(r.Context(), after, tenantID, limit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	next := after
	for _, dead := range deadLetters {
		next = dead.ID
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"dead_letters": deadLetters, "next_cursor": next,
	})
}

// adminDeadLetterPermission resolves the tenant filter and permission of a dead-letter mutation.
func (s *Server) adminDeadLetterPermission(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return uuid.Nil, true
	}
	if principal.TenantID == nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
		return uuid.Nil, false
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
		return uuid.Nil, false
	}
	permissions, err := s.st.EffectivePermissions(r.Context(), *principal.TenantID, userID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return uuid.Nil, false
	}
	if !permissions.Has("sync.dead_letter.manage") {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 sync.dead_letter.manage")
		return uuid.Nil, false
	}
	return *principal.TenantID, true
}

// syncMutationError maps consumer-lock contention to a retryable conflict.
func (s *Server) syncMutationError(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, store.ErrConsumerLocked) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		platform.WriteProblem(w, r, http.StatusConflict, "sync_busy", "同步消费者正在运行，请稍后重试")
		return true
	}
	return false
}

func (s *Server) adminClearDeadLetter(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "deadLetterID"), 10, 64)
	if err != nil || id <= 0 {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "死信标识无效")
		return
	}
	tenantID, ok := s.adminDeadLetterPermission(w, r)
	if !ok {
		return
	}
	principal := principalFrom(r.Context())
	var tenantFilter *uuid.UUID
	if principal.Kind == "user" {
		tenantFilter = &tenantID
	}
	ctx := r.Context()
	var dead *store.MatrixDeadLetter
	err = s.st.InConsumerLockTx(ctx, s.cfg.Sync.ConsumerName, true, func(tx *store.Store) error {
		found, err := tx.MatrixDeadLetterByID(ctx, id, tenantFilter)
		if err != nil {
			return err
		}
		dead = found
		deleted, err := tx.DeleteMatrixDeadLetter(ctx, id, tenantFilter)
		if err != nil {
			return err
		}
		if !deleted {
			return store.ErrNotFound
		}
		actorType, actorID := s.adminAuditActor(r)
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: dead.TenantID, ActorType: actorType, ActorID: actorID,
			Action: "sync.dead_letter.cleared", TargetType: "matrix_dead_letter",
			TargetID: strconv.FormatInt(dead.ID, 10), Outcome: "success",
			Detail: map[string]any{"event_seq": dead.EventSeq, "event_id": dead.EventID, "kind": dead.Kind, "handler": dead.Handler},
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "死信不存在")
			return
		}
		if s.syncMutationError(w, r, err) {
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "dead_letter_id": dead.ID})
}

func (s *Server) adminReplayDeadLetter(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "deadLetterID"), 10, 64)
	if err != nil || id <= 0 {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "死信标识无效")
		return
	}
	s.replayDeadLetters(w, r, []int64{id})
}

type deadLetterReplayRequest struct {
	IDs []int64 `json:"ids"`
}

func (s *Server) adminReplayDeadLetters(w http.ResponseWriter, r *http.Request) {
	var request deadLetterReplayRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	limit := s.cfg.Sync.ReplayBatchLimit
	if len(request.IDs) > limit {
		platform.WriteProblemf(w, r, http.StatusBadRequest, "invalid_request", "一次最多重放 %d 条死信", limit)
		return
	}
	ids, err := normalizeDeadLetterIDs(request.IDs, limit)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.replayDeadLetters(w, r, ids)
}

// normalizeDeadLetterIDs rejects duplicate IDs rather than silently deduplicating them so
// the operator sees an explicit all-or-nothing validation failure.
func normalizeDeadLetterIDs(ids []int64, limit int) ([]int64, error) {
	if len(ids) == 0 {
		return nil, errors.New("ids 不能为空")
	}
	if len(ids) > limit {
		return nil, fmt.Errorf("一次最多重放 %d 条死信", limit)
	}
	seen := make(map[int64]bool, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 {
			return nil, errors.New("死信标识无效")
		}
		if seen[id] {
			return nil, errors.New("死信标识重复")
		}
		seen[id] = true
		out = append(out, id)
	}
	return out, nil
}

// replayDeadLetters rewinds once to the earliest selected event, then deletes and audits
// every selected row in one transaction. A missing row or audit failure rolls it all back.
func (s *Server) replayDeadLetters(w http.ResponseWriter, r *http.Request, ids []int64) {
	tenantID, ok := s.adminDeadLetterPermission(w, r)
	if !ok {
		return
	}
	principal := principalFrom(r.Context())
	var tenantFilter *uuid.UUID
	if principal.Kind == "user" {
		tenantFilter = &tenantID
	}
	ctx := r.Context()
	var plan store.DeadLetterReplayPlan
	var cursor int64
	err := s.st.InConsumerLockTx(ctx, s.cfg.Sync.ConsumerName, true, func(tx *store.Store) error {
		found, err := tx.MatrixDeadLettersByIDs(ctx, ids, tenantFilter)
		if err != nil {
			return err
		}
		if len(found) != len(ids) {
			return store.ErrNotFound
		}
		current, err := tx.ConsumerCursor(ctx, s.cfg.Sync.ConsumerName)
		if err != nil {
			return err
		}
		plan = store.PlanDeadLetterReplay(found, current)
		cursor, err = tx.RewindConsumer(ctx, s.cfg.Sync.ConsumerName, plan.Target, s.now().UTC())
		if err != nil {
			return err
		}
		byID := make(map[int64]store.MatrixDeadLetter, len(found))
		for _, dead := range found {
			byID[dead.ID] = dead
		}
		actorType, actorID := s.adminAuditActor(r)
		for _, deadID := range plan.IDs {
			dead := byID[deadID]
			deleted, err := tx.DeleteMatrixDeadLetter(ctx, deadID, tenantFilter)
			if err != nil {
				return err
			}
			if !deleted {
				return store.ErrNotFound
			}
			if err := s.appendAudit(ctx, tx, r, auditInput{
				TenantID: dead.TenantID, ActorType: actorType, ActorID: actorID,
				Action: "sync.dead_letter.replayed", TargetType: "matrix_dead_letter",
				TargetID: strconv.FormatInt(dead.ID, 10), Outcome: "success",
				Detail: map[string]any{
					"event_seq": dead.EventSeq, "event_id": dead.EventID, "kind": dead.Kind,
					"handler": dead.Handler, "consumer": s.cfg.Sync.ConsumerName, "cursor": cursor,
					"batch_size": len(plan.IDs),
				},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "选定死信不存在或已被处理")
			return
		}
		if s.syncMutationError(w, r, err) {
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	response := map[string]any{
		"replayed": true, "dead_letter_ids": plan.IDs, "min_event_seq": plan.MinEventSeq,
		"consumer": s.cfg.Sync.ConsumerName, "cursor": cursor,
	}
	if len(plan.IDs) == 1 {
		response["dead_letter_id"] = plan.IDs[0]
		response["event_seq"] = plan.MinEventSeq
	}
	platform.WriteJSON(w, http.StatusOK, response)
}

// adminArchiveLegalHoldTenant resolves and authorises the tenant of a legal-hold request.
func (s *Server) adminArchiveLegalHoldTenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		raw := r.URL.Query().Get("tenant_id")
		if raw == "" {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 为必填")
			return uuid.Nil, false
		}
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
			return uuid.Nil, false
		}
		return parsed, true
	}
	if principal.TenantID == nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
		return uuid.Nil, false
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
		return uuid.Nil, false
	}
	permissions, err := s.st.EffectivePermissions(r.Context(), *principal.TenantID, userID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return uuid.Nil, false
	}
	if !permissions.Has("archive.legal_hold.manage") {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 archive.legal_hold.manage")
		return uuid.Nil, false
	}
	return *principal.TenantID, true
}

type archiveLegalHoldRequest struct {
	Enabled *bool  `json:"enabled"`
	Reason  string `json:"reason"`
}

func (s *Server) adminArchiveLegalHold(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.adminArchiveLegalHoldTenant(w, r)
	if !ok {
		return
	}
	hold, err := s.st.ArchiveLegalHold(r.Context(), tenantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteJSON(w, http.StatusOK, map[string]any{"tenant_id": tenantID, "enabled": false})
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, hold)
}

func (s *Server) adminSetArchiveLegalHold(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.adminArchiveLegalHoldTenant(w, r)
	if !ok {
		return
	}
	var request archiveLegalHoldRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Enabled == nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "enabled 为必填")
		return
	}
	request.Reason = strings.TrimSpace(request.Reason)
	if request.Reason == "" || len(request.Reason) > 500 {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "reason 为必填且不超过 500 个字符")
		return
	}
	ctx := r.Context()
	if _, err := s.st.TenantByID(ctx, tenantID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "租户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	actorType, actorID := s.adminAuditActor(r)
	hold, err := s.saveArchiveLegalHold(ctx, r, tenantID, *request.Enabled, request.Reason, actorType, actorID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, hold)
}

func (s *Server) adminAudit(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	query := r.URL.Query()
	filter := store.AuditFilter{
		ActorID:      query.Get("actor_id"),
		ActionPrefix: query.Get("action"),
		TargetID:     query.Get("target_id"),
		Outcome:      query.Get("outcome"),
	}
	if raw := query.Get("after"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "after 必须是非负整数")
			return
		}
		filter.AfterSeq = parsed
	}
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 1000 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 1000 之间")
			return
		}
		filter.Limit = parsed
	}
	for _, field := range []struct {
		key    string
		target **time.Time
	}{{"from", &filter.From}, {"to", &filter.To}} {
		if raw := query.Get(field.key); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", field.key+" 必须是 RFC3339 时间")
				return
			}
			*field.target = &parsed
		}
	}
	if principal.Kind == "user" {
		if principal.TenantID == nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
			return
		}
		userID, err := uuid.Parse(principal.ID)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
			return
		}
		permissions, err := s.st.EffectivePermissions(r.Context(), *principal.TenantID, userID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !permissions.Has("audit.read") {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 audit.read")
			return
		}
		filter.TenantID = principal.TenantID
	} else if raw := query.Get("tenant_id"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 无效")
			return
		}
		filter.TenantID = &parsed
	}
	entries, err := s.st.QueryAudit(r.Context(), filter)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	next := filter.AfterSeq
	if len(entries) > 0 {
		next = entries[len(entries)-1].Seq
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries, "next_cursor": next})
}

// adminAuditVerify walks a contiguous window of the hash chain and reports its integrity.
func (s *Server) adminAuditVerify(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	if principal.Kind != "service" {
		if principal.TenantID == nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
			return
		}
		userID, err := uuid.Parse(principal.ID)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
			return
		}
		permissions, err := s.st.EffectivePermissions(r.Context(), *principal.TenantID, userID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if !permissions.Has("audit.read") {
			platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "缺少权限 audit.read")
			return
		}
	}
	from := int64(1)
	if raw := r.URL.Query().Get("from"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "from 必须是正整数")
			return
		}
		from = parsed
	}
	limit := int64(500)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 || parsed > 5000 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 5000 之间")
			return
		}
		limit = parsed
	}
	ctx := r.Context()
	predecessor, err := s.st.AuditHashBefore(ctx, from)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	previous := audit.GenesisHash[:]
	if predecessor != nil {
		previous = predecessor
	}
	entries, err := s.st.AuditWindow(ctx, from, limit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	verification := audit.VerifyFrom(entries, previous)
	lastSeq := from - 1
	if len(entries) > 0 {
		lastSeq = entries[len(entries)-1].Seq
	}
	body := map[string]any{
		"verified":  verification == nil,
		"entries":   len(entries),
		"from":      from,
		"next_from": lastSeq + 1,
	}
	if verification != nil {
		body["error"] = verification.Error()
		platform.WriteJSON(w, http.StatusConflict, body)
		return
	}
	platform.WriteJSON(w, http.StatusOK, body)
}

// adminUserPermissions answers the effective permissions inside one scope.
func (s *Server) adminUserPermissions(w http.ResponseWriter, r *http.Request) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "userID 无效")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, userID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !s.authorizeAdmin(w, r, user.TenantID, "identity.user.read") {
		return
	}
	query := r.URL.Query()
	scopeKind := query.Get("scope_kind")
	if scopeKind == "" {
		scopeKind = policy.ScopeTenant
	}
	var scopeID *uuid.UUID
	if raw := query.Get("scope_id"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "scope_id 无效")
			return
		}
		scopeID = &parsed
	}
	switch scopeKind {
	case policy.ScopeTenant:
		scopeID = nil
	case policy.ScopeOrgUnit, policy.ScopeSpace:
		if scopeID == nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "该范围必须提供 scope_id")
			return
		}
	default:
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "scope_kind 必须是 tenant、org_unit 或 space")
		return
	}
	permissions, err := s.st.EffectivePermissionsInScope(ctx, user.TenantID, user.ID, scopeKind, scopeID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "范围对象不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"user_id": user.ID, "scope_kind": scopeKind, "scope_id": scopeID,
		"permissions": permissions.Sorted(),
	})
}

// scopePermissionView pairs one organisation unit with the permissions held inside it.
type scopePermissionView struct {
	OrgUnitID   uuid.UUID `json:"org_unit_id"`
	Key         string    `json:"key"`
	Path        string    `json:"path"`
	Permissions []string  `json:"permissions"`
}

func (s *Server) unitPermissionViews(ctx context.Context, tenantID, userID uuid.UUID, units []store.OrgUnit) ([]scopePermissionView, error) {
	views := make([]scopePermissionView, 0, len(units))
	for _, unit := range units {
		permissions, err := s.st.EffectivePermissionsInScope(ctx, tenantID, userID, policy.ScopeOrgUnit, &unit.ID)
		if err != nil {
			return nil, err
		}
		views = append(views, scopePermissionView{
			OrgUnitID: unit.ID, Key: unit.Key, Path: unit.Path, Permissions: permissions.Sorted(),
		})
	}
	return views, nil
}

type auditIngestRequest struct {
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Outcome    string          `json:"outcome"`
	Detail     json.RawMessage `json:"detail"`
	TenantID   *uuid.UUID      `json:"tenant_id"`
}

// adminAuditIngest appends an audit record on behalf of a trusted backend component.
// Guards the archive: a read without a central audit record must not happen.
func (s *Server) adminAuditIngest(w http.ResponseWriter, r *http.Request) {
	principal := principalFrom(r.Context())
	if principal.Kind != "service" {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "只有服务凭据可以写入审计记录")
		return
	}
	var request auditIngestRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Action == "" || request.TargetType == "" || request.TargetID == "" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "action、target_type、target_id 均为必填")
		return
	}
	if request.Outcome == "" {
		request.Outcome = "success"
	}
	switch request.Outcome {
	case "success", "failure", "denied":
	default:
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "outcome 必须是 success、failure 或 denied")
		return
	}
	if request.Actor == "" {
		request.Actor = "service"
	}
	if len(request.Detail) == 0 {
		request.Detail = json.RawMessage(`{}`)
	}
	entry := &store.AuditEntry{
		ID:         id.New(),
		OccurredAt: s.now().UTC(),
		TenantID:   request.TenantID,
		ActorType:  "service",
		ActorID:    request.Actor,
		Action:     request.Action,
		TargetType: request.TargetType,
		TargetID:   request.TargetID,
		Outcome:    request.Outcome,
		SourceIP:   s.clientIP(r),
		RequestID:  platform.RequestIDFrom(r.Context()),
		Detail:     request.Detail,
	}
	if err := s.st.InTx(r.Context(), func(tx *store.Store) error {
		return tx.AppendAudit(r.Context(), entry)
	}); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"sequence": entry.Seq, "hash": hex.EncodeToString(entry.Hash),
	})
}
