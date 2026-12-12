package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const upstreamStateCookie = "atrium_upstream_state"

type upstreamProvider struct {
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    oauth2.Config
	name     string
}

func newUpstreamProvider(ctx context.Context, issuer, clientID, clientSecret, redirectURI, name string) (*upstreamProvider, error) {
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		return nil, err
	}
	return &upstreamProvider{
		provider: provider,
		verifier: provider.Verifier(&oidc.Config{ClientID: clientID}),
		oauth: oauth2.Config{
			ClientID: clientID, ClientSecret: clientSecret,
			Endpoint: provider.Endpoint(), RedirectURL: redirectURI,
			Scopes: []string{oidc.ScopeOpenID, "profile", "email"},
		},
		name: name,
	}, nil
}

func randomState() (string, error) {
	buffer := make([]byte, 24)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// upstreamLogin starts an authorization-code flow with the configured external provider.
func (s *Server) upstreamLogin(w http.ResponseWriter, r *http.Request) {
	rid, err := uuid.Parse(r.URL.Query().Get("rid"))
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "登录请求无效", "缺少有效的登录请求标识。")
		return
	}
	request, err := s.st.AuthRequestByID(r.Context(), rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
		return
	}
	state, err := randomState()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	nonce, err := randomState()
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	verifier := oauth2.GenerateVerifier()
	cookieValue := rid.String() + "|" + state + "|" + nonce + "|" + verifier
	http.SetCookie(w, &http.Cookie{
		Name: upstreamStateCookie, Value: s.signedValue(cookieValue), Path: "/upstream",
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteLaxMode, MaxAge: 600,
	})
	target := s.upstream.oauth.AuthCodeURL(state,
		oauth2.SetAuthURLParam("nonce", nonce),
		oauth2.S256ChallengeOption(verifier),
	)
	http.Redirect(w, r, target, http.StatusFound)
}

type upstreamClaims struct {
	Subject       string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified *bool  `json:"email_verified"`
	Name          string `json:"name"`
	Username      string `json:"preferred_username"`
}

func (s *Server) upstreamCallback(w http.ResponseWriter, r *http.Request) {
	if s.upstream == nil {
		s.renderMessage(w, http.StatusNotFound, "外部登录未配置", "当前部署没有配置外部身份提供者。")
		return
	}
	if r.URL.Query().Get("error") != "" {
		s.renderMessage(w, http.StatusUnauthorized, "外部登录失败", "外部身份提供者返回了错误。")
		return
	}
	cookie, err := r.Cookie(upstreamStateCookie)
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "外部登录已过期", "请重新从登录页发起。")
		return
	}
	raw, ok := s.verifySignedValue(cookie.Value)
	if !ok {
		s.renderMessage(w, http.StatusBadRequest, "外部登录已过期", "登录状态校验失败。")
		return
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 4 || parts[1] != r.URL.Query().Get("state") {
		s.renderMessage(w, http.StatusBadRequest, "外部登录已过期", "登录状态不匹配。")
		return
	}
	rid, err := uuid.Parse(parts[0])
	if err != nil {
		s.renderMessage(w, http.StatusBadRequest, "外部登录已过期", "登录请求标识无效。")
		return
	}
	request, err := s.st.AuthRequestByID(r.Context(), rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: upstreamStateCookie, Value: "", Path: "/upstream", MaxAge: -1, HttpOnly: true})
	code := r.URL.Query().Get("code")
	if code == "" {
		s.renderMessage(w, http.StatusBadRequest, "外部登录失败", "授权码缺失。")
		return
	}
	token, err := s.upstream.oauth.Exchange(r.Context(), code, oauth2.VerifierOption(parts[3]))
	if err != nil {
		s.log.WarnContext(r.Context(), "upstream token exchange", "error", err)
		s.renderMessage(w, http.StatusBadGateway, "外部登录失败", "无法完成外部账号认证。")
		return
	}
	rawIDToken, _ := token.Extra("id_token").(string)
	if rawIDToken == "" {
		s.renderMessage(w, http.StatusBadGateway, "外部登录失败", "外部身份提供者没有返回 ID Token。")
		return
	}
	idToken, err := s.upstream.verifier.Verify(r.Context(), rawIDToken)
	if err != nil {
		s.log.WarnContext(r.Context(), "upstream id token", "error", err)
		s.renderMessage(w, http.StatusBadGateway, "外部登录失败", "ID Token 校验失败。")
		return
	}
	if idToken.Nonce != parts[2] {
		s.renderMessage(w, http.StatusBadRequest, "外部登录失败", "nonce 校验失败。")
		return
	}
	var claims upstreamClaims
	if err := idToken.Claims(&claims); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	user, err := s.upstreamUser(r.Context(), request, claims)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || err == errUpstreamEmailRequired {
			s.renderMessage(w, http.StatusUnauthorized, "外部登录失败", "外部账号没有可用邮箱，无法关联本地账号。")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	client, err := s.st.ClientByClientID(r.Context(), request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	session, err := s.completeLogin(r.Context(), r, user, client, request, []string{"fed"}, acrPassword)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
		platform.InternalError(w, r, s.log, err)
	}
}

