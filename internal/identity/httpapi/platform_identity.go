package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

const (
	platformIdentityReadPermission   = "platform.identity.read"
	platformIdentityManagePermission = "platform.identity.manage"
)

// Credential issuance failures for an account whose directory link is absent or inactive.
var (
	errPlatformIdentityMissing  = errors.New("server: account has no platform identity")
	errPlatformIdentityInactive = errors.New("server: platform identity is not active")
)

// authorizePlatformIdentity enforces the platform directory permission. The service
// credential is the deployment's platform administrator; a user principal needs the
// matching platform permission bound in its own tenant, so tenant administrators never
// reach this graph through their tenant-scope catalogue.
func (s *Server) authorizePlatformIdentity(w http.ResponseWriter, r *http.Request, permission string) bool {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return true
	}
	if principal.TenantID == nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体缺少租户范围")
		return false
	}
	userID, err := uuid.Parse(principal.ID)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体无效")
		return false
	}
	permissions, err := s.st.EffectivePermissions(r.Context(), *principal.TenantID, userID)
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

// platformIdentityNextCursor returns the last identifier in a full page. Identifiers are
// globally unique UUIDs and the query is ordered by them, so the opaque cursor carries no
// tenant. nil means the walk is complete.
func platformIdentityNextCursor(identities []store.PlatformIdentity, limit int) *string {
	if len(identities) != limit || limit <= 0 {
		return nil
	}
	cursor := identities[len(identities)-1].ID.String()
	return &cursor
}

func parsePlatformIdentityStatus(raw string) (string, bool) {
	switch raw {
	case "", "active", "suspended", "merged":
		return raw, true
	default:
		return "", false
	}
}

func (s *Server) platformListIdentities(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityReadPermission) {
		return
	}
	status, ok := parsePlatformIdentityStatus(strings.TrimSpace(r.URL.Query().Get("status")))
	if !ok {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "status 必须是 active、suspended 或 merged")
		return
	}
	var after *uuid.UUID
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_cursor", "cursor 无效或已过期")
			return
		}
		after = &parsed
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 || parsed > 100 {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "limit 必须在 1 到 100 之间")
			return
		}
		limit = parsed
	}
	identities, err := s.st.ListPlatformIdentities(r.Context(), r.URL.Query().Get("query"), status, after, limit)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"identities":  identities,
		"next_cursor": platformIdentityNextCursor(identities, limit),
	})
}

func (s *Server) platformIdentityFromPath(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	identityID, err := uuid.Parse(chi.URLParam(r, "identityID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "identityID 无效")
		return uuid.Nil, false
	}
	identity, err := s.st.PlatformIdentityByID(r.Context(), identityID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "平台身份不存在")
			return uuid.Nil, false
		}
		platform.InternalError(w, r, s.log, err)
		return uuid.Nil, false
	}
	return identity.ID, true
}

func (s *Server) platformGetIdentity(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityReadPermission) {
		return
	}
	identityID, ok := s.platformIdentityFromPath(w, r)
	if !ok {
		return
	}
	identity, err := s.st.PlatformIdentityByID(r.Context(), identityID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	memberships, err := s.st.PlatformIdentityMemberships(r.Context(), identityID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"id":            identity.ID,
		"primary_email": identity.PrimaryEmail,
		"display_name":  identity.DisplayName,
		"status":        identity.Status,
		"merged_into":   identity.MergedInto,
		"created_at":    identity.CreatedAt,
		"updated_at":    identity.UpdatedAt,
		"memberships":   memberships,
	})
}

func (s *Server) platformListMemberships(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityReadPermission) {
		return
	}
	identityID, ok := s.platformIdentityFromPath(w, r)
	if !ok {
		return
	}
	memberships, err := s.st.PlatformIdentityMemberships(r.Context(), identityID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"memberships": memberships})
}

type platformMembershipRequest struct {
	TenantID   uuid.UUID `json:"tenant_id"`
	UserID     uuid.UUID `json:"user_id"`
	LinkSource string    `json:"link_source"`
}

