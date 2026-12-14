package httpapi

import (
	"context"
	"net/http"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

// authorizeMatrixAdmin requires deployment settings permission for user
// principals. Service credentials already hold platform-wide access.
func (s *Server) authorizeMatrixAdmin(w http.ResponseWriter, r *http.Request, write bool) bool {
	principal := principalFrom(r.Context())
	if principal.Kind == "service" {
		return true
	}
	if principal.TenantID == nil {
		platform.WriteProblem(w, r, http.StatusForbidden, "forbidden", "调用主体没有租户范围")
		return false
	}
	permission := "deployment.settings.read"
	if write {
		permission = "deployment.settings.write"
	}
	return s.authorizeAdmin(w, r, *principal.TenantID, permission)
}

func (s *Server) matrixAdminAvailable(w http.ResponseWriter, r *http.Request) bool {
	if s.matrix == nil {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "matrix_unavailable", "Matrix 控制面未启用")
		return false
	}
	return true
}

func (s *Server) auditAdminMatrix(ctx context.Context, r *http.Request, action, targetType, targetID, outcome string, detail map[string]any) {
	principal := principalFrom(ctx)
	input := auditInput{
		ActorType: principal.Kind, ActorID: principal.ID,
		Action: action, TargetType: targetType, TargetID: targetID, Outcome: outcome, Detail: detail,
	}
	if principal.TenantID != nil {
		input.TenantID = principal.TenantID
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, input)
	}); err != nil {
		s.log.WarnContext(ctx, "record matrix admin audit failed", "action", action, "error", err)
	}
}

func (s *Server) adminMatrixStatus(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeMatrixAdmin(w, r, false) || !s.matrixAdminAvailable(w, r) {
		return
	}
	status, err := s.matrixStatus(r.Context())
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_status_failed", err.Error())
		return
	}
	platform.WriteJSON(w, http.StatusOK, status)
}

func (s *Server) adminMatrixApply(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.authorizeMatrixAdmin(w, r, true) || !s.matrixAdminAvailable(w, r) {
		return
	}
	extendMatrixWriteDeadline(w)
	result, err := s.applyMatrix(ctx)
	if err != nil {
		s.auditAdminMatrix(ctx, r, "matrix.apply", "deployment", "matrix", "failure", map[string]any{"error": err.Error()})
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_apply_failed", err.Error())
		return
	}
	s.auditAdminMatrix(ctx, r, "matrix.apply", "deployment", "matrix", "success", map[string]any{
		"changed": result.Changed, "recreated": result.Recreated, "config_hash": result.ConfigHash,
	})
	platform.WriteJSON(w, http.StatusOK, result)
}

func (s *Server) adminMatrixUsers(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeMatrixAdmin(w, r, false) || !s.matrixAdminAvailable(w, r) {
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	page, err := matrixCall(r.Context(), func(callCtx context.Context) (matrixctl.UserPage, error) {
		return s.matrix.Users(callCtx, r.URL.Query().Get("search"), from, limit)
	})
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_users_failed", err.Error())
		return
	}
	platform.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) adminMatrixRooms(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeMatrixAdmin(w, r, false) || !s.matrixAdminAvailable(w, r) {
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	page, err := matrixCall(r.Context(), func(callCtx context.Context) (matrixctl.RoomPage, error) {
		return s.matrix.Rooms(callCtx, r.URL.Query().Get("search"), from, limit)
	})
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_rooms_failed", err.Error())
		return
	}
	platform.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) adminMatrixMedia(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeMatrixAdmin(w, r, false) || !s.matrixAdminAvailable(w, r) {
		return
	}
	from, limit, err := matrixPagination(r)
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	page, err := matrixCall(r.Context(), func(callCtx context.Context) (matrixctl.MediaPage, error) {
		return s.matrix.Media(callCtx, r.URL.Query().Get("server"), from, limit)
	})
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_media_failed", err.Error())
		return
	}
	platform.WriteJSON(w, http.StatusOK, page)
}

func (s *Server) adminMatrixServer(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeMatrixAdmin(w, r, false) || !s.matrixAdminAvailable(w, r) {
		return
	}
	if !s.matrix.AdminEnabled() {
		platform.WriteProblem(w, r, http.StatusServiceUnavailable, "matrix_admin_unavailable", "未配置 Synapse 管理 API 地址与令牌")
		return
	}
	version, err := matrixCall(r.Context(), func(callCtx context.Context) (matrixctl.ServerVersion, error) {
		return s.matrix.ServerVersion(callCtx)
	})
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadGateway, "matrix_server_failed", err.Error())
		return
	}
	platform.WriteJSON(w, http.StatusOK, version)
}
