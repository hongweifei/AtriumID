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

	"github.com/atrium-platform/atrium/internal/identity/aggregate"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

func (s *Server) discoveryURL() string {
	if s.issuer == nil {
		return ""
	}
	return strings.TrimSuffix(s.issuer.IssuerURL(), "/") + "/.well-known/openid-configuration"
}

// clientUserPickerSize bounds the account picker; the search box above it narrows the
// tenant instead of relying on an arbitrary first-page slice.
const clientUserPickerSize = 20

// clientAuditLimit is the size of the recent-activity window on the client page.
const clientAuditLimit = 10

type consoleClientBindingRow struct {
	UserID    uuid.UUID
	RoleID    uuid.UUID
	Username  string
	RoleKey   string
	RoleName  string
	CreatedAt time.Time
}

type consoleClientData struct {
	consoleView
	Client       *store.Client
	Roles        []store.ClientRole
	Bindings     []consoleClientBindingRow
	Users        []store.User
	UserQuery    string
	UserTotal    int
	DiscoveryURL string
	NewSecret    string
	Audit        []auditRow
}

func (s *Server) tenantClient(ctx context.Context, state *consoleContext, clientID string) (*store.Client, error) {
	client, err := s.st.ClientByClientID(ctx, clientID)
	if err != nil {
		return nil, err
	}
	if client.TenantID != state.Tenant.ID {
		return nil, store.ErrNotFound
	}
	return client, nil
}

func (s *Server) clientPageData(ctx context.Context, state *consoleContext, clientID, userQuery string) (consoleClientData, error) {
	loaded, err := aggregate.LoadClient(ctx, s.st, state.Tenant.ID, clientID, clientAuditLimit)
	if err != nil {
		return consoleClientData{}, err
	}
	// The picker lists one search window instead of a silently truncated tenant dump; an
	// operator narrows it with the search box.
	users, userTotal, err := s.st.SearchUsersPage(ctx, state.Tenant.ID, strings.TrimSpace(userQuery), "active", clientUserPickerSize, 0)
	if err != nil {
		return consoleClientData{}, err
	}
	roleKeys := make(map[uuid.UUID]string, len(loaded.Roles))
	roleNames := make(map[uuid.UUID]string, len(loaded.Roles))
	for _, role := range loaded.Roles {
		roleKeys[role.ID] = role.Key
		roleNames[role.ID] = role.Name
	}
	rows := make([]consoleClientBindingRow, 0, len(loaded.Bindings))
	for _, binding := range loaded.Bindings {
		rows = append(rows, consoleClientBindingRow{
			UserID: binding.Binding.UserID, RoleID: binding.Binding.ClientRoleID,
			Username: binding.Username, RoleKey: roleKeys[binding.Binding.ClientRoleID],
			RoleName:  roleNames[binding.Binding.ClientRoleID],
			CreatedAt: binding.Binding.CreatedAt,
		})
	}
	audit, err := s.auditRows(ctx, state.Tenant.ID, loaded.Audit)
	if err != nil {
		return consoleClientData{}, err
	}
	view := s.newConsoleView(ctx, "客户端", "clients")
	return consoleClientData{
		consoleView: view, Client: loaded.Client, Roles: loaded.Roles, Bindings: rows, Users: users,
		UserQuery: strings.TrimSpace(userQuery), UserTotal: userTotal,
		DiscoveryURL: s.discoveryURL(), Audit: audit,
	}, nil
}

func (s *Server) consoleClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "oidc.client.manage") {
		return
	}
	data, err := s.clientPageData(ctx, state, chi.URLParam(r, "clientID"), r.URL.Query().Get("user_q"))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "客户端不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_client", data)
}

