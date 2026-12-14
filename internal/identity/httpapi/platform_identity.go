package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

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

// platformDirectoryActor identifies who mutated the directory. The management API passes
// the authenticated principal; the console passes the signed-in operator.
type platformDirectoryActor struct {
	Type string
	ID   string
}

func platformDirectoryActorFromRequest(r *http.Request) platformDirectoryActor {
	return platformDirectoryActor{Type: actorType(r), ID: actorID(r)}
}

// normalizePlatformLinkSource applies the store's default so the audit detail records the
// source that was actually persisted.
func normalizePlatformLinkSource(source string) string {
	source = strings.TrimSpace(source)
	if source == "" {
		return "manual"
	}
	return source
}

// Link target refusals shared by the management API and the console, so a missing tenant,
// a mismatched tenant and an archived account produce identical semantics on both surfaces.
var (
	errPlatformLinkTenantMismatch = errors.New("server: platform link account belongs to another tenant")
	errPlatformLinkUserArchived   = errors.New("server: archived account cannot link a platform identity")
)

func platformLinkTargetError(tenantID uuid.UUID, user *store.User) error {
	if user.TenantID != tenantID {
		return errPlatformLinkTenantMismatch
	}
	if user.Status == "archived" {
		return errPlatformLinkUserArchived
	}
	return nil
}

// linkPlatformIdentityMember persists one link and records the audit entry and domain
// event inside the caller's transaction. changed is false for an idempotent relink.
func (s *Server) linkPlatformIdentityMember(ctx context.Context, r *http.Request, tx *store.Store, actor platformDirectoryActor, identityID, tenantID, userID uuid.UUID, source string, now time.Time) (bool, error) {
	source = normalizePlatformLinkSource(source)
	changed, err := tx.LinkPlatformIdentityMember(ctx, identityID, tenantID, userID, source, now)
	if err != nil {
		return false, err
	}
	if err := s.appendAudit(ctx, tx, r, auditInput{
		ActorType: actor.Type, ActorID: actor.ID,
		Action: "platform.identity.member.linked", TargetType: "platform_identity",
		TargetID: identityID.String(), Outcome: "success",
		Detail: map[string]any{
			"tenant_id": tenantID, "user_id": userID,
			"link_source": source, "changed": changed,
		},
	}); err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if err := s.publish(tx, events.KindPlatformIdentityLinked, events.AggregatePlatformIdentity,
		identityID, nil, events.PlatformIdentityLinked{
			PlatformIdentityID: identityID, TenantID: tenantID,
			UserID: userID, LinkSource: source,
		}); err != nil {
		return true, err
	}
	return true, nil
}

// unlinkPlatformIdentityMember removes one link and records the audit entry and domain
// event inside the caller's transaction. removed is false when the link was already gone.
func (s *Server) unlinkPlatformIdentityMember(ctx context.Context, r *http.Request, tx *store.Store, actor platformDirectoryActor, identityID, tenantID, userID uuid.UUID) (bool, error) {
	removed, err := tx.UnlinkPlatformIdentityMember(ctx, identityID, tenantID, userID)
	if err != nil {
		return false, err
	}
	if !removed {
		return false, nil
	}
	if err := s.appendAudit(ctx, tx, r, auditInput{
		ActorType: actor.Type, ActorID: actor.ID,
		Action: "platform.identity.member.unlinked", TargetType: "platform_identity",
		TargetID: identityID.String(), Outcome: "success",
		Detail: map[string]any{"tenant_id": tenantID, "user_id": userID},
	}); err != nil {
		return true, err
	}
	return true, s.publish(tx, events.KindPlatformIdentityUnlinked, events.AggregatePlatformIdentity,
		identityID, nil, events.PlatformIdentityLinked{
			PlatformIdentityID: identityID, TenantID: tenantID, UserID: userID,
		})
}

// platformIdentityTransition reports the outcome of a status change, including the
// authentication state a suspension revoked.
type platformIdentityTransition struct {
	Changed     bool
	Revocations store.PlatformIdentityRevocation
}

