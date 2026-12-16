package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/audit"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

func (s *Server) consoleRequireView(w http.ResponseWriter, r *http.Request, state *consoleContext, permission string) bool {
	if state.Permissions.Has(permission) {
		return true
	}
	s.consoleForbiddenf(w, r, "缺少权限 %s", permission)
	return false
}

// directoryMemberPreviewSize bounds the member list shown inline for one directory
// subject; the page reports how many further accounts were not listed.
const directoryMemberPreviewSize = 20

type consoleDirectoryMember struct {
	Username string
}

type consoleDirectoryUnit struct {
	store.OrgUnit
	Members     []consoleDirectoryMember
	MemberTotal int
	More        int
}

type consoleDirectoryGroup struct {
	store.Group
	Members     []consoleDirectoryMember
	MemberTotal int
	More        int
}

type consoleDirectoryData struct {
	consoleView
	Units  []consoleDirectoryUnit
	Groups []consoleDirectoryGroup
}

// directoryMemberRows maps the store's bounded member preview into page rows.
func directoryMemberRows(members []store.DirectoryMember) []consoleDirectoryMember {
	rows := make([]consoleDirectoryMember, 0, len(members))
	for _, member := range members {
		rows = append(rows, consoleDirectoryMember{Username: member.Username})
	}
	return rows
}

func (s *Server) consoleDirectory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	units, err := s.st.ListOrgUnits(ctx, state.Tenant.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	unitIDs := make([]uuid.UUID, 0, len(units))
	for _, unit := range units {
		unitIDs = append(unitIDs, unit.ID)
	}
	unitMembers, err := s.st.OrgUnitMembers(ctx, state.Tenant.ID, unitIDs, directoryMemberPreviewSize)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	groups, err := s.st.ListGroups(ctx, state.Tenant.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	groupIDs := make([]uuid.UUID, 0, len(groups))
	for _, group := range groups {
		groupIDs = append(groupIDs, group.ID)
	}
	groupMembers, err := s.st.GroupMembers(ctx, state.Tenant.ID, groupIDs, directoryMemberPreviewSize)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	unitRows := make([]consoleDirectoryUnit, 0, len(units))
	for _, unit := range units {
		set := unitMembers[unit.ID]
		unitRows = append(unitRows, consoleDirectoryUnit{
			OrgUnit: unit, Members: directoryMemberRows(set.Members),
			MemberTotal: set.Total, More: set.Total - len(set.Members),
		})
	}
	groupRows := make([]consoleDirectoryGroup, 0, len(groups))
	for _, group := range groups {
		set := groupMembers[group.ID]
		groupRows = append(groupRows, consoleDirectoryGroup{
			Group: group, Members: directoryMemberRows(set.Members),
			MemberTotal: set.Total, More: set.Total - len(set.Members),
		})
	}
	view := s.newConsoleView(ctx, "目录", "directory")
	view.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_directory", consoleDirectoryData{
		consoleView: view, Units: unitRows, Groups: groupRows,
	})
}

func (s *Server) consoleCreateOrgUnit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "directory.org_unit.manage") {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		s.consoleFormRejected(w, r, "请填写组织单元名称")
		return
	}
	if key == "" {
		key = autoIdentifier(name, "unit")
	}
	path := "/" + key
	var parentID *uuid.UUID
	if parentKey := r.PostFormValue("parent"); parentKey != "" {
		parent, err := s.st.OrgUnitByKey(ctx, state.Tenant.ID, parentKey)
		if err != nil {
			s.consoleFormRejected(w, r, "上级组织单元不存在")
			return
		}
		parentID = &parent.ID
		path = parent.Path + "/" + key
	}
	now := s.now().UTC()
	unit := &store.OrgUnit{
		ID: id.New(), TenantID: state.Tenant.ID, ParentID: parentID,
		Key: key, Name: name, Path: path, CreatedAt: now,
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateOrgUnit(ctx, unit); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "directory.org_unit.created", TargetType: "org_unit", TargetID: unit.ID.String(),
			Outcome: "success", Detail: map[string]any{"path": unit.Path},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.consoleFormRejected(w, r, "组织单元标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/directory", "组织单元已创建")
}

