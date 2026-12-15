package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	Scope        string `json:"scope"`
}

func oauthError(w http.ResponseWriter, status int, code, description string) {
	platform.WriteJSON(w, status, map[string]string{"error": code, "error_description": description})
}

func (s *Server) authenticateClient(r *http.Request) (*store.Client, error) {
	clientID, secret, ok := r.BasicAuth()
	if !ok {
		clientID = r.PostFormValue("client_id")
		secret = r.PostFormValue("client_secret")
	}
	if clientID == "" {
		return nil, errors.New("missing client credentials")
	}
	client, err := s.st.ClientByClientID(r.Context(), clientID)
	if err != nil {
		return nil, errors.New("unknown client")
	}
	if client.IsPublic {
		return client, nil
	}
	if secret == "" {
		return nil, errors.New("client secret is required")
	}
	if !clientSecretMatches(client, secret) {
		return nil, errors.New("client authentication failed")
	}
	return client, nil
}

// clientSecretMatches compares a presented secret with the stored hash in constant time.
func clientSecretMatches(client *store.Client, secret string) bool {
	digest := sha256.Sum256([]byte(secret))
	return subtle.ConstantTimeCompare(digest[:], client.SecretHash) == 1
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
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
	if !s.allowRateLimit(w, r, "oauth:token", client.ClientID, s.cfg.RateLimit.TokenPerClient) {
		return
	}
	switch grant := r.PostFormValue("grant_type"); grant {
	case "authorization_code":
		s.exchangeCode(w, r, client)
	case "refresh_token":
		s.exchangeRefresh(w, r, client)
	case "client_credentials":
		s.exchangeClientCredentials(w, r, client)
	case "":
		oauthError(w, http.StatusBadRequest, "invalid_request", "缺少 grant_type")
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "不支持的授权类型")
	}
}

func verifyPKCE(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	expected := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(expected), []byte(challenge)) == 1
}

func (s *Server) exchangeCode(w http.ResponseWriter, r *http.Request, client *store.Client) {
	ctx := r.Context()
	code := r.PostFormValue("code")
	redirectURI := r.PostFormValue("redirect_uri")
	verifier := r.PostFormValue("code_verifier")
	if code == "" || redirectURI == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "缺少 code 或 redirect_uri")
		return
	}
	if !s.hasGrantType(client, "authorization_code") {
		oauthError(w, http.StatusBadRequest, "unauthorized_client", "该客户端未注册 authorization_code 授权类型")
		return
	}
	now := s.now().UTC()
	request, err := s.st.ConsumeAuthCode(ctx, hashToken(code), now, now.Add(-s.cfg.Token.AuthorizationTTL))
	if err != nil {
		if err != store.ErrNotFound {
			platform.InternalError(w, r, s.log, err)
			return
		}
		s.handleCodeReplay(ctx, r, client, code)
		oauthError(w, http.StatusBadRequest, "invalid_grant", "授权码无效或已被使用")
		return
	}
	if request.ClientID != client.ClientID || request.RedirectURI != redirectURI || request.UserID == nil || request.SessionID == nil {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "授权码与本次请求不匹配")
		return
	}
	if request.CodeChallenge != "" {
		if verifier == "" || !verifyPKCE(verifier, request.CodeChallenge) {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "PKCE 校验失败")
			return
		}
	}
	if err := s.scopeAllowed(client, request.Scopes); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "客户端范围已变更，请重新授权")
		return
	}
	user, err := s.st.UserByID(ctx, *request.UserID)
	if err != nil || user.Status != "active" {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "账号当前不可用")
		return
	}
	session, err := s.st.SessionByID(ctx, *request.SessionID)
	if err != nil || !s.sessionLive(session) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "登录会话已失效")
		return
	}
	authTime := now
	if request.AuthTime != nil {
		authTime = *request.AuthTime
	}
	level, err := s.st.E2EEPolicy(ctx, request.TenantID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	accessToken, idToken, expiresIn, err := s.issueTokens(ctx, user, client, request.Scopes, request.SessionID.String(), authTime, request.AMR, request.ACR, request.Nonce, level)
	if err != nil {
		if !writePlatformIdentityCredentialError(w, r, err) {
			platform.InternalError(w, r, s.log, err)
		}
		return
	}
	response := tokenResponse{
		AccessToken: accessToken,
		TokenType:   "Bearer",
		ExpiresIn:   expiresIn,
		IDToken:     idToken,
		Scope:       scopeString(request.Scopes),
	}
	if hasScope(request.Scopes, "offline_access") && s.hasGrantType(client, "refresh_token") {
		refresh, err := s.createRefreshToken(ctx, user, client, session.ID, request.Scopes, request.AMR, authTime, now.Add(s.cfg.Token.RefreshTTL))
		if err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		response.RefreshToken = refresh
	}
	if err := s.st.InTx(ctx, func(tx *store.Store) error {
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &user.TenantID,
			ActorType:  "user",
			ActorID:    user.ID.String(),
			Action:     "oauth.token.code_exchanged",
			TargetType: "client",
			TargetID:   client.ClientID,
			Outcome:    "success",
			Detail:     map[string]any{"scopes": request.Scopes, "refresh_issued": response.RefreshToken != ""},
		})
	}); err != nil {
		s.log.ErrorContext(ctx, "audit token exchange", "error", err)
	}
	s.recordTokenEvent("issued")
	platform.WriteJSON(w, http.StatusOK, response)
}

