package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"golang.org/x/oauth2"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/auth"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/identity/upstream"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const upstreamStateCookie = "atrium_upstream_state"

func randomState() (string, error) {
	buffer := make([]byte, 24)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// upstreamLogin starts an authorization-code flow with one external provider.
func (s *Server) upstreamLogin(w http.ResponseWriter, r *http.Request) {
	provider, ok := s.upstreams[chi.URLParam(r, "provider")]
	if !ok {
		s.renderMessage(w, r, http.StatusNotFound, "外部登录未配置", "当前部署没有配置该外部身份提供者。")
		return
	}
	rid, err := uuid.Parse(r.URL.Query().Get("rid"))
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "登录请求无效", "缺少有效的登录请求标识。")
		return
	}
	request, err := s.st.AuthRequestByID(r.Context(), rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, r, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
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
	cookieValue := provider.ID() + "|" + rid.String() + "|" + state + "|" + nonce + "|" + verifier
	http.SetCookie(w, &http.Cookie{
		Name: upstreamStateCookie, Value: s.signedValue(cookieValue), Path: "/upstream",
		HttpOnly: true, Secure: !s.cfg.InsecureHTTP, SameSite: http.SameSiteLaxMode, MaxAge: 600,
	})
	http.Redirect(w, r, provider.AuthURL(state, nonce, verifier), http.StatusFound)
}

func (s *Server) upstreamCallback(w http.ResponseWriter, r *http.Request) {
	providerID := chi.URLParam(r, "provider")
	provider, ok := s.upstreams[providerID]
	if !ok {
		s.renderMessage(w, r, http.StatusNotFound, "外部登录未配置", "当前部署没有配置该外部身份提供者。")
		return
	}
	if r.URL.Query().Get("error") != "" {
		s.renderMessage(w, r, http.StatusUnauthorized, "外部登录失败", "外部身份提供者返回了错误。")
		return
	}
	cookie, err := r.Cookie(upstreamStateCookie)
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "外部登录已过期", "请重新从登录页发起。")
		return
	}
	raw, ok := s.verifySignedValue(cookie.Value)
	if !ok {
		s.renderMessage(w, r, http.StatusBadRequest, "外部登录已过期", "登录状态校验失败。")
		return
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) != 5 || parts[0] != provider.ID() || parts[2] != r.URL.Query().Get("state") {
		s.renderMessage(w, r, http.StatusBadRequest, "外部登录已过期", "登录状态不匹配。")
		return
	}
	rid, err := uuid.Parse(parts[1])
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "外部登录已过期", "登录请求标识无效。")
		return
	}
	request, err := s.st.AuthRequestByID(r.Context(), rid)
	if err != nil || request.ConsumedAt != nil || s.now().UTC().After(request.ExpiresAt) {
		s.renderMessage(w, r, http.StatusGone, "登录请求已失效", "请重新从应用发起登录。")
		return
	}
	http.SetCookie(w, &http.Cookie{Name: upstreamStateCookie, Value: "", Path: "/upstream", MaxAge: -1, HttpOnly: true})
	code := r.URL.Query().Get("code")
	if code == "" {
		s.renderMessage(w, r, http.StatusBadRequest, "外部登录失败", "授权码缺失。")
		return
	}
	identity, err := provider.Exchange(r.Context(), code, parts[4], parts[3])
	if err != nil {
		s.log.WarnContext(r.Context(), "upstream identity exchange", "provider", providerID, "error", err)
		s.renderMessage(w, r, http.StatusBadGateway, "外部登录失败", "无法完成外部账号认证。")
		return
	}
	user, err := s.upstreamUser(r.Context(), request, providerID, identity)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.renderMessage(w, r, http.StatusUnauthorized, "外部登录失败", "外部账号已停用或无法关联本地账号。")
			return
		}
		platform.InternalError(w, r, s.log, err)
		return
	}
	decision, err := s.mfaDecision(r.Context(), user.TenantID, user.ID, policy.LoginContext{})
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if decision.Required {
		s.renderMessage(w, r, http.StatusForbidden, "需要多因素认证", "该账号按策略要求多因素认证，请使用账号密码与动态验证码登录。")
		return
	}
	client, err := s.st.ClientByClientID(r.Context(), request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	ownerID := uuid.Nil
	if owner, identity, ownerErr := s.credentialOwnerFor(r.Context(), user); ownerErr == nil {
		ownerID = credentialUserID(identity, owner)
	}
	session, err := s.completeLogin(r.Context(), r, user, ownerID, client, request, []string{"fed"}, acrPassword)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	s.setSessionCookie(w, session, s.cfg.Session.IdleTTL)
	if err := s.authorizeAfterAuthentication(w, r, request); err != nil {
		platform.InternalError(w, r, s.log, err)
	}
}

func (s *Server) upstreamUser(ctx context.Context, request *store.AuthRequest, providerID string, identity upstream.Identity) (*store.User, error) {
	if strings.TrimSpace(identity.Subject) == "" {
		return nil, errors.New("外部身份缺少用户标识")
	}
	identity.Provider = providerID
	known, err := s.st.UpstreamIdentity(ctx, request.TenantID, providerID, identity.Subject)
	if err == nil {
		user, userErr := s.st.UserByID(ctx, known.UserID)
		if userErr != nil {
			return nil, userErr
		}
		if user.TenantID != request.TenantID || user.Status != "active" {
			return nil, store.ErrNotFound
		}
		known.LastLoginAt = s.now().UTC()
		_ = s.st.LinkUpstreamIdentity(ctx, known)
		return user, nil
	}
	if err != store.ErrNotFound {
		return nil, err
	}
	email := strings.TrimSpace(identity.Email)
	verified := identity.EmailVerified
	if email == "" {
		sum := sha256.Sum256([]byte(providerID + "\x00" + identity.Subject))
		email = providerID + "-" + hex.EncodeToString(sum[:8]) + "@external.invalid"
		verified = false
	}
	var user *store.User
	if verified {
		user, err = s.st.UserByEmail(ctx, request.TenantID, email)
		if err != nil && err != store.ErrNotFound {
			return nil, err
		}
		if user != nil && user.TenantID != request.TenantID {
			return nil, store.ErrNotFound
		}
	}
	if user == nil {
		now := s.now().UTC()
		username := upstreamUsername(identity.Username, email)
		password, err := randomToken()
		if err != nil {
			return nil, err
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			return nil, err
		}
		var verifiedAt *time.Time
		if verified {
			verifiedAt = &now
		}
		user = &store.User{
			ID: id.New(), TenantID: request.TenantID,
			Username: username, Email: email, DisplayName: firstNonEmpty(identity.Name, username),
			Status: "active", PasswordHash: hash, PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
			EmailVerifiedAt: verifiedAt,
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
		TenantID: request.TenantID, Provider: providerID, Subject: identity.Subject, UserID: user.ID, Email: email,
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
