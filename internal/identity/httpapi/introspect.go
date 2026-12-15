package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
)

func (s *Server) introspect(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "请求体无法解析")
		return
	}
	client, err := s.authenticateClient(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="atrium"`)
		oauthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !s.allowRateLimit(w, r, "oauth:introspect", client.ClientID, s.cfg.RateLimit.IntrospectPerClient) {
		return
	}
	token := r.PostFormValue("token")
	if token == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "缺少 token")
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	if claims, err := s.issuer.VerifyAccess(token); err == nil {
		active := true
		revoked, err := s.st.AccessTokenRevoked(ctx, claims.JTI, now)
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		if revoked {
			active = false
		}
		if active && claims.SubjectType == oidc.SubjectTypeClient {
			client, err := s.st.ClientByClientID(ctx, claims.ClientID)
			switch {
			case errors.Is(err, store.ErrNotFound):
				active = false
			case err != nil:
				platform.InternalError(w, r, s.log, err)
				return
			default:
				active = !client.IsPublic && s.hasGrantType(client, "client_credentials") &&
					client.TenantID.String() == claims.TenantID
			}
			if !active {
				platform.WriteJSON(w, http.StatusOK, map[string]any{"active": false})
				return
			}
			platform.WriteJSON(w, http.StatusOK, map[string]any{
				"active":       true,
				"scope":        claims.Scope,
				"client_id":    claims.ClientID,
				"token_type":   "Bearer",
				"exp":          claims.Expiry,
				"iat":          claims.IssuedAt,
				"sub":          claims.Subject,
				"aud":          claims.Audience,
				"iss":          claims.Issuer,
				"jti":          claims.JTI,
				"tenant_id":    claims.TenantID,
				"subject_type": oidc.SubjectTypeClient,
			})
			return
		}
		if active && claims.SessionID != "" {
			sessionID, err := uuid.Parse(claims.SessionID)
			if err != nil {
				active = false
			} else {
				session, err := s.st.SessionByID(ctx, sessionID)
				if err != nil || !s.sessionLive(session) {
					active = false
				}
			}
		}
		if active {
			// The platform_id claim is a snapshot of issuance time. Resolve the linked
			// identity from the token's tenant and subject so an old token reflects a
			// suspension that happened afterwards.
			tenantID, tenantErr := uuid.Parse(claims.TenantID)
			userID, userErr := uuid.Parse(claims.Subject)
			if tenantErr != nil || userErr != nil || !s.platformIdentityActive(ctx, tenantID, userID) {
				active = false
			}
		}
		if !active {
			platform.WriteJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}
		platform.WriteJSON(w, http.StatusOK, map[string]any{
			"active":     true,
			"scope":      claims.Scope,
			"client_id":  claims.ClientID,
			"token_type": "Bearer",
			"exp":        claims.Expiry,
			"iat":        claims.IssuedAt,
			"sub":        claims.Subject,
			"aud":        claims.Audience,
			"iss":        claims.Issuer,
			"jti":        claims.JTI,
			"sid":        claims.SessionID,
			"tenant_id":  claims.TenantID,
			"amr":        claims.AMR,
			"acr":        claims.ACR,
			"e2ee":       claims.E2EE,
		})
		return
	}
	record, err := s.st.RefreshTokenByHash(ctx, hashToken(token))
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteJSON(w, http.StatusOK, map[string]any{"active": false})
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	active := record.RevokedAt == nil && record.RotatedAt == nil && now.Before(record.ExpiresAt)
	if active {
		session, err := s.st.SessionByID(ctx, record.SessionID)
		if err != nil || !s.sessionLive(session) {
			active = false
		} else if !s.platformIdentityActive(ctx, record.TenantID, record.UserID) {
			active = false
		}
	}
	if !active {
		platform.WriteJSON(w, http.StatusOK, map[string]any{"active": false})
		return
	}
	user, err := s.st.UserByID(ctx, record.UserID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, map[string]any{
		"active":     true,
		"scope":      scopeString(record.Scopes),
		"client_id":  record.ClientID,
		"token_type": "refresh_token",
		"exp":        record.ExpiresAt.Unix(),
		"iat":        record.CreatedAt.Unix(),
		"sub":        record.UserID.String(),
		"username":   user.Username,
		"sid":        record.SessionID.String(),
		"tenant_id":  record.TenantID.String(),
		"amr":        record.AMR,
	})
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "请求体无法解析")
		return
	}
	client, err := s.authenticateClient(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="atrium"`)
		oauthError(w, http.StatusUnauthorized, "invalid_client", err.Error())
		return
	}
	if !s.allowRateLimit(w, r, "oauth:revoke", client.ClientID, s.cfg.RateLimit.RevokePerClient) {
		return
	}
	token := r.PostFormValue("token")
	if token == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "缺少 token")
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	if claims, verifyErr := s.issuer.VerifyAccess(token); verifyErr == nil {
		if claims.ClientID != client.ClientID {
			platform.WriteJSON(w, http.StatusOK, nil)
			return
		}
		if err := s.st.RevokeAccessToken(ctx, claims.JTI, time.Unix(claims.Expiry, 0), now, "client_revocation"); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		platform.WriteJSON(w, http.StatusOK, nil)
		return
	}
	record, err := s.st.RefreshTokenByHash(ctx, hashToken(token))
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteJSON(w, http.StatusOK, nil)
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if record.ClientID != client.ClientID {
		platform.WriteJSON(w, http.StatusOK, nil)
		return
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeRefreshFamily(ctx, record.FamilyID, "client_revocation", now); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &record.TenantID,
			ActorType:  "client",
			ActorID:    client.ClientID,
			Action:     "oauth.token.revoked",
			TargetType: "user",
			TargetID:   record.UserID.String(),
			Outcome:    "success",
			Detail:     map[string]any{"family_id": record.FamilyID.String()},
		})
	})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	platform.WriteJSON(w, http.StatusOK, nil)
}
