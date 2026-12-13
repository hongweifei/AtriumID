package httpapi

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/platform"
)

func (s *Server) userinfo(w http.ResponseWriter, r *http.Request) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") {
		w.Header().Set("WWW-Authenticate", `Bearer realm="atrium"`)
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "缺少访问令牌")
		return
	}
	claims, err := s.issuer.VerifyAccess(strings.TrimPrefix(header, "Bearer "))
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Bearer realm="atrium", error="invalid_token"`)
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "访问令牌无效")
		return
	}
	if !hasScope(strings.Fields(claims.Scope), "openid") {
		platform.WriteProblem(w, r, http.StatusForbidden, "insufficient_scope", "访问令牌缺少 openid scope")
		return
	}
	revoked, err := s.st.AccessTokenRevoked(r.Context(), claims.JTI, s.now().UTC())
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if revoked {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "访问令牌已撤销")
		return
	}
	if claims.SessionID != "" {
		sessionID, err := uuid.Parse(claims.SessionID)
		if err != nil {
			platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "访问令牌缺少有效会话")
			return
		}
		session, err := s.st.SessionByID(r.Context(), sessionID)
		if err != nil || !s.sessionLive(session) {
			platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "登录会话已失效")
			return
		}
	}
	user, err := s.st.UserByID(r.Context(), uuid.MustParse(claims.Subject))
	if err != nil || user.Status != "active" {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "invalid_token", "账号当前不可用")
		return
	}
	authorization, err := s.authorizationClaims(r.Context(), user.TenantID, user.ID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	body := map[string]any{
		"sub":                user.ID.String(),
		"name":               user.DisplayName,
		"preferred_username": user.Username,
		"tenant_id":          user.TenantID.String(),
		"amr":                claims.AMR,
		"acr":                claims.ACR,
		"sid":                claims.SessionID,
		"roles":              authorization.Roles,
		"groups":             authorization.Groups,
		"org_units":          authorization.OrgUnits,
		"permissions":        authorization.Permissions,
	}
	if user.Email != "" && !strings.HasPrefix(user.Email, "archived-") {
		body["email"] = user.Email
		body["email_verified"] = true
	}
	platform.WriteJSON(w, http.StatusOK, body)
}