func (s *Server) platformLinkMembership(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityManagePermission) {
		return
	}
	identityID, ok := s.platformIdentityFromPath(w, r)
	if !ok {
		return
	}
	var request platformMembershipRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.TenantID == uuid.Nil || request.UserID == uuid.Nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenant_id 与 user_id 均为必填")
		return
	}
	ctx := r.Context()
	user, err := s.st.UserByID(ctx, request.UserID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "用户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if user.TenantID != request.TenantID {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "账号不属于该租户")
		return
	}
	if user.Status == "archived" {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_state", "已归档账号不能关联平台身份")
		return
	}
	now := s.now().UTC()
	var linked bool
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := tx.LinkPlatformIdentityMember(ctx, identityID, request.TenantID, request.UserID, request.LinkSource, now)
		if err != nil {
			return err
		}
		linked = changed
		if err := s.appendAudit(ctx, tx, r, auditInput{
			ActorType: actorType(r), ActorID: actorID(r),
			Action: "platform.identity.member.linked", TargetType: "platform_identity",
			TargetID: identityID.String(), Outcome: "success",
			Detail: map[string]any{
				"tenant_id": request.TenantID, "user_id": request.UserID,
				"link_source": request.LinkSource, "changed": changed,
			},
		}); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return s.publish(tx, events.KindPlatformIdentityLinked, events.AggregatePlatformIdentity,
			identityID, nil, events.PlatformIdentityLinked{
				PlatformIdentityID: identityID, TenantID: request.TenantID,
				UserID: request.UserID, LinkSource: request.LinkSource,
			})
	})
	if err != nil {
		if errors.Is(err, store.ErrPlatformIdentityMembershipConflict) {
			platform.WriteProblem(w, r, http.StatusConflict, "membership_exists", "账号已关联其他平台身份")
			return
		}
		if store.IsForeignKeyViolation(err) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "租户或账号不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	member, err := s.st.PlatformIdentityMembership(ctx, identityID, request.TenantID, request.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !linked {
		platform.WriteJSON(w, http.StatusOK, member)
		return
	}
	w.Header().Set("Location", "/platform/v1/identities/"+identityID.String()+
		"/memberships/"+request.TenantID.String()+"/"+request.UserID.String())
	platform.WriteJSON(w, http.StatusCreated, member)
}

func (s *Server) platformUnlinkMembership(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityManagePermission) {
		return
	}
	identityID, ok := s.platformIdentityFromPath(w, r)
	if !ok {
		return
	}
	tenantID, tenantErr := uuid.Parse(chi.URLParam(r, "tenantID"))
	userID, userErr := uuid.Parse(chi.URLParam(r, "userID"))
	if tenantErr != nil || userErr != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenantID 或 userID 无效")
		return
	}
	ctx := r.Context()
	var removed bool
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := tx.UnlinkPlatformIdentityMember(ctx, identityID, tenantID, userID)
		if err != nil {
			return err
		}
		removed = changed
		if !changed {
			return nil
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			ActorType: actorType(r), ActorID: actorID(r),
			Action: "platform.identity.member.unlinked", TargetType: "platform_identity",
			TargetID: identityID.String(), Outcome: "success",
			Detail: map[string]any{"tenant_id": tenantID, "user_id": userID},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindPlatformIdentityUnlinked, events.AggregatePlatformIdentity,
			identityID, nil, events.PlatformIdentityLinked{
				PlatformIdentityID: identityID, TenantID: tenantID, UserID: userID,
			})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if !removed {
		platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "成员关系不存在")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type platformStatusRequest struct {
	Status string `json:"status"`
}

func (s *Server) platformSetIdentityStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityManagePermission) {
		return
	}
	identityID, ok := s.platformIdentityFromPath(w, r)
	if !ok {
		return
	}
	var request platformStatusRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Status != "active" && request.Status != "suspended" {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "status 必须是 active 或 suspended")
		return
	}
	ctx := r.Context()
	identity, err := s.st.PlatformIdentityByID(ctx, identityID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if identity.Status == "merged" {
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "invalid_state", "已合并的平台身份不能切换状态")
		return
	}
	now := s.now().UTC()
	changed := identity.Status != request.Status
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if changed {
			if err := tx.SetPlatformIdentityStatus(ctx, identityID, request.Status, now); err != nil {
				return err
			}
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			ActorType: actorType(r), ActorID: actorID(r),
			Action:     "platform.identity." + map[string]string{"active": "activated", "suspended": "suspended"}[request.Status],
			TargetType: "platform_identity", TargetID: identityID.String(), Outcome: "success",
			Detail: map[string]any{"previous": identity.Status, "status": request.Status, "changed": changed},
		}); err != nil {
			return err
		}
		if !changed {
			return nil
		}
		kind := events.KindPlatformIdentityActivated
		if request.Status == "suspended" {
			kind = events.KindPlatformIdentitySuspended
		}
		return s.publish(tx, kind, events.AggregatePlatformIdentity, identityID, nil,
			events.PlatformIdentityStatusChanged{
				PlatformIdentityID: identityID, Status: request.Status,
				Previous: identity.Status, ActorID: actorID(r),
			})
	})
	if err != nil {
		if errors.Is(err, store.ErrPlatformIdentityMerged) {
			platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "invalid_state", "已合并的平台身份不能切换状态")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	updated, err := s.st.PlatformIdentityByID(ctx, identityID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, updated)
}