// transitionPlatformIdentityStatus applies active/suspended and records the audit entry and
// domain event inside the caller's transaction. Suspending also revokes every live session
// and refresh token of the linked accounts in that same transaction; activating never
// restores them. changed is false when the state was already equal.
func (s *Server) transitionPlatformIdentityStatus(ctx context.Context, r *http.Request, tx *store.Store, actor platformDirectoryActor, identity *store.PlatformIdentity, status string, now time.Time) (platformIdentityTransition, error) {
	result := platformIdentityTransition{Changed: identity.Status != status}
	if result.Changed {
		if err := tx.SetPlatformIdentityStatus(ctx, identity.ID, status, now); err != nil {
			return result, err
		}
		if status == "suspended" {
			revocations, err := tx.RevokePlatformIdentityAccess(ctx, identity.ID, "platform_identity_suspended", now)
			if err != nil {
				return result, err
			}
			result.Revocations = revocations
		}
	}
	if err := s.appendAudit(ctx, tx, r, auditInput{
		ActorType: actor.Type, ActorID: actor.ID,
		Action:     "platform.identity." + map[string]string{"active": "activated", "suspended": "suspended"}[status],
		TargetType: "platform_identity", TargetID: identity.ID.String(), Outcome: "success",
		Detail: map[string]any{
			"previous": identity.Status, "status": status, "changed": result.Changed,
			"revoked_accounts": result.Revocations.Accounts, "revoked_sessions": result.Revocations.Sessions,
			"revoked_refresh_tokens": result.Revocations.RefreshTokens,
		},
	}); err != nil {
		return result, err
	}
	if !result.Changed {
		return result, nil
	}
	kind := events.KindPlatformIdentityActivated
	if status == "suspended" {
		kind = events.KindPlatformIdentitySuspended
	}
	if err := s.publish(tx, kind, events.AggregatePlatformIdentity, identity.ID, nil,
		events.PlatformIdentityStatusChanged{
			PlatformIdentityID: identity.ID, Status: status, Previous: identity.Status,
			ActorID: actor.ID, RevokedAccounts: result.Revocations.Accounts,
			RevokedSessions: result.Revocations.Sessions, RevokedRefreshTokens: result.Revocations.RefreshTokens,
		}); err != nil {
		return result, err
	}
	return result, nil
}

// mergePlatformIdentities merges source into target and records the audit entry and domain
// event inside the caller's transaction.
func (s *Server) mergePlatformIdentities(ctx context.Context, r *http.Request, tx *store.Store, actor platformDirectoryActor, sourceID, targetID uuid.UUID, now time.Time) (store.PlatformIdentityMergeResult, error) {
	merged, err := tx.MergePlatformIdentities(ctx, sourceID, targetID, now)
	if err != nil {
		return merged, err
	}
	if err := s.appendAudit(ctx, tx, r, auditInput{
		ActorType: actor.Type, ActorID: actor.ID,
		Action: "platform.identity.merged", TargetType: "platform_identity",
		TargetID: targetID.String(), Outcome: "success",
		Detail: map[string]any{
			"source_id": sourceID, "moved_memberships": merged.MovedMembers,
			"conflicts": merged.Conflicts, "canonical_email": merged.CanonicalEmail,
		},
	}); err != nil {
		return merged, err
	}
	return merged, s.publish(tx, events.KindPlatformIdentityMerged, events.AggregatePlatformIdentity,
		targetID, nil, events.PlatformIdentityMerged{
			SourceID: sourceID, TargetID: targetID,
			MovedMemberships: merged.MovedMembers, Conflicts: merged.Conflicts,
			CanonicalEmail: merged.CanonicalEmail, ActorID: actor.ID,
		})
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
	platform.WriteJSON(w, http.StatusOK, identity)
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
	err = platformLinkTargetError(request.TenantID, user)
	if errors.Is(err, errPlatformLinkTenantMismatch) {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "账号不属于该租户")
		return
	}
	if errors.Is(err, errPlatformLinkUserArchived) {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_state", "已归档账号不能关联平台身份")
		return
	}
	now := s.now().UTC()
	actor := platformDirectoryActorFromRequest(r)
	var linked bool
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := s.linkPlatformIdentityMember(ctx, r, tx, actor, identityID, request.TenantID, request.UserID, request.LinkSource, now)
		linked = changed
		return err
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
	actor := platformDirectoryActorFromRequest(r)
	var removed bool
	err := s.st.InTx(ctx, func(tx *store.Store) error {
		changed, err := s.unlinkPlatformIdentityMember(ctx, r, tx, actor, identityID, tenantID, userID)
		removed = changed
		return err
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
	actor := platformDirectoryActorFromRequest(r)
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		_, err := s.transitionPlatformIdentityStatus(ctx, r, tx, actor, identity, request.Status, now)
		return err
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
	actor := platformDirectoryActorFromRequest(r)
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		_, err := s.mergePlatformIdentities(ctx, r, tx, actor, request.SourceID, request.TargetID, now)
		return err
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

// platformIdentityActive reports the current directory state for a tenant account. It
// never trusts a token's platform_id claim, which is only a snapshot of issuance time.
func (s *Server) platformIdentityActive(ctx context.Context, tenantID, userID uuid.UUID) bool {
	identity, err := s.st.PlatformIdentityForUser(ctx, tenantID, userID)
	return err == nil && identity.Status == "active"
}

// requirePlatformIdentityActive rejects an authenticated tenant-account request whose
// directory link is missing or suspended. Service principals never reach this helper.
func (s *Server) requirePlatformIdentityActive(w http.ResponseWriter, r *http.Request, tenantID, userID uuid.UUID) bool {
	_, err := s.platformIdentityForToken(r.Context(), tenantID, userID)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errPlatformIdentityMissing):
		platform.WriteProblem(w, r, http.StatusForbidden, "platform_identity_missing", "账号未关联平台身份，请联系平台管理员")
		return false
	case errors.Is(err, errPlatformIdentityInactive):
		platform.WriteProblem(w, r, http.StatusForbidden, "platform_identity_suspended", "平台身份已暂停，请联系平台管理员")
		return false
	default:
		platform.InternalError(w, r, s.log, err)
		return false
	}
}
