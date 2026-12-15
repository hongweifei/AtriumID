package httpapi

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

// exchangeClientCredentials issues a machine-to-machine access token for an
// authenticated confidential client. The grant never represents a user: no ID
// token, refresh token, session or platform identity is created.
func (s *Server) exchangeClientCredentials(w http.ResponseWriter, r *http.Request, client *store.Client) {
	if client.IsPublic {
		oauthError(w, http.StatusBadRequest, "unauthorized_client", "公共客户端不能使用 client_credentials 授权类型")
		return
	}
	if !s.hasGrantType(client, "client_credentials") {
		oauthError(w, http.StatusBadRequest, "unauthorized_client", "该客户端未注册 client_credentials 授权类型")
		return
	}
	scopes := splitScopes(r.PostFormValue("scope"))
	if len(scopes) == 0 {
		scopes = append([]string(nil), client.Scopes...)
	} else if err := s.scopeAllowed(client, scopes); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "请求范围未在该客户端注册")
		return
	}
	if hasScope(scopes, "offline_access") {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "client_credentials 不签发刷新令牌，不能请求 offline_access")
		return
	}
	now := s.now().UTC()
	expiry := now.Add(s.cfg.Token.AccessTTL)
	access := oidc.ClientAccessClaims{
		Subject:   client.ClientID,
		Audience:  []string{"atrium"},
		Expiry:    expiry.Unix(),
		IssuedAt:  now.Unix(),
		NotBefore: now.Unix(),
		JTI:       uuid.NewString(),
		TenantID:  client.TenantID.String(),
		ClientID:  client.ClientID,
		Scope:     scopeString(scopes),
	}
	accessToken, err := s.issuer.SignClientAccess(access)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	err = s.st.InTx(r.Context(), func(tx *store.Store) error {
		return s.appendAudit(r.Context(), tx, r, auditInput{
			TenantID:   &client.TenantID,
			ActorType:  "client",
			ActorID:    client.ClientID,
			Action:     "oauth.token.client_credentials",
			TargetType: "client",
			TargetID:   client.ClientID,
			Outcome:    "success",
			Detail:     map[string]any{"scopes": scopes},
		})
	})
	if err != nil {
		s.log.ErrorContext(r.Context(), "audit client credentials token", "error", err)
	}
	s.recordTokenEvent("issued")
	platform.WriteJSON(w, http.StatusOK, tokenResponse{
		AccessToken: accessToken,
		TokenType:   "Bearer",
		ExpiresIn:   int(s.cfg.Token.AccessTTL.Seconds()),
		Scope:       scopeString(scopes),
	})
}
