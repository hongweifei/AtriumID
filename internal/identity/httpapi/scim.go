package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/scim"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const scimBodyLimit = 1 << 20

type scimPrincipalKey struct{}

type scimPrincipal struct {
	Token  *store.SCIMToken
	Tenant *store.Tenant
}

func scimPrincipalFrom(ctx context.Context) *scimPrincipal {
	value, _ := ctx.Value(scimPrincipalKey{}).(*scimPrincipal)
	return value
}

// mountSCIM registers the tenant-scoped SCIM 2.0 surface. Every endpoint, including
// discovery, requires a tenant SCIM bearer token; browser sessions are never accepted.
func (s *Server) mountSCIM(r chi.Router) {
	r.Route("/scim/v2/tenants/{tenantSlug}", func(sr chi.Router) {
		sr.Use(s.scimAuthenticate)
		sr.NotFound(s.scimNotFound)
		sr.MethodNotAllowed(s.scimMethodNotAllowed)
		sr.Get("/ServiceProviderConfig", s.scimServiceProviderConfig)
		sr.Get("/ResourceTypes", s.scimResourceTypes)
		sr.Get("/Schemas", s.scimSchemas)
		sr.Get("/Users", s.scimListUsers)
		sr.Post("/Users", s.scimCreateUser)
		sr.Get("/Users/{userID}", s.scimGetUser)
		sr.Put("/Users/{userID}", s.scimPutUser)
		sr.Patch("/Users/{userID}", s.scimPatchUser)
		sr.Delete("/Users/{userID}", s.scimDeleteUser)
		sr.Get("/Groups", s.scimListGroups)
		sr.Post("/Groups", s.scimCreateGroup)
		sr.Get("/Groups/{groupID}", s.scimGetGroup)
		sr.Put("/Groups/{groupID}", s.scimPutGroup)
		sr.Patch("/Groups/{groupID}", s.scimPatchGroup)
		sr.Delete("/Groups/{groupID}", s.scimDeleteGroup)
	})
}

func (s *Server) scimNotFound(w http.ResponseWriter, r *http.Request) {
	writeSCIMError(w, http.StatusNotFound, "notFound", "未知的 SCIM 端点")
}

func (s *Server) scimMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeSCIMError(w, http.StatusMethodNotAllowed, "invalidSyntax", "不支持的 HTTP 方法")
}

