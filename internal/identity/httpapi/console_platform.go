package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

const consolePlatformIdentityPageSize = 50

type consolePlatformIdentitiesData struct {
	consoleView
	Identities    []store.PlatformIdentity
	Counts        map[uuid.UUID]int
	Query         string
	Status        string
	NextHref      string
	ResetHref     string
	StatusOptions []string
}

type consolePlatformIdentityData struct {
	consoleView
	Identity    *store.PlatformIdentity
	MergedInto  *store.PlatformIdentity
	Memberships []store.PlatformIdentityMember
	Tenants     []store.Tenant
}

// consolePlatformProblemf renders the console's message page with a localized error.
func (s *Server) consolePlatformProblemf(w http.ResponseWriter, r *http.Request, status int, format string, args ...any) {
	localizer := i18n.FromContext(r.Context())
	view := s.newConsoleView(r.Context(), "操作未完成", "")
	view.Error = localizer.Tf(format, args...)
	s.renderConsole(w, status, "console_message", view)
}

// consolePlatformIdentityHref builds one directory listing URL.
func consolePlatformIdentityHref(query, status, cursor string) string {
	params := url.Values{}
	if query != "" {
		params.Set("q", query)
	}
	if status != "" {
		params.Set("status", status)
	}
	if cursor != "" {
		params.Set("cursor", cursor)
	}
	if encoded := params.Encode(); encoded != "" {
		return "/console/platform/identities?" + encoded
	}
	return "/console/platform/identities"
}

// consolePlatformIdentityFromPath resolves the route parameter and reports a console error
// page when the directory row is malformed or unknown.
func (s *Server) consolePlatformIdentityFromPath(w http.ResponseWriter, r *http.Request) (*store.PlatformIdentity, bool) {
	identityID, err := uuid.Parse(chi.URLParam(r, "identityID"))
	if err != nil {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "平台身份标识无效")
		return nil, false
	}
	identity, err := s.st.PlatformIdentityByID(r.Context(), identityID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformProblemf(w, r, http.StatusNotFound, "平台身份不存在")
			return nil, false
		}
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	return identity, true
}

func (s *Server) consolePlatformIdentities(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, platformIdentityReadPermission) {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status, ok := parsePlatformIdentityStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	if !ok {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "状态筛选无效")
		return
	}
	var after *uuid.UUID
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			s.consolePlatformProblemf(w, r, http.StatusBadRequest, "分页游标无效")
			return
		}
		after = &parsed
	}
	identities, err := s.st.ListPlatformIdentities(ctx, query, status, after, consolePlatformIdentityPageSize)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	identityIDs := make([]uuid.UUID, 0, len(identities))
	for _, identity := range identities {
		identityIDs = append(identityIDs, identity.ID)
	}
	counts, err := s.st.PlatformIdentityMembershipCounts(ctx, identityIDs)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	nextHref := ""
	if cursor := platformIdentityNextCursor(identities, consolePlatformIdentityPageSize); cursor != nil {
		nextHref = consolePlatformIdentityHref(query, status, *cursor)
	}
	view := s.newConsoleView(ctx, "平台身份", "platform")
	view.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_platform_identities", consolePlatformIdentitiesData{
		consoleView:   view,
		Identities:    identities,
		Counts:        counts,
		Query:         query,
		Status:        status,
		NextHref:      nextHref,
		ResetHref:     consolePlatformIdentityHref(query, status, ""),
		StatusOptions: []string{"", "active", "suspended", "merged"},
	})
}

// consolePlatformIdentityPage renders the detail page, including an optional alert.
func (s *Server) consolePlatformIdentityPage(w http.ResponseWriter, r *http.Request, status int, identity *store.PlatformIdentity, message string) {
	ctx := r.Context()
	memberships, err := s.st.PlatformIdentityMemberships(ctx, identity.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	tenants, err := s.st.ListTenants(ctx)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	var mergedInto *store.PlatformIdentity
	if identity.MergedInto != nil {
		target, err := s.st.PlatformIdentityByID(ctx, *identity.MergedInto)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			platform.InternalError(w, r, s.log, err)
			return
		}
		mergedInto = target
	}
	view := s.newConsoleView(ctx, "平台身份", "platform")
	view.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	if message != "" {
		view.Error = i18n.FromContext(ctx).T(message)
	}
	s.renderConsole(w, status, "console_platform_identity", consolePlatformIdentityData{
		consoleView: view, Identity: identity, MergedInto: mergedInto,
		Memberships: memberships, Tenants: tenants,
	})
}

func (s *Server) consolePlatformIdentity(w http.ResponseWriter, r *http.Request) {
	state := consoleFrom(r.Context())
	if !s.consoleRequireView(w, r, state, platformIdentityReadPermission) {
		return
	}
	identity, ok := s.consolePlatformIdentityFromPath(w, r)
	if !ok {
		return
	}
	s.consolePlatformIdentityPage(w, r, http.StatusOK, identity, "")
}