func (s *Server) consoleCreateGroup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "directory.group.manage") {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		s.consoleFormRejected(w, r, "请填写用户组名称")
		return
	}
	if key == "" {
		key = autoIdentifier(name, "group")
	}
	now := s.now().UTC()
	group := &store.Group{ID: id.New(), TenantID: state.Tenant.ID, Key: key, Name: name, CreatedAt: now}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateGroup(ctx, group); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "directory.group.created", TargetType: "group", TargetID: group.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": group.Key},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.consoleFormRejected(w, r, "用户组标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/directory", "用户组已创建")
}

func (s *Server) consoleGroupMember(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "directory.group.manage") {
		return
	}
	groupKey := strings.TrimSpace(r.PostFormValue("group_key"))
	username := strings.TrimSpace(r.PostFormValue("username"))
	action := r.PostFormValue("action")
	group, err := s.st.GroupByKey(ctx, state.Tenant.ID, groupKey)
	if err != nil {
		s.consoleFormRejected(w, r, "用户组不存在")
		return
	}
	user, err := s.st.UserByUsername(ctx, state.Tenant.ID, username)
	if err != nil {
		s.consoleFormRejected(w, r, "账号不存在")
		return
	}
	now := s.now().UTC()
	present := action == "add"
	changed := false
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		var err error
		if present {
			changed, err = tx.AddGroupMember(ctx, group.ID, user.ID, now)
		} else {
			changed, err = tx.RemoveGroupMember(ctx, group.ID, user.ID)
		}
		if err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "directory.group.member_changed", TargetType: "group", TargetID: group.ID.String(),
			Outcome: "success", Detail: map[string]any{"user": username, "present": present},
		}); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return s.publish(tx, events.KindGroupMemberChanged, events.AggregateGroup, group.ID, &state.Tenant.ID, events.GroupMemberChanged{
			GroupID: group.ID, UserID: user.ID, TenantID: state.Tenant.ID, Present: present,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/directory", "组成员已更新")
}

type consolePoliciesData struct {
	consoleView
	E2EE           policy.Level
	E2EEOptions    []string
	MFA            policy.Requirement
	MFAOptions     []string
	TriggerOptions []string
	Triggers       []string
}

func (s *Server) consolePolicies(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !state.Permissions.Has("policy.e2ee.read") && !state.Permissions.Has("policy.mfa.write") {
		s.consoleForbidden(w, r, "缺少策略读取权限")
		return
	}
	level, err := s.st.E2EEPolicy(ctx, state.Tenant.ID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	requirement, _, triggers, err := s.st.MFARequirements(ctx, state.Tenant.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	triggerStrings := make([]string, 0, len(triggers))
	for _, trigger := range triggers {
		triggerStrings = append(triggerStrings, string(trigger))
	}
	view := s.newConsoleView(ctx, "策略", "policies")
	view.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_policies", consolePoliciesData{
		consoleView: view, E2EE: level,
		E2EEOptions:    []string{string(policy.LevelRequired), string(policy.LevelAllowed), string(policy.LevelForbidden)},
		MFA:            requirement,
		MFAOptions:     []string{string(policy.RequirementRequired), string(policy.RequirementOptional), string(policy.RequirementDisabled)},
		TriggerOptions: []string{string(policy.TriggerNewDevice), string(policy.TriggerGeoAnomaly), string(policy.TriggerSensitiveOp)},
		Triggers:       triggerStrings,
	})
}

func (s *Server) consolePutE2EE(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "policy.e2ee.write") {
		return
	}
	level, err := policy.ParseLevel(r.PostFormValue("policy"))
	if err != nil {
		s.consoleFormRejected(w, r, "加密策略取值无效")
		return
	}
	now := s.now().UTC()
	var previous policy.Level
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		var err error
		previous, err = tx.SetE2EEPolicy(ctx, state.Tenant.ID, policy.ScopeTenant, nil, level, &state.User.ID, now)
		if err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "policy.e2ee.changed", TargetType: "tenant", TargetID: state.Tenant.ID.String(),
			Outcome: "success", Detail: map[string]any{"previous": previous, "current": level, "scope": "tenant"},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindE2EEPolicyChanged, events.AggregatePolicy, state.Tenant.ID, &state.Tenant.ID, events.E2EEPolicyChanged{
			TenantID: state.Tenant.ID, ScopeKind: policy.ScopeTenant, Previous: string(previous),
			Current: string(level), ActorID: state.User.ID, EffectiveAt: now,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/policies", "加密策略已保存")
}

func (s *Server) consolePutMFA(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "policy.mfa.write") {
		return
	}
	requirement, err := policy.ParseRequirement(r.PostFormValue("requirement"))
	if err != nil {
		s.consoleFormRejected(w, r, "多因素策略取值无效")
		return
	}
	valid := map[string]struct{}{"new_device": {}, "geo_anomaly": {}, "sensitive_operation": {}}
	var triggers []string
	for _, trigger := range r.PostForm["triggers"] {
		if _, ok := valid[trigger]; !ok {
			s.consoleFormRejected(w, r, "触发条件无效")
			return
		}
		triggers = append(triggers, trigger)
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.SetMFAPolicy(ctx, state.Tenant.ID, policy.ScopeTenant, nil, requirement, triggers, &state.User.ID, s.now().UTC()); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "policy.mfa.changed", TargetType: "tenant", TargetID: state.Tenant.ID.String(),
			Outcome: "success", Detail: map[string]any{"requirement": requirement, "triggers": triggers},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindMFAPolicyChanged, events.AggregatePolicy, state.Tenant.ID, &state.Tenant.ID, events.MFAPolicyChanged{
			TenantID: state.Tenant.ID, ScopeKind: policy.ScopeTenant,
			Requirement: string(requirement), Triggers: triggers, ActorID: state.User.ID,
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/policies", "多因素策略已保存")
}

type consoleClientsData struct {
	consoleView
	Clients      []store.Client
	Query        string
	Status       string
	Page         int
	PageSize     int
	Total        int
	PageCount    int
	PrevURL      string
	NextURL      string
	Tokens       []store.ClientRegistrationToken
	DiscoveryURL string
	NewClientID  string
	NewSecret    string
	NewToken     string
	NewTokenName string
}

func (s *Server) clientsPageData(ctx context.Context, state *consoleContext) (consoleClientsData, error) {
	return s.clientsPageDataFor(ctx, state, "", "", 1)
}

func (s *Server) clientsPageDataFor(ctx context.Context, state *consoleContext, query, status string, page int) (consoleClientsData, error) {
	filters := url.Values{}
	if query != "" {
		filters.Set("q", query)
	}
	if status != "" {
		filters.Set("status", status)
	}
	clients, pager, err := loadConsolePage("/console/clients", filters, page, consoleClientsPageSize,
		func(limit, offset int) ([]store.Client, int, error) {
			return s.st.ListClientsPage(ctx, state.Tenant.ID, query, status, limit, offset)
		})
	if err != nil {
		return consoleClientsData{}, err
	}
	tokens, err := s.st.ListClientRegistrationTokens(ctx, state.Tenant.ID)
	if err != nil {
		return consoleClientsData{}, err
	}
	view := s.newConsoleView(ctx, "客户端", "clients")
	return consoleClientsData{
		consoleView: view, Clients: clients, Query: query, Status: status,
		Page: pager.Page, PageSize: pager.PageSize, Total: pager.Total, PageCount: pager.PageCount,
		PrevURL: pager.PrevURL, NextURL: pager.NextURL,
		Tokens: tokens, DiscoveryURL: s.discoveryURL(),
	}, nil
}

func (s *Server) consoleClients(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "oidc.client.manage") {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := parseListFilter(r.URL.Query().Get("status"), consoleClientStatuses...)
	page := parsePageParam(r.URL.Query().Get("page"))
	data, err := s.clientsPageDataFor(ctx, state, query, status, page)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_clients", data)
}

func splitLines(raw string) []string {
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// formListValues flattens every submitted value of a field with strings.Fields,
// trimming and deduplicating while preserving first-seen order. It handles both
// repeated checkbox values and whitespace-separated text inputs.
func formListValues(r *http.Request, field string) []string {
	if r.PostForm == nil {
		_ = r.ParseForm()
	}
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, raw := range r.PostForm[field] {
		for _, value := range strings.Fields(raw) {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if _, ok := seen[value]; ok {
				continue
			}
			seen[value] = struct{}{}
			out = append(out, value)
		}
	}
	return out
}

func (s *Server) consoleCreateClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := strings.TrimSpace(r.PostFormValue("client_id"))
	redirects := splitLines(r.PostFormValue("redirect_uris"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" && clientID == "" {
		s.consoleFormRejected(w, r, "请填写应用名称")
		return
	}
	if clientID == "" {
		clientID = autoIdentifier(name, "app")
	}
	if name == "" {
		name = clientID
	}
	grantTypes := formListValues(r, "grant_types")
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	scopes := formListValues(r, "scopes")
	if len(scopes) == 0 {
		scopes = defaultClientScopes(grantTypes)
	}
	isPublic := r.PostFormValue("public") == "true"
	client := &store.Client{
		ID: id.New(), TenantID: state.Tenant.ID, ClientID: clientID, Name: name,
		IsPublic: isPublic, RedirectURIs: redirects, PostLogoutRedirectURIs: splitLines(r.PostFormValue("post_logout_redirect_uris")),
		GrantTypes: grantTypes, Scopes: scopes, RequirePKCE: true,
		BackchannelLogoutURI: strings.TrimSpace(r.PostFormValue("backchannel_logout_uri")),
		CreatedAt:            s.now().UTC(),
	}
	secret := ""
	if !isPublic {
		generated, err := randomToken()
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		secret = generated
		client.SecretHash = hashToken(generated)
	}
	if err := validateClientSettings(client); err != nil {
		s.consoleForbidden(w, r, err.Error())
		return
	}
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateClient(ctx, client); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.created", TargetType: "client", TargetID: client.ClientID,
			Outcome: "success", Detail: map[string]any{"redirect_uris": client.RedirectURIs, "public": isPublic},
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.consoleFormRejected(w, r, "客户端标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	data, err := s.clientsPageDataFor(ctx, state, clientID, "", 1)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.NewClientID = clientID
	data.NewSecret = secret
	if secret == "" {
		data.Notice = i18n.FromContext(ctx).T("客户端已创建。")
	}
	s.renderConsole(w, http.StatusCreated, "console_clients", data)
}

func (s *Server) consoleDeleteClient(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "oidc.client.manage") {
		return
	}
	clientID := chi.URLParam(r, "clientID")
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.DeleteClient(ctx, state.Tenant.ID, clientID); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "oidc.client.deleted", TargetType: "client", TargetID: clientID, Outcome: "success",
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, "/console/clients", "客户端已删除")
}

type consoleSpacesData struct {
	consoleView
	Spaces        []store.Space
	Query         string
	Status        string
	Page          int
	PageSize      int
	Total         int
	PageCount     int
	PrevURL       string
	NextURL       string
	Units         []store.OrgUnit
	MatrixEnabled bool
}

func (s *Server) spacesPageData(ctx context.Context, state *consoleContext, query, status string, page int) (consoleSpacesData, error) {
	filters := url.Values{}
	if query != "" {
		filters.Set("q", query)
	}
	if status != "" {
		filters.Set("status", status)
	}
	spaces, pager, err := loadConsolePage("/console/spaces", filters, page, consoleSpacesPageSize,
		func(limit, offset int) ([]store.Space, int, error) {
			return s.st.ListSpacesPage(ctx, state.Tenant.ID, query, status, limit, offset)
		})
	if err != nil {
		return consoleSpacesData{}, err
	}
	units, err := s.st.ListOrgUnits(ctx, state.Tenant.ID)
	if err != nil {
		return consoleSpacesData{}, err
	}
	view := s.newConsoleView(ctx, "协作空间", "spaces")
	return consoleSpacesData{
		consoleView: view, Spaces: spaces, Query: query, Status: status,
		Page: pager.Page, PageSize: pager.PageSize, Total: pager.Total, PageCount: pager.PageCount,
		PrevURL: pager.PrevURL, NextURL: pager.NextURL, Units: units,
		MatrixEnabled: s.matrix != nil,
	}, nil
}

func (s *Server) consoleSpaces(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "collab.space.manage") {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status := parseListFilter(r.URL.Query().Get("status"), consoleSpaceStatuses...)
	page := parsePageParam(r.URL.Query().Get("page"))
	data, err := s.spacesPageData(ctx, state, query, status, page)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data.Notice = i18n.FromContext(r.Context()).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_spaces", data)
}

func (s *Server) consoleCreateSpace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, "collab.space.manage") {
		return
	}
	key := strings.TrimSpace(r.PostFormValue("key"))
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		s.consoleFormRejected(w, r, "请填写协作空间名称")
		return
	}
	if key == "" {
		key = autoIdentifier(name, "space")
	}
	level, err := s.st.E2EEPolicy(ctx, state.Tenant.ID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	encryption, err := policy.EncryptionContent(level, r.PostFormValue("encrypt") == "true")
	if err != nil {
		s.consoleFormRejected(w, r, "当前租户策略禁止创建加密协作空间")
		return
	}
	now := s.now().UTC()
	space := &store.Space{
		ID: id.New(), TenantID: state.Tenant.ID, Key: key, Name: name,
		Status: "pending", Encrypted: encryption != nil, CreatedAt: now, UpdatedAt: now,
	}
	var bindings []store.SpaceBinding
	for _, raw := range r.PostForm["units"] {
		id, err := uuid.Parse(raw)
		if err != nil {
			s.consoleFormRejected(w, r, "组织单元标识无效")
			return
		}
		if _, err := s.st.OrgUnitByID(ctx, state.Tenant.ID, id); err != nil {
			s.consoleFormRejected(w, r, "组织单元不存在")
			return
		}
		bindings = append(bindings, store.SpaceBinding{SpaceID: space.ID, SubjectKind: "org_unit", SubjectID: id, PowerLevel: 50})
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateSpace(ctx, space); err != nil {
			return err
		}
		if err := tx.ReplaceSpaceBindings(ctx, space.ID, bindings); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &state.Tenant.ID, ActorType: "user", ActorID: state.User.ID.String(),
			Action: "collab.space.created", TargetType: "space", TargetID: space.ID.String(),
			Outcome: "success", Detail: map[string]any{"key": key, "encrypted": encryption != nil},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindSpaceCreated, events.AggregateSpace, space.ID, &state.Tenant.ID, events.SpaceCreated{
			SpaceID: space.ID, TenantID: state.Tenant.ID, Key: key, Name: name,
			EncryptRoom: encryption != nil, ActorID: state.User.ID,
		})
	})
	if err != nil {
		if store.IsUniqueViolation(err) {
			s.consoleFormRejected(w, r, "协作空间标识已存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	consoleRedirect(w, r, consoleCreatedSpaceURL(key), "协作空间已创建，等待同步服务开通房间")
}

type consoleAuditData struct {
	consoleView
	Entries       []auditRow
	Action        string
	Query         string
	Outcome       string
	Page          int
	PageSize      int
	Total         int
	PageCount     int
	PrevURL       string
	NextURL       string
	VerifyURL     string
	Verified      bool
	VerifiedCount int
	VerifyError   string
}

func (s *Server) consoleAudit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, "audit.read") {
		return
	}
	action := strings.TrimSpace(r.URL.Query().Get("action"))
	outcome := parseListFilter(r.URL.Query().Get("outcome"), consoleAuditOutcomes...)
	page := parsePageParam(r.URL.Query().Get("page"))
	filters := url.Values{}
	if action != "" {
		filters.Set("action", action)
	}
	if outcome != "" {
		filters.Set("outcome", outcome)
	}
	filter := store.AuditFilter{TenantID: &state.Tenant.ID, ActionPrefix: action, Outcome: outcome}
	entries, pager, err := loadConsolePage("/console/audit", filters, page, consoleAuditPageSize,
		func(limit, offset int) ([]store.AuditEntry, int, error) {
			return s.st.QueryAuditPage(ctx, filter, limit, offset)
		})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	rows, err := s.auditRows(ctx, state.Tenant.ID, entries)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	data := consoleAuditData{
		Entries: rows, Action: action, Query: action, Outcome: outcome,
		Page: pager.Page, PageSize: pager.PageSize, Total: pager.Total, PageCount: pager.PageCount,
		PrevURL: pager.PrevURL, NextURL: pager.NextURL,
		VerifyURL:   consoleAuditVerifyURL(action, outcome),
		consoleView: s.newConsoleView(ctx, "审计", "audit"),
	}
	if r.URL.Query().Get("verify") == "1" {
		window, err := s.st.AuditWindow(ctx, 1, 5000)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		predecessor, err := s.st.AuditHashBefore(ctx, 1)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		previous := audit.GenesisHash[:]
		if predecessor != nil {
			previous = predecessor
		}
		if err := audit.VerifyFrom(window, previous); err != nil {
			data.VerifyError = err.Error()
		} else {
			data.Verified = true
			data.VerifiedCount = len(window)
		}
	}
	s.renderConsole(w, http.StatusOK, "console_audit", data)
}