// handleCodeReplay revokes the session and refresh tokens issued for a replayed code.
func (s *Server) handleCodeReplay(ctx context.Context, r *http.Request, client *store.Client, code string) {
	request, err := s.st.AuthRequestByCode(ctx, hashToken(code))
	if err != nil || request.ConsumedAt == nil || request.SessionID == nil || request.UserID == nil {
		return
	}
	now := s.now().UTC()
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeRefreshBySession(ctx, *request.SessionID, "authorization_code_replay", now); err != nil {
			return err
		}
		if err := tx.RevokeSession(ctx, *request.SessionID, "authorization_code_replay", now); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &request.TenantID,
			ActorType:  "user",
			ActorID:    request.UserID.String(),
			Action:     "oauth.authorize.code_replayed",
			TargetType: "client",
			TargetID:   client.ClientID,
			Outcome:    "denied",
			Detail:     map[string]any{"session_id": request.SessionID.String()},
		})
	})
	if err != nil {
		s.log.ErrorContext(ctx, "revoke replayed code session", "error", err)
	}
	s.recordTokenEvent("code_replay")
}

func (s *Server) issueTokens(ctx context.Context, user *store.User, client *store.Client, scopes []string, sessionID string, authTime time.Time, amr []string, acr string, nonce string, level policy.Level) (string, string, int, error) {
	now := s.now().UTC()
	identity, err := s.platformIdentityForToken(ctx, user.TenantID, user.ID)
	if err != nil {
		return "", "", 0, err
	}
	appRoles, err := s.st.ClientRoleKeys(ctx, user.TenantID, user.ID, client.ClientID)
	if err != nil {
		return "", "", 0, err
	}
	accessExpiry := now.Add(s.cfg.Token.AccessTTL)
	access := oidc.AccessClaims{
		Subject:    user.ID.String(),
		Audience:   []string{"atrium"},
		Expiry:     accessExpiry.Unix(),
		IssuedAt:   now.Unix(),
		NotBefore:  now.Unix(),
		JTI:        uuid.NewString(),
		SessionID:  sessionID,
		TenantID:   user.TenantID.String(),
		PlatformID: identity.ID.String(),
		ClientID:   client.ClientID,
		Scope:      scopeString(scopes),
		AMR:        amr,
		ACR:        acr,
		E2EE:       string(level),
		AppRoles:   appRoles,
	}
	accessToken, err := s.issuer.SignAccess(access)
	if err != nil {
		return "", "", 0, err
	}
	var idToken string
	if hasScope(scopes, "openid") {
		idExpiry := now.Add(s.cfg.Token.IDTTL)
		claims := oidc.IDClaims{
			Subject:           user.ID.String(),
			Audience:          client.ClientID,
			Expiry:            idExpiry.Unix(),
			IssuedAt:          now.Unix(),
			Nonce:             nonce,
			AuthTime:          authTime.Unix(),
			AMR:               amr,
			ACR:               acr,
			Name:              user.DisplayName,
			PreferredUsername: user.Username,
			SessionID:         sessionID,
			TenantID:          user.TenantID.String(),
			PlatformID:        identity.ID.String(),
			AppRoles:          appRoles,
		}
		if s.authorizationClaimsIncluded(scopes) {
			authorization, err := s.authorizationClaims(ctx, user.TenantID, user.ID)
			if err != nil {
				return "", "", 0, err
			}
			claims.SetAuthorizationClaims(authorization)
		}
		if user.Email != "" && !strings.HasPrefix(user.Email, "archived-") {
			claims.Email = user.Email
			claims.EmailVerified = true
		}
		idToken, err = s.issuer.SignID(claims)
		if err != nil {
			return "", "", 0, err
		}
	}
	return accessToken, idToken, int(s.cfg.Token.AccessTTL.Seconds()), nil
}

