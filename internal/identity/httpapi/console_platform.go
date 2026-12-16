package httpapi

import (
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

const (
	consolePlatformIdentityPageSize = 50
	consolePlatformBulkLimit        = 100
	consolePlatformExportLimit      = 10000
)

// platformIdentityCSVHeader is the stable export contract shared with documentation.
var platformIdentityCSVHeader = []string{
	"platform_id", "primary_email", "display_name", "directory_status",
	"tenant_slug", "tenant_name",
	"user_id", "username", "user_email", "user_status",
	"link_source", "linked_at",
}

type consolePlatformIdentitiesData struct {
	consoleView
	Identities    []store.PlatformIdentity
	Counts        map[uuid.UUID]int
	Query         string
	Status        string
	PrevHref      string
	NextHref      string
	ResetHref     string
	ExportHref    string
	BulkAction    string
	StatusOptions []string
	Total         int
	Page          int
	PageCount     int
}

type consolePlatformMergePreviewData struct {
	Target        *store.PlatformIdentity
	SourceMembers int
	Movable       int
	Conflicts     int
}

type consolePlatformIdentityData struct {
	consoleView
	Identity     *store.PlatformIdentity
	MergedInto   *store.PlatformIdentity
	Memberships  []store.PlatformIdentityMember
	Tenants      []store.Tenant
	Preflight    *consolePlatformMergePreviewData
	MergeTargets []store.PlatformIdentity
}

// consolePlatformProblemf renders the console's message page with a localized error.
func (s *Server) consolePlatformProblemf(w http.ResponseWriter, r *http.Request, status int, format string, args ...any) {
	localizer := i18n.FromContext(r.Context())
	view := s.newConsoleView(r.Context(), "操作未完成", "")
	view.Error = localizer.Tf(format, args...)
	s.renderConsole(w, status, "console_message", view)
}

// consolePlatformDirectoryHref builds one directory URL on the given path. cursor and
// before are mutually exclusive page cursors; both keep the active filters.
func consolePlatformDirectoryHref(path, query, status, cursor, before string) string {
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
	if before != "" {
		params.Set("before", before)
	}
	if encoded := params.Encode(); encoded != "" {
		return path + "?" + encoded
	}
	return path
}

// consolePlatformIdentityHref builds one directory listing URL.
func consolePlatformIdentityHref(query, status, cursor, before string) string {
	return consolePlatformDirectoryHref("/console/platform/identities", query, status, cursor, before)
}

// consolePlatformIdentityExportHref builds the filtered CSV export URL.
func consolePlatformIdentityExportHref(query, status string) string {
	return consolePlatformDirectoryHref("/console/platform/identities/export.csv", query, status, "", "")
}

// consolePlatformDirectoryFilters parses the shared list/export filters.
func (s *Server) consolePlatformDirectoryFilters(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	status, ok := parsePlatformIdentityStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	if !ok {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "状态筛选无效")
		return "", "", false
	}
	return query, status, true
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
	query, status, ok := s.consolePlatformDirectoryFilters(w, r)
	if !ok {
		return
	}
	cursorRaw := strings.TrimSpace(r.URL.Query().Get("cursor"))
	beforeRaw := strings.TrimSpace(r.URL.Query().Get("before"))
	if cursorRaw != "" && beforeRaw != "" {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "分页游标不能同时指定")
		return
	}
	var after, before *uuid.UUID
	for _, raw := range []struct {
		value string
		store **uuid.UUID
	}{{cursorRaw, &after}, {beforeRaw, &before}} {
		if raw.value == "" {
			continue
		}
		parsed, err := uuid.Parse(raw.value)
		if err != nil {
			s.consolePlatformProblemf(w, r, http.StatusBadRequest, "分页游标无效")
			return
		}
		*raw.store = &parsed
	}
	var identities []store.PlatformIdentity
	var err error
	if before != nil {
		identities, err = s.st.ListPlatformIdentitiesBefore(ctx, query, status, *before, consolePlatformIdentityPageSize)
	} else {
		identities, err = s.st.ListPlatformIdentities(ctx, query, status, after, consolePlatformIdentityPageSize)
	}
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
	prevHref := ""
	if len(identities) > 0 {
		hasBefore, err := s.st.HasPlatformIdentitiesBefore(ctx, query, status, identities[0].ID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if hasBefore {
			prevHref = consolePlatformIdentityHref(query, status, "", identities[0].ID.String())
		}
	}
	nextHref := ""
	if cursor := platformIdentityNextCursor(identities, consolePlatformIdentityPageSize); cursor != nil {
		nextHref = consolePlatformIdentityHref(query, status, *cursor, "")
	}
	total, err := s.st.CountPlatformIdentities(ctx, query, status)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	pageCount := 0
	if total > 0 {
		pageCount = (total + consolePlatformIdentityPageSize - 1) / consolePlatformIdentityPageSize
	}
	page := 1
	if len(identities) > 0 {
		beforeCount, err := s.st.CountPlatformIdentitiesBefore(ctx, query, status, identities[0].ID)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		page = beforeCount/consolePlatformIdentityPageSize + 1
	}
	view := s.newConsoleView(ctx, "平台身份", "platform")
	view.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	s.renderConsole(w, http.StatusOK, "console_platform_identities", consolePlatformIdentitiesData{
		consoleView:   view,
		Identities:    identities,
		Counts:        counts,
		Query:         query,
		Status:        status,
		PrevHref:      prevHref,
		NextHref:      nextHref,
		ResetHref:     "/console/platform/identities",
		ExportHref:    consolePlatformIdentityExportHref(query, status),
		BulkAction:    consolePlatformIdentityHref(query, status, "", ""),
		StatusOptions: []string{"", "active", "suspended", "merged"},
		Total:         total,
		Page:          page,
		PageCount:     pageCount,
	})
}