func (s *Server) consolePlatformIdentityLink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, platformIdentityManagePermission) {
		return
	}
	identity, ok := s.consolePlatformIdentityFromPath(w, r)
	if !ok {
		return
	}
	tenantSlug := strings.TrimSpace(r.PostFormValue("tenant_slug"))
	username := strings.TrimSpace(r.PostFormValue("username"))
	if tenantSlug == "" || username == "" {
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "租户标识与账号均为必填")
		return
	}
	tenant, err := s.st.TenantBySlug(ctx, tenantSlug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "租户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	user, err := s.st.UserByUsername(ctx, tenant.ID, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "账号不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := platformLinkTargetError(tenant.ID, user); err != nil {
		if errors.Is(err, errPlatformLinkUserArchived) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已归档账号不能关联平台身份")
			return
		}
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "账号不属于该租户")
		return
	}
	now := s.now().UTC()
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var linked bool
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := s.linkPlatformIdentityMember(ctx, r, tx, actor, identity.ID,
			tenant.ID, user.ID, r.PostFormValue("link_source"), now)
		linked = changed
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrPlatformIdentityMembershipConflict) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "账号已关联其他平台身份")
			return
		}
		if store.IsForeignKeyViolation(err) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "租户或账号不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	notice := "该账号已关联到此平台身份"
	if linked {
		notice = "成员关系已关联"
	}
	consoleRedirect(w, r, "/console/platform/identities/"+identity.ID.String(), notice)
}

func (s *Server) consolePlatformIdentityUnlink(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, platformIdentityManagePermission) {
		return
	}
	identity, ok := s.consolePlatformIdentityFromPath(w, r)
	if !ok {
		return
	}
	tenantID, tenantErr := uuid.Parse(chi.URLParam(r, "tenantID"))
	userID, userErr := uuid.Parse(chi.URLParam(r, "userID"))
	if tenantErr != nil || userErr != nil {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "成员关系标识无效")
		return
	}
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var removed bool
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := s.unlinkPlatformIdentityMember(ctx, r, tx, actor, identity.ID, tenantID, userID)
		removed = changed
		return err
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !removed {
		s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "成员关系不存在")
		return
	}
	consoleRedirect(w, r, "/console/platform/identities/"+identity.ID.String(), "成员关系已解除")
}

func (s *Server) consolePlatformIdentityStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, platformIdentityManagePermission) {
		return
	}
	identity, ok := s.consolePlatformIdentityFromPath(w, r)
	if !ok {
		return
	}
	status := strings.TrimSpace(r.PostFormValue("status"))
	if status != "active" && status != "suspended" {
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "状态必须是有效或已暂停")
		return
	}
	if identity.Status == "merged" {
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能切换状态")
		return
	}
	now := s.now().UTC()
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var changed bool
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		transitioned, err := s.transitionPlatformIdentityStatus(ctx, r, tx, actor, identity, status, now)
		changed = transitioned
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrPlatformIdentityMerged) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能切换状态")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	notice := "平台身份状态未变化"
	if changed {
		notice = "平台身份已激活"
		if status == "suspended" {
			notice = "平台身份已暂停"
		}
	}
	consoleRedirect(w, r, "/console/platform/identities/"+identity.ID.String(), notice)
}

func (s *Server) consolePlatformIdentityMerge(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, platformIdentityManagePermission) {
		return
	}
	identity, ok := s.consolePlatformIdentityFromPath(w, r)
	if !ok {
		return
	}
	targetID, err := uuid.Parse(strings.TrimSpace(r.PostFormValue("target_id")))
	if err != nil || targetID == identity.ID {
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "目标平台身份标识无效")
		return
	}
	target, err := s.st.PlatformIdentityByID(ctx, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "目标平台身份不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if target.Status == "merged" {
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "目标平台身份已合并")
		return
	}
	if identity.Status == "merged" {
		if identity.MergedInto != nil && *identity.MergedInto == targetID {
			consoleRedirect(w, r, "/console/platform/identities/"+identity.ID.String(), "该平台身份已合并到目标")
			return
		}
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "源平台身份已合并到其他目标")
		return
	}
	now := s.now().UTC()
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var merged store.PlatformIdentityMergeResult
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		result, err := s.mergePlatformIdentities(ctx, r, tx, actor, identity.ID, targetID, now)
		merged = result
		return err
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "平台身份不存在")
		case errors.Is(err, store.ErrPlatformIdentityMerged):
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能再次合并")
		default:
			platform.InternalError(w, r, s.log, err)
		}
		return
	}
	notice := i18n.FromContext(ctx).Tf("平台身份已合并：迁移 %d 个成员关系，冲突 %d 个。",
		merged.MovedMembers, merged.Conflicts)
	consoleRedirect(w, r, "/console/platform/identities/"+identity.ID.String(), notice)
}