func (s *Server) consoleUpdateClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	existing, err := s.tenantClient(ctx, state, clientID)
	if err != nil {
		s.consoleFormRejected(w, r, "客户端不存在")
		return
	}
	updated := *existing
	updated.Name = strings.TrimSpace(r.PostFormValue("name"))
	updated.RedirectURIs = splitLines(r.PostFormValue("redirect_uris"))
	updated.PostLogoutRedirectURIs = splitLines(r.PostFormValue("post_logout_redirect_uris"))
	updated.GrantTypes = formListValues(r, "grant_types")
	updated.Scopes = formListValues(r, "scopes")
	updated.BackchannelLogoutURI = strings.TrimSpace(r.PostFormValue("backchannel_logout_uri"))
	updated.IsPublic = r.PostFormValue("public") == "true"
	newSecret := ""
	if updated.IsPublic {
		updated.SecretHash = nil
	} else if existing.IsPublic {
		generated, err := randomToken()
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		newSecret = generated
		updated.SecretHash = hashToken(generated)
	}
	if err := validateClientSettings(&updated); err != nil {
		s.renderClientError(w, r, state, clientID, err.Error())
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateClient(ctx, state.Tenant.ID, &updated); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.updated", TargetType: "client", TargetID: clientID,
			Outcome: "success", Detail: map[string]any{
				"name": updated.Name, "redirect_uris": updated.RedirectURIs,
				"post_logout_redirect_uris": updated.PostLogoutRedirectURIs,
				"grant_types":               updated.GrantTypes, "scopes": updated.Scopes,
				"backchannel_logout_uri": updated.BackchannelLogoutURI, "public": updated.IsPublic,
				"secret_rotated": newSecret != "",
			},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.clientPageData(ctx, state, clientID, "")
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.NewSecret = newSecret
	data.Notice = i18n.FromContext(ctx).T("客户端配置已保存")
	s.renderConsole(w, http.StatusOK, "console_client", data)
}

func (s *Server) renderClientError(w http.ResponseWriter, r *http.Request, state *consoleContext, clientID, message string) {
	data, err := s.clientPageData(r.Context(), state, clientID, "")
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Error = message
	s.renderConsole(w, http.StatusBadRequest, "console_client", data)
}

func (s *Server) consoleRotateClientSecret(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	client, err := s.tenantClient(ctx, state, clientID)
	if err != nil {
		s.consoleFormRejected(w, r, "客户端不存在")
		return
	}
	if client.IsPublic {
		s.consoleFormRejected(w, r, "公共客户端不使用密钥")
		return
	}
	generated, err := randomToken()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	client.SecretHash = hashToken(generated)
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.UpdateClient(ctx, state.Tenant.ID, client); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.secret_rotated", TargetType: "client", TargetID: clientID,
			Outcome: "success",
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.clientPageData(ctx, state, clientID, "")
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.NewSecret = generated
	data.Notice = i18n.FromContext(ctx).T("客户端密钥已轮换，旧密钥立即失效")
	s.renderConsole(w, http.StatusOK, "console_client", data)
}