type platformMergeRequest struct {
	SourceID uuid.UUID `json:"source_id"`
	TargetID uuid.UUID `json:"target_id"`
}

func (s *Server) platformMergeIdentities(w http.ResponseWriter, r *http.Request) {
	if !s.authorizePlatformIdentity(w, r, platformIdentityManagePermission) {
		return
	}
	var request platformMergeRequest
	if err := decodeBody(r, &request); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.SourceID == uuid.Nil || request.TargetID == uuid.Nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "source_id 与 target_id 均为必填")
		return
	}
	ctx := r.Context()
	source, err := s.st.PlatformIdentityByID(ctx, request.SourceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "源平台身份不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	target, err := s.st.PlatformIdentityByID(ctx, request.TargetID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "目标平台身份不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if request.SourceID == request.TargetID || target.Status == "merged" {
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "invalid_state", "来源与目标必须是不同的未合并身份")
		return
	}
	if source.Status == "merged" {
		if source.MergedInto != nil && *source.MergedInto == request.TargetID {
			platform.WriteJSON(w, http.StatusOK, target)
			return
		}
		platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "invalid_state", "源平台身份已合并到其他目标")
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		merged, err := tx.MergePlatformIdentities(ctx, request.SourceID, request.TargetID, now)
		if err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			ActorType: actorType(r), ActorID: actorID(r),
			Action: "platform.identity.merged", TargetType: "platform_identity",
			TargetID: request.TargetID.String(), Outcome: "success",
			Detail: map[string]any{
				"source_id": request.SourceID, "moved_memberships": merged.MovedMembers,
				"conflicts": merged.Conflicts, "canonical_email": merged.CanonicalEmail,
			},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindPlatformIdentityMerged, events.AggregatePlatformIdentity,
			request.TargetID, nil, events.PlatformIdentityMerged{
				SourceID: request.SourceID, TargetID: request.TargetID,
				MovedMemberships: merged.MovedMembers, Conflicts: merged.Conflicts,
				CanonicalEmail: merged.CanonicalEmail, ActorID: actorID(r),
			})
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrNotFound):
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "平台身份不存在")
		case errors.Is(err, store.ErrPlatformIdentityMerged):
			platform.WriteProblem(w, r, http.StatusUnprocessableEntity, "invalid_state", "已合并的平台身份不能再次合并")
		default:
			platform.InternalError(w, r, s.log, err)
		}
		return
	}
	mergedTarget, lookupErr := s.st.PlatformIdentityByID(ctx, request.TargetID)
	if lookupErr != nil {
		platform.InternalError(w, r, s.log, lookupErr)
		return
	}
	platform.WriteJSON(w, http.StatusOK, mergedTarget)
}

// writePlatformIdentityCredentialError maps a missing or inactive directory link to an
// explicit OAuth error instead of emitting a guessed or absent platform_id claim.
func writePlatformIdentityCredentialError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, errPlatformIdentityMissing):
		oauthError(w, http.StatusForbidden, "access_denied", "账号尚未关联平台身份，请联系平台管理员")
		return true
	case errors.Is(err, errPlatformIdentityInactive):
		oauthError(w, http.StatusForbidden, "access_denied", "账号的平台身份不可用")
		return true
	default:
		return false
	}
}

// platformIdentityForToken resolves a usable directory link for token issuance. Any state
// other than active fails closed with a typed error.
func (s *Server) platformIdentityForToken(ctx context.Context, tenantID, userID uuid.UUID) (*store.PlatformIdentity, error) {
	identity, err := s.st.PlatformIdentityForUser(ctx, tenantID, userID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errPlatformIdentityMissing
		}
		return nil, err
	}
	if identity.Status != "active" {
		return nil, errPlatformIdentityInactive
	}
	return identity, nil
}