func (s *Server) createRefreshToken(ctx context.Context, user *store.User, client *store.Client, sessionID uuid.UUID, scopes []string, amr []string, authTime, expiresAt time.Time) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	record := &store.RefreshToken{
		TokenHash: hashToken(token),
		ID:        id.New(),
		FamilyID:  id.New(),
		ClientID:  client.ClientID,
		TenantID:  user.TenantID,
		UserID:    user.ID,
		SessionID: sessionID,
		Scopes:    scopes,
		AMR:       amr,
		AuthTime:  authTime,
		CreatedAt: s.now().UTC(),
		ExpiresAt: expiresAt,
	}
	if err := s.st.CreateRefreshToken(ctx, record); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Server) exchangeRefresh(w http.ResponseWriter, r *http.Request, client *store.Client) {
	ctx := r.Context()
	presented := r.PostFormValue("refresh_token")
	if presented == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "缺少 refresh_token")
		return
	}
	if !s.hasGrantType(client, "refresh_token") {
		oauthError(w, http.StatusBadRequest, "unauthorized_client", "该客户端未注册 refresh_token 授权类型")
		return
	}
	record, err := s.st.RefreshTokenByHash(ctx, hashToken(presented))
	if err != nil {
		if err == store.ErrNotFound {
			oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌无效")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	if record.ClientID != client.ClientID {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌与客户端不匹配")
		return
	}
	if err := s.scopeAllowed(client, record.Scopes); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_scope", "客户端范围已变更，请重新授权")
		return
	}
	now := s.now().UTC()
	if record.RevokedAt != nil {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌已撤销")
		return
	}
	if record.RotatedAt != nil {
		s.recordTokenEvent("refresh_reuse")
		if err := s.st.RevokeRefreshFamily(ctx, record.FamilyID, "refresh_token_reuse", now); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		logErr := s.st.InTx(ctx, func(tx *store.Store) error {
			return s.appendAudit(ctx, tx, r, auditInput{
				TenantID:   &record.TenantID,
				ActorType:  "user",
				ActorID:    record.UserID.String(),
				Action:     "oauth.refresh.reuse_detected",
				TargetType: "client",
				TargetID:   client.ClientID,
				Outcome:    "denied",
				Detail:     map[string]any{"family_id": record.FamilyID.String()},
			})
		})
		if logErr != nil {
			s.log.ErrorContext(ctx, "audit refresh reuse", "error", logErr)
		}
		oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌已失效")
		return
	}
	if now.After(record.ExpiresAt) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌已过期")
		return
	}
	session, err := s.st.SessionByID(ctx, record.SessionID)
	if err != nil || !s.sessionLive(session) {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "登录会话已失效")
		return
	}
	user, err := s.st.UserByID(ctx, record.UserID)
	if err != nil || user.Status != "active" {
		oauthError(w, http.StatusBadRequest, "invalid_grant", "账号当前不可用")
		return
	}
	level, err := s.st.E2EEPolicy(ctx, record.TenantID, nil)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	accessToken, idToken, expiresIn, err := s.issueTokens(ctx, user, client, record.Scopes, record.SessionID.String(), record.AuthTime, record.AMR, session.ACR, "", level)
	if err != nil {
		if !writePlatformIdentityCredentialError(w, r, err) {
			platform.InternalError(w, r, s.log, err)
		}
		return
	}
	next, err := randomToken()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	nextRecord := &store.RefreshToken{
		TokenHash: hashToken(next),
		ID:        id.New(),
		FamilyID:  record.FamilyID,
		ClientID:  record.ClientID,
		TenantID:  record.TenantID,
		UserID:    record.UserID,
		SessionID: record.SessionID,
		Scopes:    record.Scopes,
		AMR:       record.AMR,
		AuthTime:  record.AuthTime,
		CreatedAt: now,
		ExpiresAt: record.ExpiresAt,
	}
	err = s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RotateRefreshToken(ctx, record.TokenHash, nextRecord.TokenHash, now); err != nil {
			return err
		}
		if err := tx.CreateRefreshToken(ctx, nextRecord); err != nil {
			return err
		}
		return s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &record.TenantID,
			ActorType:  "user",
			ActorID:    record.UserID.String(),
			Action:     "oauth.token.refreshed",
			TargetType: "client",
			TargetID:   client.ClientID,
			Outcome:    "success",
		})
	})
	if err != nil {
		if errors.Is(err, store.ErrRefreshReuse) {
			s.recordTokenEvent("refresh_reuse")
			if revokeErr := s.st.RevokeRefreshFamily(ctx, record.FamilyID, "refresh_token_reuse", now); revokeErr != nil {
				s.log.ErrorContext(ctx, "revoke reused family", "error", revokeErr)
			}
			oauthError(w, http.StatusBadRequest, "invalid_grant", "刷新令牌已失效")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.recordTokenEvent("refreshed")
	platform.WriteJSON(w, http.StatusOK, tokenResponse{
		AccessToken:  accessToken,
		TokenType:    "Bearer",
		ExpiresIn:    expiresIn,
		RefreshToken: next,
		IDToken:      idToken,
		Scope:        scopeString(record.Scopes),
	})
}
