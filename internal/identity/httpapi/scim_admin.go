package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/scim"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

type scimTokenRequest struct {
	Name string `json:"name"`
}

// adminCreateSCIMToken returns the bearer token exactly once. Only its SHA-256 digest is
// persisted; the audit entry records the token id, never the secret.
func (s *Server) adminCreateSCIMToken(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "tenantID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenantID 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "identity.user.modify") {
		return
	}
	ctx := r.Context()
	tenant, err := s.st.TenantByID(ctx, tenantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "租户不存在")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if tenant.Status != "active" {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_state", "已停用或归档的租户不能创建 SCIM 令牌")
		return
	}
	var request scimTokenRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, scimBodyLimit))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "请求体无法读取")
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &request); err != nil {
			platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "请求体无法解析")
			return
		}
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		name = "SCIM"
	}
	if len(name) > 200 {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "令牌名称过长")
		return
	}
	secret, err := randomToken()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	now := s.now().UTC()
	token := &store.SCIMToken{
		ID: id.New(), TenantID: tenantID, Name: name, CreatedAt: now,
		CreatedBy: actorType(r) + ":" + actorID(r),
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateSCIMToken(ctx, token, scim.HashToken(secret)); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "scim.token.created", TargetType: "scim_token", TargetID: token.ID.String(),
			Outcome: "success", Detail: map[string]any{"name": token.Name},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusCreated, map[string]any{
		"id": token.ID, "tenant_id": token.TenantID, "name": token.Name,
		"token": secret, "created_at": token.CreatedAt, "created_by": token.CreatedBy,
	})
}

func (s *Server) adminListSCIMTokens(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "tenantID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenantID 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "identity.user.read") {
		return
	}
	if !s.requireTenant(w, r, tenantID) {
		return
	}
	tokens, err := s.st.ListSCIMTokens(r.Context(), tenantID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"tokens": tokens})
}

func (s *Server) adminRevokeSCIMToken(w http.ResponseWriter, r *http.Request) {
	tenantID, err := uuid.Parse(chi.URLParam(r, "tenantID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tenantID 无效")
		return
	}
	tokenID, err := uuid.Parse(chi.URLParam(r, "tokenID"))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "tokenID 无效")
		return
	}
	if !s.authorizeAdmin(w, r, tenantID, "identity.user.modify") {
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeSCIMToken(ctx, tenantID, tokenID, now); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID: &tenantID, ActorType: actorType(r), ActorID: actorID(r),
			Action: "scim.token.revoked", TargetType: "scim_token", TargetID: tokenID.String(),
			Outcome: "success",
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			platform.WriteProblem(w, r, http.StatusNotFound, "not_found", "SCIM 令牌不存在或已撤销")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{"status": "revoked", "token_id": tokenID})
}