func validClientRoleKey(key string) bool {
	if key == "" || len(key) > 64 {
		return false
	}
	for index, char := range key {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
		case char == '-' || char == '_' || char == '.':
			if index == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Server) consoleCreateClientRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	if _, err := s.tenantClient(ctx, state, clientID); err != nil {
		s.consoleFormRejected(w, r, "客户端不存在")
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" && key == "" {
		s.renderClientError(w, r, state, clientID, "请填写应用角色名称")
		return
	}
	if key == "" {
		key = roleKeyFromName(name)
	}
	if name == "" {
		name = key
	}
	if !validClientRoleKey(key) {
		s.renderClientError(w, r, state, clientID, "角色标识只能包含小写字母、数字、点、下划线和连字符")
		return
	}
	role := &store.ClientRole{
		ID: id.New(), ClientID: clientID, Key: key, Name: name,
		Description: strings.TrimSpace(r.PostFormValue("description")), CreatedAt: s.now().UTC(),
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateClientRole(ctx, role); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.role.created", TargetType: "client_role", TargetID: role.ID.String(),
			Outcome: "success", Detail: map[string]any{"client_id": clientID, "key": key},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.renderClientError(w, r, state, clientID, "该客户端已存在同名应用角色")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/clients/"+url.PathEscape(clientID), "应用角色已创建")
}

func (s *Server) consoleDeleteClientRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	if _, err := s.tenantClient(ctx, state, clientID); err != nil {
		s.consoleFormRejected(w, r, "客户端不存在")
		return
	}
	roleID, err := uuid.Parse(chi.URLParam(r, "roleID"))
	if err != nil {
		s.consoleFormRejected(w, r, "角色标识无效")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteClientRole(ctx, clientID, roleID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.role.deleted", TargetType: "client_role", TargetID: roleID.String(),
			Outcome: "success", Detail: map[string]any{"client_id": clientID},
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
	consoleRedirect(w, r, "/console/clients/"+url.PathEscape(clientID), "应用角色已删除")
}

func (s *Server) consoleBindClientRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	userID, userErr := uuid.Parse(r.PostFormValue("user_id"))
	roleID, roleErr := uuid.Parse(r.PostFormValue("role_id"))
	if userErr != nil || roleErr != nil {
		s.consoleFormRejected(w, r, "用户或角色标识无效")
		return
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateClientRoleBinding(ctx, state.Tenant.ID, clientID, userID, roleID, s.now().UTC()); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.role.bound", TargetType: "client_role", TargetID: roleID.String(),
			Outcome: "success", Detail: map[string]any{"client_id": clientID, "user_id": userID.String()},
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "用户或角色不属于该租户客户端")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/clients/"+url.PathEscape(clientID), "已分配应用角色")
}

func (s *Server) consoleUnbindClientRole(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	if _, err := s.tenantClient(ctx, state, clientID); err != nil {
		s.consoleFormRejected(w, r, "客户端不存在")
		return
	}
	userID, userErr := uuid.Parse(r.PostFormValue("user_id"))
	roleID, roleErr := uuid.Parse(r.PostFormValue("role_id"))
	if userErr != nil || roleErr != nil {
		s.consoleFormRejected(w, r, "用户或角色标识无效")
		return
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteClientRoleBinding(ctx, clientID, userID, roleID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.role.unbound", TargetType: "client_role", TargetID: roleID.String(),
			Outcome: "success", Detail: map[string]any{"client_id": clientID, "user_id": userID.String()},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/clients/"+url.PathEscape(clientID), "已移除应用角色")
}

func (s *Server) consoleCreateRegistrationToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	label := strings.TrimSpace(r.PostFormValue("label"))
	token, err := randomToken()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	record := &store.ClientRegistrationToken{
		ID: id.New(), TenantID: state.Tenant.ID, Label: label,
		CreatedBy: &state.User.ID, CreatedAt: s.now().UTC(),
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateClientRegistrationToken(ctx, record, hashToken(token)); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.registration_token.created", TargetType: "registration_token",
			TargetID: record.ID.String(), Outcome: "success", Detail: map[string]any{"label": label},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.clientsPageData(ctx, state)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.NewToken = token
	data.NewTokenName = label
	data.Notice = i18n.FromContext(ctx).T("注册令牌已创建，只显示一次")
	s.renderConsole(w, http.StatusCreated, "console_clients", data)
}

func (s *Server) consoleRevokeRegistrationToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	tokenID, err := uuid.Parse(chi.URLParam(r, "tokenID"))
	if err != nil {
		s.consoleFormRejected(w, r, "令牌标识无效")
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeClientRegistrationToken(ctx, state.Tenant.ID, tokenID, s.now().UTC()); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.registration_token.revoked", TargetType: "registration_token",
			TargetID: tokenID.String(), Outcome: "success",
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consoleFormRejected(w, r, "令牌不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/clients", "注册令牌已撤销")
}