var errUpstreamEmailRequired = errors.New("server: upstream email required")

func (s *Server) upstreamUser(ctx context.Context, request *store.AuthRequest, claims upstreamClaims) (*store.User, error) {
	providerName := s.upstream.name
	identity, err := s.st.UpstreamIdentity(ctx, providerName, claims.Subject)
	if err == nil {
		user, userErr := s.st.UserByID(ctx, identity.UserID)
		if userErr != nil {
			return nil, userErr
		}
		if user.Status != "active" {
			return nil, store.ErrNotFound
		}
		identity.LastLoginAt = s.now().UTC()
		_ = s.st.LinkUpstreamIdentity(ctx, identity)
		return user, nil
	}
	if err != store.ErrNotFound {
		return nil, err
	}
	email := strings.TrimSpace(claims.Email)
	verified := claims.EmailVerified != nil && *claims.EmailVerified
	if email == "" {
		return nil, errUpstreamEmailRequired
	}
	var user *store.User
	if verified {
		user, err = s.st.UserByEmail(ctx, request.TenantID, email)
		if err != nil && err != store.ErrNotFound {
			return nil, err
		}
	}
	if user == nil {
		now := s.now().UTC()
		username := upstreamUsername(claims.Username, email)
		password, err := randomToken()
		if err != nil {
			return nil, err
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			return nil, err
		}
		user = &store.User{
			ID: id.New(), TenantID: request.TenantID,
			Username: username, Email: email, DisplayName: firstNonEmpty(claims.Name, username),
			Status: "active", PasswordHash: hash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		role, err := s.st.RoleByKey(ctx, request.TenantID, "member")
		if err != nil {
			return nil, err
		}
		err = s.st.InTx(ctx, func(tx *store.Store) error {
			if err := tx.CreateUser(ctx, user); err != nil {
				return err
			}
			if err := tx.CreateBinding(ctx, &store.Binding{
				ID: id.New(), TenantID: request.TenantID, RoleID: role.ID, RoleKey: role.Key,
				SubjectKind: "user", SubjectID: user.ID, ScopeKind: "tenant", CreatedAt: now,
			}); err != nil {
				return err
			}
			return s.publish(tx, events.KindUserCreated, events.AggregateUser, user.ID, &request.TenantID, events.UserCreated{
				UserID: user.ID, TenantID: request.TenantID, Username: user.Username, Email: user.Email, DisplayName: user.DisplayName,
			})
		})
		if err != nil {
			return nil, err
		}
	}
	now := s.now().UTC()
	if err := s.st.LinkUpstreamIdentity(ctx, &store.UpstreamIdentity{
		Provider: providerName, Subject: claims.Subject, UserID: user.ID, Email: email,
		CreatedAt: now, LastLoginAt: now,
	}); err != nil {
		return nil, err
	}
	return user, nil
}

func upstreamUsername(preferred, email string) string {
	candidate := strings.ToLower(strings.TrimSpace(preferred))
	if candidate == "" {
		candidate = strings.ToLower(strings.SplitN(email, "@", 2)[0])
	}
	var builder strings.Builder
	for _, r := range candidate {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			builder.WriteRune(r)
		}
	}
	value := strings.Trim(builder.String(), ".-_")
	if value == "" {
		value = "user"
	}
	if len(value) > 24 {
		value = value[:24]
	}
	return value + "-" + strings.ToLower(id.New().String()[:8])
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