func (s *Server) scimAuthenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Authorization")
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-scim"`)
			writeSCIMError(w, http.StatusUnauthorized, "", "需要有效的 SCIM Bearer 令牌")
			return
		}
		token, err := s.st.SCIMTokenByHash(r.Context(), scim.HashToken(parts[1]))
		if err != nil || token.RevokedAt != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="atrium-scim", error="invalid_token"`)
			writeSCIMError(w, http.StatusUnauthorized, "", "SCIM 令牌无效或已撤销")
			return
		}
		tenant, err := s.st.TenantBySlug(r.Context(), chi.URLParam(r, "tenantSlug"))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeSCIMError(w, http.StatusNotFound, "notFound", "租户不存在")
				return
			}
			s.log.ErrorContext(r.Context(), "resolve SCIM tenant", "error", err)
			writeSCIMError(w, http.StatusInternalServerError, "", "SCIM 服务暂时不可用")
			return
		}
		if tenant.ID != token.TenantID {
			writeSCIMError(w, http.StatusForbidden, "", "SCIM 令牌不能访问其他租户")
			return
		}
		if tenant.Status != "active" {
			writeSCIMError(w, http.StatusForbidden, "", "租户已停用，SCIM 接口不可用")
			return
		}
		now := s.now().UTC()
		if token.LastUsedAt == nil || now.Sub(*token.LastUsedAt) > time.Minute {
			if err := s.st.TouchSCIMToken(r.Context(), token.ID, now); err != nil {
				s.log.WarnContext(r.Context(), "touch scim token", "error", err)
			}
		}
		principal := &scimPrincipal{Token: token, Tenant: tenant}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), scimPrincipalKey{}, principal)))
	})
}

func writeSCIMJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(payload)
}

func writeSCIMError(w http.ResponseWriter, status int, scimType, detail string) {
	writeSCIMJSON(w, status, scim.ErrorBody(status, scimType, detail))
}

func (s *Server) scimInternal(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "SCIM request failed", "error", err, "path", r.URL.Path)
	writeSCIMError(w, http.StatusInternalServerError, "", "SCIM 服务暂时不可用")
}

func (s *Server) scimBaseURL(r *http.Request) string {
	prefix := ""
	if s.cfg != nil && s.cfg.Issuer != nil && s.cfg.Issuer.String() != "" {
		prefix = strings.TrimSuffix(s.cfg.Issuer.String(), "/")
	} else {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		prefix = scheme + "://" + r.Host
	}
	return prefix + "/scim/v2/tenants/" + url.PathEscape(chi.URLParam(r, "tenantSlug"))
}

func (s *Server) scimUserResource(r *http.Request, user *store.User) scim.User {
	location := s.scimBaseURL(r) + "/Users/" + user.ID.String()
	return scim.UserResource(user.ID.String(), user.Username, user.DisplayName, user.Email,
		user.Status == "active", user.CreatedAt, user.UpdatedAt, location)
}

func (s *Server) scimGroupResource(r *http.Request, group *store.Group, members []store.GroupMemberUser) scim.Group {
	resources := make([]scim.Member, 0, len(members))
	for _, member := range members {
		display := member.DisplayName
		if display == "" {
			display = member.Username
		}
		resources = append(resources, scim.Member{Value: member.UserID.String(), Display: display})
	}
	location := s.scimBaseURL(r) + "/Groups/" + group.ID.String()
	return scim.GroupResource(group.ID.String(), group.Name, resources, group.CreatedAt, group.CreatedAt, location)
}

// --- discovery ----------------------------------------------------------------

type scimCapability struct {
	Supported bool `json:"supported"`
}

type scimBulkCapability struct {
	Supported      bool `json:"supported"`
	MaxOperations  int  `json:"maxOperations"`
	MaxPayloadSize int  `json:"maxPayloadSize"`
}

type scimFilterCapability struct {
	Supported  bool `json:"supported"`
	MaxResults int  `json:"maxResults"`
}

type scimAuthenticationScheme struct {
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SpecURI     string `json:"specUri,omitempty"`
	Primary     bool   `json:"primary"`
}

type scimServiceProviderConfigBody struct {
	Schemas               []string                   `json:"schemas"`
	Patch                 scimCapability             `json:"patch"`
	Bulk                  scimBulkCapability         `json:"bulk"`
	Filter                scimFilterCapability       `json:"filter"`
	ChangePassword        scimCapability             `json:"changePassword"`
	Sort                  scimCapability             `json:"sort"`
	ETag                  scimCapability             `json:"etag"`
	AuthenticationSchemes []scimAuthenticationScheme `json:"authenticationSchemes"`
	Meta                  scim.Meta                  `json:"meta"`
}

func (s *Server) scimServiceProviderConfig(w http.ResponseWriter, r *http.Request) {
	location := s.scimBaseURL(r) + "/ServiceProviderConfig"
	writeSCIMJSON(w, http.StatusOK, scimServiceProviderConfigBody{
		Schemas:        []string{scim.ServiceProviderConfigSchema},
		Patch:          scimCapability{Supported: true},
		Bulk:           scimBulkCapability{Supported: false},
		Filter:         scimFilterCapability{Supported: true, MaxResults: scim.MaxCount},
		ChangePassword: scimCapability{Supported: false},
		Sort:           scimCapability{Supported: false},
		ETag:           scimCapability{Supported: false},
		AuthenticationSchemes: []scimAuthenticationScheme{{
			Type: "oauthbearertoken", Name: "Bearer", Primary: true,
			Description: "租户 SCIM 令牌", SpecURI: "https://www.rfc-editor.org/rfc/rfc6750",
		}},
		Meta: scim.Meta{ResourceType: "ServiceProviderConfig", Location: location},
	})
}

type scimResourceType struct {
	Schemas     []string  `json:"schemas"`
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Endpoint    string    `json:"endpoint"`
	Description string    `json:"description"`
	Schema      string    `json:"schema"`
	Meta        scim.Meta `json:"meta"`
}

func (s *Server) scimResourceTypes(w http.ResponseWriter, r *http.Request) {
	base := s.scimBaseURL(r)
	resources := []scimResourceType{
		{
			Schemas: []string{scim.ResourceTypeSchema}, ID: "User", Name: "User", Endpoint: "/Users",
			Description: "租户用户账号", Schema: scim.UserSchema,
			Meta: scim.Meta{ResourceType: "ResourceType", Location: base + "/ResourceTypes/User"},
		},
		{
			Schemas: []string{scim.ResourceTypeSchema}, ID: "Group", Name: "Group", Endpoint: "/Groups",
			Description: "租户用户组", Schema: scim.GroupSchema,
			Meta: scim.Meta{ResourceType: "ResourceType", Location: base + "/ResourceTypes/Group"},
		},
	}
	writeSCIMJSON(w, http.StatusOK, scim.ListBody(1, len(resources), len(resources), resources))
}

type scimSchemaAttribute struct {
	Name          string                `json:"name"`
	Type          string                `json:"type"`
	MultiValued   bool                  `json:"multiValued"`
	Description   string                `json:"description"`
	Required      bool                  `json:"required"`
	CaseExact     bool                  `json:"caseExact"`
	Mutability    string                `json:"mutability"`
	Returned      string                `json:"returned"`
	Uniqueness    string                `json:"uniqueness"`
	SubAttributes []scimSchemaAttribute `json:"subAttributes,omitempty"`
}

type scimSchema struct {
	Schemas     []string              `json:"schemas"`
	ID          string                `json:"id"`
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Attributes  []scimSchemaAttribute `json:"attributes"`
	Meta        scim.Meta             `json:"meta"`
}

func schemaAttribute(name, attributeType, description, mutability, uniqueness string, multiValued, required bool) scimSchemaAttribute {
	return scimSchemaAttribute{
		Name: name, Type: attributeType, MultiValued: multiValued, Description: description,
		Required: required, CaseExact: false, Mutability: mutability, Returned: "default",
		Uniqueness: uniqueness,
	}
}

func (s *Server) scimSchemas(w http.ResponseWriter, r *http.Request) {
	base := s.scimBaseURL(r)
	userAttributes := []scimSchemaAttribute{
		schemaAttribute("userName", "string", "登录账号", "readWrite", "server", false, true),
		schemaAttribute("name", "complex", "姓名", "readWrite", "none", false, false),
		schemaAttribute("emails", "complex", "邮箱地址", "readWrite", "none", true, false),
		schemaAttribute("active", "boolean", "账号是否启用", "readWrite", "none", false, false),
	}
	userAttributes[1].SubAttributes = []scimSchemaAttribute{
		schemaAttribute("formatted", "string", "格式化姓名", "readWrite", "none", false, false),
	}
	userAttributes[2].SubAttributes = []scimSchemaAttribute{
		schemaAttribute("value", "string", "邮箱", "readWrite", "none", false, false),
		schemaAttribute("primary", "boolean", "主邮箱", "readWrite", "none", false, false),
	}
	groupAttributes := []scimSchemaAttribute{
		schemaAttribute("displayName", "string", "用户组名称", "readWrite", "none", false, true),
		schemaAttribute("members", "complex", "成员", "readWrite", "none", true, false),
	}
	groupAttributes[1].SubAttributes = []scimSchemaAttribute{
		schemaAttribute("value", "string", "用户标识", "readWrite", "none", false, false),
		schemaAttribute("display", "string", "显示名称", "readOnly", "none", false, false),
	}
	schemas := []scimSchema{
		{
			Schemas: []string{scim.SchemaSchema}, ID: scim.UserSchema, Name: "User",
			Description: "Atrium 用户账号", Attributes: userAttributes,
			Meta: scim.Meta{ResourceType: "Schema", Location: base + "/Schemas/" + scim.UserSchema},
		},
		{
			Schemas: []string{scim.SchemaSchema}, ID: scim.GroupSchema, Name: "Group",
			Description: "Atrium 用户组", Attributes: groupAttributes,
			Meta: scim.Meta{ResourceType: "Schema", Location: base + "/Schemas/" + scim.GroupSchema},
		},
	}
	writeSCIMJSON(w, http.StatusOK, scim.ListBody(1, len(schemas), len(schemas), schemas))
}

// --- users --------------------------------------------------------------------

type scimUserInput struct {
	Schemas  []string     `json:"schemas"`
	UserName string       `json:"userName"`
	Name     scim.Name    `json:"name"`
	Emails   []scim.Email `json:"emails"`
	Active   *bool        `json:"active"`
}

type scimValidationError struct {
	ScimType string
	Detail   string
}

func (e *scimValidationError) Error() string { return e.Detail }

func readSCIMBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, scimBodyLimit))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("请求体为空")
	}
	return body, nil
}

func decodeSCIMBody(r *http.Request, target any) error {
	body, err := readSCIMBody(r)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	return decoder.Decode(target)
}

func normalizeSCIMUserName(raw string) (string, error) {
	username := strings.TrimSpace(raw)
	if username == "" {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "userName 不能为空"}
	}
	if len(username) > 255 {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "userName 过长"}
	}
	for _, character := range username {
		if character < 0x20 || character == 0x7f {
			return "", &scimValidationError{ScimType: "invalidValue", Detail: "userName 含有控制字符"}
		}
	}
	return username, nil
}

func (input scimUserInput) primaryEmail() string {
	for _, email := range input.Emails {
		if email.Primary && strings.TrimSpace(email.Value) != "" {
			return strings.TrimSpace(email.Value)
		}
	}
	for _, email := range input.Emails {
		if strings.TrimSpace(email.Value) != "" {
			return strings.TrimSpace(email.Value)
		}
	}
	return ""
}

func normalizeSCIMEmail(raw string) (string, error) {
	email := strings.TrimSpace(raw)
	if email == "" {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "邮箱不能为空"}
	}
	if len(email) > 320 || strings.ContainsAny(email, " \t\r\n") {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "邮箱格式无效"}
	}
	return email, nil
}

func (s *Server) scimListUsers(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	startIndex, count, err := scim.ParsePagination(r.URL.Query().Get("startIndex"), r.URL.Query().Get("count"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	filter, err := scim.ParseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "过滤器无效或不支持")
		return
	}
	storeFilter := store.SCIMUserFilter{}
	if filter != nil {
		switch strings.ToLower(filter.Attribute) {
		case "username":
			if filter.Value == "" {
				writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "userName 过滤值不能为空")
				return
			}
			value := filter.Value
			storeFilter.UserName = &value
		case "emails.value":
			if filter.Value == "" {
				writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "emails.value 过滤值不能为空")
				return
			}
			value := filter.Value
			storeFilter.Email = &value
		case "active":
			if filter.ValueBool == nil {
				writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "active 过滤器必须使用 true 或 false")
				return
			}
			value := *filter.ValueBool
			storeFilter.Active = &value
		default:
			writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "不支持的 Users 过滤属性")
			return
		}
	}
	users, total, err := s.st.ListSCIMUsers(r.Context(), principal.Tenant.ID, storeFilter, startIndex-1, count)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	resources := make([]scim.User, 0, len(users))
	for index := range users {
		resources = append(resources, s.scimUserResource(r, &users[index]))
	}
	writeSCIMJSON(w, http.StatusOK, scim.ListBody(startIndex, len(resources), total, resources))
}

func (s *Server) scimCreateUser(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	var input scimUserInput
	if err := decodeSCIMBody(r, &input); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	username, err := normalizeSCIMUserName(input.UserName)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	displayName := strings.TrimSpace(input.Name.Formatted)
	if displayName == "" {
		displayName = username
	}
	if len(displayName) > 1024 {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", "name.formatted 过长")
		return
	}
	email := input.primaryEmail()
	if email == "" {
		email = username + "@scim.invalid"
	}
	if email, err = normalizeSCIMEmail(email); err != nil {
		writeSCIMValidation(w, err)
		return
	}
	active := true
	if input.Active != nil {
		active = *input.Active
	}
	secret, err := randomToken()
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	hash, err := auth.HashPassword(secret)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	now := s.now().UTC()
	user := &store.User{
		ID: id.New(), TenantID: principal.Tenant.ID, Username: username, Email: email,
		DisplayName: displayName, Status: "active", PasswordHash: hash,
		PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	if !active {
		user.Status = "disabled"
		user.DisabledAt = &now
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.CreateUser(r.Context(), user); err != nil {
			return err
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &principal.Tenant.ID, ActorType: "scim", ActorID: scimActor(principal),
			Action: "scim.user.created", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"username": user.Username, "active": active},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserCreated, events.AggregateUser, user.ID, &principal.Tenant.ID, events.UserCreated{
			UserID: user.ID, TenantID: principal.Tenant.ID, Username: user.Username,
			Email: user.Email, DisplayName: user.DisplayName,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", "userName 或邮箱已存在")
			return
		}
		s.scimInternal(w, r, err)
		return
	}
	writeSCIMJSON(w, http.StatusCreated, s.scimUserResource(r, user))
}

func writeSCIMValidation(w http.ResponseWriter, err error) {
	var validation *scimValidationError
	if errors.As(err, &validation) {
		writeSCIMError(w, http.StatusBadRequest, validation.ScimType, validation.Detail)
		return
	}
	writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
}

func scimActor(principal *scimPrincipal) string {
	if principal == nil || principal.Token == nil {
		return "scim"
	}
	return "scim:" + principal.Token.ID.String()
}

func (s *Server) loadSCIMUser(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) (*store.User, bool) {
	userID, err := uuid.Parse(chi.URLParam(r, "userID"))
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "notFound", "用户不存在")
		return nil, false
	}
	user, err := s.st.UserByID(r.Context(), userID)
	if err != nil || user.TenantID != tenantID {
		if err == nil || errors.Is(err, store.ErrNotFound) {
			writeSCIMError(w, http.StatusNotFound, "notFound", "用户不存在")
			return nil, false
		}
		s.scimInternal(w, r, err)
		return nil, false
	}
	return user, true
}

func (s *Server) scimGetUser(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	user, ok := s.loadSCIMUser(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	writeSCIMJSON(w, http.StatusOK, s.scimUserResource(r, user))
}

func (s *Server) scimPutUser(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	user, ok := s.loadSCIMUser(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	var input scimUserInput
	if err := decodeSCIMBody(r, &input); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	username, err := normalizeSCIMUserName(input.UserName)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	displayName := strings.TrimSpace(input.Name.Formatted)
	if displayName == "" {
		displayName = username
	}
	email := input.primaryEmail()
	if email == "" {
		email = user.Email
	}
	if email, err = normalizeSCIMEmail(email); err != nil {
		writeSCIMValidation(w, err)
		return
	}
	active := true
	if input.Active != nil {
		active = *input.Active
	}
	s.applySCIMUserUpdate(w, r, user, username, email, displayName, active)
}

func (s *Server) scimPatchUser(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	user, ok := s.loadSCIMUser(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	body, err := readSCIMBody(r)
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	operations, err := scim.ParsePatch(body)
	if err != nil {
		writeSCIMOperationError(w, err)
		return
	}
	changes, err := scim.ApplyUserPatch(scim.UserValues{
		UserName: user.Username, DisplayName: user.DisplayName, Email: user.Email,
		Active: user.Status == "active",
	}, operations)
	if err != nil {
		writeSCIMOperationError(w, err)
		return
	}
	username := user.Username
	if changes.UserName != nil {
		username, err = normalizeSCIMUserName(*changes.UserName)
		if err != nil {
			writeSCIMValidation(w, err)
			return
		}
	}
	displayName := user.DisplayName
	if changes.DisplayName != nil {
		displayName = strings.TrimSpace(*changes.DisplayName)
		if displayName == "" {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", "name.formatted 不能为空")
			return
		}
	}
	email := user.Email
	if changes.Email != nil {
		email, err = normalizeSCIMEmail(*changes.Email)
		if err != nil {
			writeSCIMValidation(w, err)
			return
		}
	}
	active := user.Status == "active"
	if changes.Active != nil {
		active = *changes.Active
	}
	s.applySCIMUserUpdate(w, r, user, username, email, displayName, active)
}

func writeSCIMOperationError(w http.ResponseWriter, err error) {
	var operation *scim.OperationError
	if errors.As(err, &operation) {
		writeSCIMError(w, http.StatusBadRequest, operation.ScimType, operation.Detail)
		return
	}
	writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
}

func (s *Server) applySCIMUserUpdate(w http.ResponseWriter, r *http.Request, user *store.User, username, email, displayName string, active bool) {
	tenantID := user.TenantID
	if user.Status == "archived" {
		writeSCIMError(w, http.StatusConflict, "invalidValue", "已归档账号不能通过 SCIM 修改")
		return
	}
	profileChanged := user.Username != username || user.Email != email || user.DisplayName != displayName
	wasActive := user.Status == "active"
	activeChanged := wasActive != active
	if !profileChanged && !activeChanged {
		writeSCIMJSON(w, http.StatusOK, s.scimUserResource(r, user))
		return
	}
	now := s.now().UTC()
	changed := make([]string, 0, 4)
	if user.Username != username {
		changed = append(changed, "userName")
	}
	if user.DisplayName != displayName {
		changed = append(changed, "name.formatted")
	}
	if user.Email != email {
		changed = append(changed, "emails")
	}
	if activeChanged {
		changed = append(changed, "active")
	}
	var revoked []uuid.UUID
	err := s.st.InTx(r.Context(), func(tx *store.Store) error {
		if profileChanged {
			if err := tx.UpdateUserSCIMProfile(r.Context(), user.ID, username, email, displayName, now); err != nil {
				return err
			}
		}
		if activeChanged {
			if active {
				if err := tx.SetUserStatus(r.Context(), user.ID, "active", now, nil); err != nil {
					return err
				}
			} else {
				if err := tx.SetUserStatus(r.Context(), user.ID, "disabled", now, nil); err != nil {
					return err
				}
				sessions, err := tx.RevokeUserSessions(r.Context(), tenantID, user.ID, "scim_disabled", now)
				if err != nil {
					return err
				}
				revoked = sessions
				if err := tx.RevokeRefreshByUser(r.Context(), tenantID, user.ID, "scim_disabled", now); err != nil {
					return err
				}
			}
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &tenantID, ActorType: "scim", ActorID: scimActor(scimPrincipalFrom(r.Context())),
			Action: "scim.user.updated", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"username": username, "changed": changed, "active": active},
		}); err != nil {
			return err
		}
		if profileChanged {
			if err := s.publish(tx, events.KindUserProfileUpdated, events.AggregateUser, user.ID, &tenantID, events.UserProfileUpdated{
				UserID: user.ID, TenantID: tenantID, DisplayName: displayName,
			}); err != nil {
				return err
			}
		}
		if activeChanged && !active {
			return s.publish(tx, events.KindUserDisabled, events.AggregateUser, user.ID, &tenantID, events.UserLifecycle{
				UserID: user.ID, TenantID: tenantID, OccurredAt: now, Reason: "scim",
			})
		}
		return nil
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", "userName 或邮箱已存在")
			return
		}
		s.scimInternal(w, r, err)
		return
	}
	for _, sessionID := range revoked {
		if session, err := s.st.SessionByID(r.Context(), sessionID); err == nil {
			s.dispatchBackchannelLogout(r.Context(), session)
		}
	}
	updated, err := s.st.UserByID(r.Context(), user.ID)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	writeSCIMJSON(w, http.StatusOK, s.scimUserResource(r, updated))
}

func (s *Server) scimDeleteUser(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	user, ok := s.loadSCIMUser(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	if user.Status == "archived" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	now := s.now().UTC()
	purgeAfter := now.Add(90 * 24 * time.Hour)
	if s.cfg != nil && s.cfg.ArchivePurgeAfter > 0 {
		purgeAfter = now.Add(s.cfg.ArchivePurgeAfter)
	}
	var revoked []uuid.UUID
	err := s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.SetUserStatus(r.Context(), user.ID, "archived", now, &purgeAfter); err != nil {
			return err
		}
		sessions, err := tx.RevokeUserSessions(r.Context(), user.TenantID, user.ID, "scim_deleted", now)
		if err != nil {
			return err
		}
		revoked = sessions
		if err := tx.RevokeRefreshByUser(r.Context(), user.TenantID, user.ID, "scim_deleted", now); err != nil {
			return err
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &user.TenantID, ActorType: "scim", ActorID: scimActor(principal),
			Action: "scim.user.deleted", TargetType: "user", TargetID: user.ID.String(),
			Outcome: "success", Detail: map[string]any{"username": user.Username, "mode": "archived"},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindUserArchived, events.AggregateUser, user.ID, &user.TenantID, events.UserLifecycle{
			UserID: user.ID, TenantID: user.TenantID, OccurredAt: now, Reason: "scim",
		})
	})
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	for _, sessionID := range revoked {
		if session, err := s.st.SessionByID(r.Context(), sessionID); err == nil {
			s.dispatchBackchannelLogout(r.Context(), session)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- groups -------------------------------------------------------------------

type scimGroupInput struct {
	Schemas     []string      `json:"schemas"`
	DisplayName string        `json:"displayName"`
	Members     []scim.Member `json:"members"`
}

func normalizeSCIMDisplayName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "displayName 不能为空"}
	}
	if len(name) > 255 {
		return "", &scimValidationError{ScimType: "invalidValue", Detail: "displayName 过长"}
	}
	return name, nil
}

func (s *Server) scimResolveMembers(r *http.Request, tenantID uuid.UUID, members []scim.Member) ([]uuid.UUID, error) {
	seen := map[uuid.UUID]struct{}{}
	out := make([]uuid.UUID, 0, len(members))
	for _, member := range members {
		userID, err := uuid.Parse(strings.TrimSpace(member.Value))
		if err != nil {
			return nil, &scimValidationError{ScimType: "invalidValue", Detail: fmt.Sprintf("成员标识无效: %s", member.Value)}
		}
		if _, ok := seen[userID]; ok {
			continue
		}
		user, err := s.st.UserByID(r.Context(), userID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, &scimValidationError{ScimType: "invalidValue", Detail: fmt.Sprintf("成员不存在: %s", member.Value)}
			}
			return nil, err
		}
		if user.TenantID != tenantID {
			return nil, &scimValidationError{ScimType: "invalidValue", Detail: fmt.Sprintf("成员不属于当前租户: %s", member.Value)}
		}
		seen[userID] = struct{}{}
		out = append(out, userID)
	}
	return out, nil
}

func scimGroupKey(name string) string {
	var builder strings.Builder
	lastDash := false
	for _, character := range strings.ToLower(name) {
		switch {
		case character >= 'a' && character <= 'z', character >= '0' && character <= '9',
			character == '.', character == '_', character == '-':
			builder.WriteRune(character)
			lastDash = character == '-'
		default:
			if !lastDash && builder.Len() > 0 {
				builder.WriteByte('-')
				lastDash = true
			}
		}
		if builder.Len() >= 48 {
			break
		}
	}
	key := strings.Trim(builder.String(), "-.")
	if key == "" {
		key = "group"
	}
	return key
}

func (s *Server) scimAvailableGroupKey(r *http.Request, tenantID uuid.UUID, displayName string) (string, error) {
	base := scimGroupKey(displayName)
	for attempt := range 6 {
		candidate := base
		if attempt > 0 {
			candidate = base + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:8]
		}
		_, err := s.st.GroupByKey(r.Context(), tenantID, candidate)
		if err == nil {
			continue
		}
		if errors.Is(err, store.ErrNotFound) {
			return candidate, nil
		}
		return "", err
	}
	return base + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12], nil
}

func (s *Server) scimMembersMap(r *http.Request, tenantID uuid.UUID, groupIDs []uuid.UUID) (map[uuid.UUID][]store.GroupMemberUser, error) {
	return s.st.GroupMembersForGroups(r.Context(), tenantID, groupIDs)
}

func (s *Server) scimListGroups(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	startIndex, count, err := scim.ParsePagination(r.URL.Query().Get("startIndex"), r.URL.Query().Get("count"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidValue", err.Error())
		return
	}
	filter, err := scim.ParseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "过滤器无效或不支持")
		return
	}
	storeFilter := store.SCIMGroupFilter{}
	if filter != nil {
		switch strings.ToLower(filter.Attribute) {
		case "displayname":
			if filter.Value == "" {
				writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "displayName 过滤值不能为空")
				return
			}
			value := filter.Value
			storeFilter.DisplayName = &value
		default:
			writeSCIMError(w, http.StatusBadRequest, "invalidFilter", "不支持的 Groups 过滤属性")
			return
		}
	}
	groups, total, err := s.st.ListSCIMGroups(r.Context(), principal.Tenant.ID, storeFilter, startIndex-1, count)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(groups))
	for _, group := range groups {
		ids = append(ids, group.ID)
	}
	members, err := s.scimMembersMap(r, principal.Tenant.ID, ids)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	resources := make([]scim.Group, 0, len(groups))
	for index := range groups {
		resources = append(resources, s.scimGroupResource(r, &groups[index], members[groups[index].ID]))
	}
	writeSCIMJSON(w, http.StatusOK, scim.ListBody(startIndex, len(resources), total, resources))
}

func (s *Server) scimCreateGroup(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	var input scimGroupInput
	if err := decodeSCIMBody(r, &input); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	displayName, err := normalizeSCIMDisplayName(input.DisplayName)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	memberIDs, err := s.scimResolveMembers(r, principal.Tenant.ID, input.Members)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	key, err := s.scimAvailableGroupKey(r, principal.Tenant.ID, displayName)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	now := s.now().UTC()
	group := &store.Group{ID: id.New(), TenantID: principal.Tenant.ID, Key: key, Name: displayName, CreatedAt: now}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.CreateGroup(r.Context(), group); err != nil {
			return err
		}
		for _, userID := range memberIDs {
			if _, err := tx.AddGroupMember(r.Context(), group.ID, userID, now); err != nil {
				return err
			}
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &principal.Tenant.ID, ActorType: "scim", ActorID: scimActor(principal),
			Action: "scim.group.created", TargetType: "group", TargetID: group.ID.String(),
			Outcome: "success", Detail: map[string]any{"display_name": group.Name, "members": len(memberIDs)},
		}); err != nil {
			return err
		}
		for _, userID := range memberIDs {
			if err := s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &principal.Tenant.ID, events.GroupMemberChanged{
				GroupID: group.ID, UserID: userID, TenantID: principal.Tenant.ID, Present: true,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			writeSCIMError(w, http.StatusConflict, "uniqueness", "用户组标识已存在")
			return
		}
		s.scimInternal(w, r, err)
		return
	}
	members, err := s.scimMembersMap(r, principal.Tenant.ID, []uuid.UUID{group.ID})
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	writeSCIMJSON(w, http.StatusCreated, s.scimGroupResource(r, group, members[group.ID]))
}

func (s *Server) loadSCIMGroup(w http.ResponseWriter, r *http.Request, tenantID uuid.UUID) (*store.Group, bool) {
	groupID, err := uuid.Parse(chi.URLParam(r, "groupID"))
	if err != nil {
		writeSCIMError(w, http.StatusNotFound, "notFound", "用户组不存在")
		return nil, false
	}
	group, err := s.st.GroupByID(r.Context(), tenantID, groupID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeSCIMError(w, http.StatusNotFound, "notFound", "用户组不存在")
			return nil, false
		}
		s.scimInternal(w, r, err)
		return nil, false
	}
	return group, true
}

func (s *Server) scimGetGroup(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	group, ok := s.loadSCIMGroup(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	members, err := s.scimMembersMap(r, principal.Tenant.ID, []uuid.UUID{group.ID})
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	writeSCIMJSON(w, http.StatusOK, s.scimGroupResource(r, group, members[group.ID]))
}

func (s *Server) scimPutGroup(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	group, ok := s.loadSCIMGroup(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	var input scimGroupInput
	if err := decodeSCIMBody(r, &input); err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	displayName, err := normalizeSCIMDisplayName(input.DisplayName)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	memberIDs, err := s.scimResolveMembers(r, principal.Tenant.ID, input.Members)
	if err != nil {
		writeSCIMValidation(w, err)
		return
	}
	s.applySCIMGroupUpdate(w, r, group, displayName, memberIDs)
}

func (s *Server) scimPatchGroup(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	group, ok := s.loadSCIMGroup(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	body, err := readSCIMBody(r)
	if err != nil {
		writeSCIMError(w, http.StatusBadRequest, "invalidSyntax", "请求体无法解析")
		return
	}
	operations, err := scim.ParsePatch(body)
	if err != nil {
		writeSCIMOperationError(w, err)
		return
	}
	changes, err := scim.ApplyGroupPatch(scim.GroupValues{DisplayName: group.Name}, operations)
	if err != nil {
		writeSCIMOperationError(w, err)
		return
	}
	displayName := group.Name
	if changes.DisplayName != nil {
		displayName, err = normalizeSCIMDisplayName(*changes.DisplayName)
		if err != nil {
			writeSCIMValidation(w, err)
			return
		}
	}
	current, err := s.st.GroupMemberIDs(r.Context(), group.ID)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	set := make(map[uuid.UUID]struct{}, len(current))
	for _, userID := range current {
		set[userID] = struct{}{}
	}
	for _, operation := range changes.MemberOps {
		resolved, err := s.scimResolveMembers(r, principal.Tenant.ID, operation.Members)
		if err != nil {
			writeSCIMValidation(w, err)
			return
		}
		switch operation.Kind {
		case "replace":
			set = make(map[uuid.UUID]struct{}, len(resolved))
			for _, userID := range resolved {
				set[userID] = struct{}{}
			}
		case "add":
			for _, userID := range resolved {
				set[userID] = struct{}{}
			}
		case "remove":
			for _, userID := range resolved {
				delete(set, userID)
			}
		}
	}
	memberIDs := make([]uuid.UUID, 0, len(set))
	for userID := range set {
		memberIDs = append(memberIDs, userID)
	}
	s.applySCIMGroupUpdate(w, r, group, displayName, memberIDs)
}

func (s *Server) applySCIMGroupUpdate(w http.ResponseWriter, r *http.Request, group *store.Group, displayName string, memberIDs []uuid.UUID) {
	tenantID := group.TenantID
	current, err := s.st.GroupMemberIDs(r.Context(), group.ID)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	currentSet := make(map[uuid.UUID]struct{}, len(current))
	for _, userID := range current {
		currentSet[userID] = struct{}{}
	}
	targetSet := make(map[uuid.UUID]struct{}, len(memberIDs))
	for _, userID := range memberIDs {
		targetSet[userID] = struct{}{}
	}
	added := make([]uuid.UUID, 0)
	removed := make([]uuid.UUID, 0)
	for userID := range targetSet {
		if _, ok := currentSet[userID]; !ok {
			added = append(added, userID)
		}
	}
	for userID := range currentSet {
		if _, ok := targetSet[userID]; !ok {
			removed = append(removed, userID)
		}
	}
	nameChanged := group.Name != displayName
	if !nameChanged && len(added) == 0 && len(removed) == 0 {
		members, err := s.scimMembersMap(r, tenantID, []uuid.UUID{group.ID})
		if err != nil {
			s.scimInternal(w, r, err)
			return
		}
		writeSCIMJSON(w, http.StatusOK, s.scimGroupResource(r, group, members[group.ID]))
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if nameChanged {
			if err := tx.UpdateGroupName(r.Context(), tenantID, group.ID, displayName); err != nil {
				return err
			}
		}
		for _, userID := range removed {
			if _, err := tx.RemoveGroupMember(r.Context(), group.ID, userID); err != nil {
				return err
			}
		}
		for _, userID := range added {
			if _, err := tx.AddGroupMember(r.Context(), group.ID, userID, now); err != nil {
				return err
			}
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &tenantID, ActorType: "scim", ActorID: scimActor(scimPrincipalFrom(r.Context())),
			Action: "scim.group.updated", TargetType: "group", TargetID: group.ID.String(),
			Outcome: "success", Detail: map[string]any{
				"display_name": displayName, "name_changed": nameChanged,
				"added": len(added), "removed": len(removed),
			},
		}); err != nil {
			return err
		}
		for _, userID := range removed {
			if err := s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &tenantID, events.GroupMemberChanged{
				GroupID: group.ID, UserID: userID, TenantID: tenantID, Present: false,
			}); err != nil {
				return err
			}
		}
		for _, userID := range added {
			if err := s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &tenantID, events.GroupMemberChanged{
				GroupID: group.ID, UserID: userID, TenantID: tenantID, Present: true,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if store.IsForeignKeyViolation(err) {
			writeSCIMError(w, http.StatusBadRequest, "invalidValue", "成员不存在")
			return
		}
		s.scimInternal(w, r, err)
		return
	}
	updated, err := s.st.GroupByID(r.Context(), tenantID, group.ID)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	members, err := s.scimMembersMap(r, tenantID, []uuid.UUID{group.ID})
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	writeSCIMJSON(w, http.StatusOK, s.scimGroupResource(r, updated, members[group.ID]))
}

func (s *Server) scimDeleteGroup(w http.ResponseWriter, r *http.Request) {
	principal := scimPrincipalFrom(r.Context())
	group, ok := s.loadSCIMGroup(w, r, principal.Tenant.ID)
	if !ok {
		return
	}
	memberIDs, err := s.st.GroupMemberIDs(r.Context(), group.ID)
	if err != nil {
		s.scimInternal(w, r, err)
		return
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.DeleteGroup(r.Context(), principal.Tenant.ID, group.ID); err != nil {
			return err
		}
		if err := s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID: &principal.Tenant.ID, ActorType: "scim", ActorID: scimActor(principal),
			Action: "scim.group.deleted", TargetType: "group", TargetID: group.ID.String(),
			Outcome: "success", Detail: map[string]any{"display_name": group.Name, "members": len(memberIDs)},
		}); err != nil {
			return err
		}
		for _, userID := range memberIDs {
			if err := s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &principal.Tenant.ID, events.GroupMemberChanged{
				GroupID: group.ID, UserID: userID, TenantID: principal.Tenant.ID, Present: false,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeSCIMError(w, http.StatusNotFound, "notFound", "用户组不存在")
			return
		}
		s.scimInternal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