// consolePlatformIdentitiesStatus applies one status to a bounded selection in a single
// transaction. Each transition reuses the shared audit/event helper; merged rows are
// skipped because a tombstone is immutable.
func (s *Server) consolePlatformIdentitiesStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleMutation(w, r, state, platformIdentityManagePermission) {
		return
	}
	status := strings.TrimSpace(r.PostFormValue("status"))
	if status != "active" && status != "suspended" {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "批量状态必须是有效或已暂停")
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	filter, ok := parsePlatformIdentityStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	if !ok {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "状态筛选无效")
		return
	}
	raw := r.PostForm["identity_ids"]
	if len(raw) == 0 {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "请选择至少一个平台身份")
		return
	}
	if len(raw) > consolePlatformBulkLimit {
		s.consolePlatformProblemf(w, r, http.StatusBadRequest, "一次最多更新 %d 个平台身份", consolePlatformBulkLimit)
		return
	}
	identities := make([]uuid.UUID, 0, len(raw))
	seen := make(map[uuid.UUID]struct{}, len(raw))
	for _, value := range raw {
		identityID, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil {
			s.consolePlatformProblemf(w, r, http.StatusBadRequest, "平台身份标识无效")
			return
		}
		if _, exists := seen[identityID]; exists {
			continue
		}
		seen[identityID] = struct{}{}
		identities = append(identities, identityID)
	}
	now := s.now().UTC()
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var updated, skipped int
	var revoked store.PlatformIdentityRevocation
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		for _, identityID := range identities {
			identity, err := tx.PlatformIdentityByID(ctx, identityID)
			if err != nil {
				return err
			}
			if identity.Status == "merged" {
				skipped++
				continue
			}
			transition, err := s.transitionPlatformIdentityStatus(ctx, r, tx, actor, identity, status, now)
			if err != nil {
				return err
			}
			if transition.Changed {
				updated++
				revoked.Accounts += transition.Revocations.Accounts
				revoked.Sessions += transition.Revocations.Sessions
				revoked.RefreshTokens += transition.Revocations.RefreshTokens
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformProblemf(w, r, http.StatusNotFound, "平台身份不存在，请刷新页面后重试")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	localizer := i18n.FromContext(ctx)
	notice := localizer.Tf("已更新 %d 个平台身份，跳过 %d 个已合并身份。", updated, skipped)
	if status == "suspended" && (revoked.Sessions > 0 || revoked.RefreshTokens > 0) {
		notice = localizer.Tf("已更新 %d 个平台身份，跳过 %d 个已合并身份；暂停撤销了 %d 个会话与 %d 个刷新令牌，相关用户需要重新登录。",
			updated, skipped, revoked.Sessions, revoked.RefreshTokens)
	}
	consoleRedirect(w, r, consolePlatformIdentityHref(query, filter, "", ""), notice)
}

// platformCSVField neutralizes spreadsheet formulas while leaving normal values intact.
func platformCSVField(value string) string {
	if value == "" {
		return value
	}
	trimmed := strings.TrimLeft(value, " \t\r")
	if trimmed == "" {
		return value
	}
	switch trimmed[0] {
	case '=', '+', '-', '@':
		return "'" + value
	default:
		return value
	}
}

func writePlatformIdentityCSV(w io.Writer, rows []store.PlatformIdentityExportRow) error {
	writer := csv.NewWriter(w)
	writer.UseCRLF = true
	if err := writer.Write(platformIdentityCSVHeader); err != nil {
		return err
	}
	for _, row := range rows {
		userID, linkedAt := "", ""
		if row.UserID != nil {
			userID = row.UserID.String()
		}
		if row.LinkedAt != nil {
			linkedAt = row.LinkedAt.UTC().Format(time.RFC3339)
		}
		record := []string{
			row.PlatformIdentityID.String(), row.PrimaryEmail, row.DisplayName, row.DirectoryStatus,
			row.TenantSlug, row.TenantName,
			userID, row.Username, row.UserEmail, row.UserStatus,
			row.LinkSource, linkedAt,
		}
		for index, value := range record {
			record[index] = platformCSVField(value)
		}
		if err := writer.Write(record); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

func (s *Server) consolePlatformIdentitiesExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	state := consoleFrom(ctx)
	if !s.consoleRequireView(w, r, state, platformIdentityReadPermission) {
		return
	}
	query, status, ok := s.consolePlatformDirectoryFilters(w, r)
	if !ok {
		return
	}
	rows, exceeded, err := s.st.ListPlatformIdentityExport(ctx, query, status, consolePlatformExportLimit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if exceeded {
		s.consolePlatformProblemf(w, r, http.StatusRequestEntityTooLarge,
			"导出行数超过上限（%d 行），请缩小筛选范围。", consolePlatformExportLimit)
		return
	}
	var body bytes.Buffer
	body.WriteString("\xEF\xBB\xBF")
	if err := writePlatformIdentityCSV(&body, rows); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			ActorType: actor.Type, ActorID: actor.ID,
			Action: "platform.identity.exported", TargetType: "platform_identity",
			TargetID: "directory", Outcome: "success",
			Detail: map[string]any{"query": query, "status": status, "rows": len(rows)},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition",
		`attachment; filename="platform-identities-`+s.now().UTC().Format("20060102-150405")+`.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body.Bytes())
}

// consolePlatformMergePreview computes the impact of merging identity into the requested
// target. It is read-only and never changes either directory row.
func (s *Server) consolePlatformMergePreview(w http.ResponseWriter, r *http.Request, identity *store.PlatformIdentity) (*consolePlatformMergePreviewData, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("preview_target"))
	if raw == "" || identity.Status == "merged" {
		return nil, true
	}
	targetID, err := uuid.Parse(raw)
	if err != nil || targetID == identity.ID {
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "目标平台身份标识无效", nil)
		return nil, false
	}
	target, err := s.st.PlatformIdentityByID(r.Context(), targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "目标平台身份不存在", nil)
			return nil, false
		}
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	if target.Status == "merged" {
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "目标平台身份已合并", nil)
		return nil, false
	}
	preview, err := s.st.PreviewPlatformIdentityMerge(r.Context(), identity.ID, targetID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	return &consolePlatformMergePreviewData{
		Target: target, SourceMembers: preview.SourceMembers,
		Movable: preview.Movable, Conflicts: preview.Conflicts,
	}, true
}

// consolePlatformIdentityPage renders the detail page, including an optional alert.
func (s *Server) consolePlatformIdentityPage(w http.ResponseWriter, r *http.Request, status int, identity *store.PlatformIdentity, message string, preflight *consolePlatformMergePreviewData) {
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
	var mergeTargets []store.PlatformIdentity
	if state := consoleFrom(ctx); state != nil && state.Permissions.Has(platformIdentityManagePermission) {
		mergeTargets, err = s.st.PlatformIdentityMergeTargets(ctx, identity.ID, 0)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
	}
	view := s.newConsoleView(ctx, "平台身份", "platform")
	view.Notice = i18n.FromContext(ctx).T(r.URL.Query().Get("notice"))
	if message != "" {
		view.Error = i18n.FromContext(ctx).T(message)
	}
	s.renderConsole(w, status, "console_platform_identity", consolePlatformIdentityData{
		consoleView: view, Identity: identity, MergedInto: mergedInto,
		Memberships: memberships, Tenants: tenants, Preflight: preflight,
		MergeTargets: mergeTargets,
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
	preflight, ok := s.consolePlatformMergePreview(w, r, identity)
	if !ok {
		return
	}
	s.consolePlatformIdentityPage(w, r, http.StatusOK, identity, "", preflight)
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
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "租户标识与账号均为必填", nil)
		return
	}
	tenant, err := s.st.TenantBySlug(ctx, tenantSlug)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "租户不存在", nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	user, err := s.st.UserByUsername(ctx, tenant.ID, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "账号不存在", nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := platformLinkTargetError(tenant.ID, user); err != nil {
		if errors.Is(err, errPlatformLinkUserArchived) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已归档账号不能关联平台身份", nil)
			return
		}
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "账号不属于该租户", nil)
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
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "账号已关联其他平台身份", nil)
			return
		}
		if store.IsForeignKeyViolation(err) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "租户或账号不存在", nil)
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
		s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "成员关系不存在", nil)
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
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "状态必须是有效或已暂停", nil)
		return
	}
	if identity.Status == "merged" {
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能切换状态", nil)
		return
	}
	now := s.now().UTC()
	actor := platformDirectoryActor{Type: "user", ID: state.User.ID.String()}
	var transition platformIdentityTransition
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		result, err := s.transitionPlatformIdentityStatus(ctx, r, tx, actor, identity, status, now)
		transition = result
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrPlatformIdentityMerged) {
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能切换状态", nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	localizer := i18n.FromContext(ctx)
	notice := localizer.T("平台身份状态未变化")
	if transition.Changed {
		if status == "suspended" {
			notice = localizer.Tf("平台身份已暂停，已撤销 %d 个会话与 %d 个刷新令牌；相关用户需要重新登录，激活不会恢复这些会话。",
				transition.Revocations.Sessions, transition.Revocations.RefreshTokens)
		} else {
			notice = localizer.T("平台身份已激活；暂停时撤销的会话不会恢复，用户需要重新登录。")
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
		s.consolePlatformIdentityPage(w, r, http.StatusBadRequest, identity, "目标平台身份标识无效", nil)
		return
	}
	target, err := s.st.PlatformIdentityByID(ctx, targetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "目标平台身份不存在", nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if target.Status == "merged" {
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "目标平台身份已合并", nil)
		return
	}
	if identity.Status == "merged" {
		if identity.MergedInto != nil && *identity.MergedInto == targetID {
			consoleRedirect(w, r, "/console/platform/identities/"+targetID.String(), "该平台身份已合并到目标")
			return
		}
		s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "源平台身份已合并到其他目标", nil)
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
			s.consolePlatformIdentityPage(w, r, http.StatusNotFound, identity, "平台身份不存在", nil)
		case errors.Is(err, store.ErrPlatformIdentityMerged):
			s.consolePlatformIdentityPage(w, r, http.StatusConflict, identity, "已合并的平台身份不能再次合并", nil)
		default:
			platform.InternalError(w, r, s.log, err)
		}
		return
	}
	notice := i18n.FromContext(ctx).Tf("平台身份已合并：迁移 %d 个成员关系，冲突 %d 个。",
		merged.MovedMembers, merged.Conflicts)
	consoleRedirect(w, r, "/console/platform/identities/"+targetID.String(), notice)
}
