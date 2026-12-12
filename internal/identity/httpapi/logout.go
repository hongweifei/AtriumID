package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// LogoutClaims is the back-channel logout token payload.
type LogoutClaims struct {
	Issuer    string         `json:"iss"`
	Audience  string         `json:"aud"`
	IssuedAt  int64          `json:"iat"`
	Expiry    int64          `json:"exp"`
	JTI       string         `json:"jti"`
	Subject   string         `json:"sub,omitempty"`
	SessionID string         `json:"sid,omitempty"`
	Events    map[string]any `json:"events"`
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "请求参数无法解析")
		return
	}
	ctx := r.Context()
	idTokenHint := r.FormValue("id_token_hint")
	clientID := r.FormValue("client_id")
	postLogout := r.FormValue("post_logout_redirect_uri")
	state := r.FormValue("state")

	var revoked []*store.Session
	if session, err := s.currentSession(r); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	} else if session != nil {
		if err := s.revokeSession(ctx, r, session, "rp_initiated_logout"); err != nil {
			platform.InternalError(w, r, s.log, err)
			return
		}
		revoked = append(revoked, session)
	}
	if idTokenHint != "" {
		claims, err := s.issuer.VerifyID(idTokenHint, "")
		if err == nil && claims.SessionID != "" {
			if sid, parseErr := uuid.Parse(claims.SessionID); parseErr == nil {
				session, loadErr := s.st.SessionByID(ctx, sid)
				if loadErr == nil && s.sessionLive(session) && !containsSession(revoked, session.ID) {
					if err := s.revokeSession(ctx, r, session, "rp_initiated_logout"); err != nil {
						platform.InternalError(w, r, s.log, err)
						return
					}
					revoked = append(revoked, session)
				}
			}
		}
	}
	s.clearSessionCookie(w)
	for _, session := range revoked {
		s.dispatchBackchannelLogout(ctx, session)
	}
	if postLogout != "" && clientID != "" {
		client, err := s.st.ClientByClientID(ctx, clientID)
		if err == nil && s.postLogoutRedirectAllowed(client, postLogout) {
			target := postLogout
			if state != "" {
				separator := "?"
				if containsQuery(target) {
					separator = "&"
				}
				target = target + separator + url.Values{"state": {state}}.Encode()
			}
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
	}
	localizer := i18n.FromContext(r.Context())
	s.render(w, http.StatusOK, "message", pageData{
		Locale: localizer.Locale(), Title: localizer.T("已退出"),
		Message: localizer.T("当前设备的登录状态已经结束。"),
	})
}

func containsSession(sessions []*store.Session, id uuid.UUID) bool {
	for _, session := range sessions {
		if session.ID == id {
			return true
		}
	}
	return false
}

// revokeSession terminates a session and publishes the downstream invalidation event.
func (s *Server) revokeSession(ctx context.Context, r *http.Request, session *store.Session, reason string) error {
	now := s.now().UTC()
	return s.st.InTx(ctx, func(tx *store.Store) error {
		if err := tx.RevokeSession(ctx, session.ID, reason, now); err != nil {
			return err
		}
		if err := tx.RevokeRefreshBySession(ctx, session.ID, reason, now); err != nil {
			return err
		}
		if err := s.appendAudit(ctx, tx, r, auditInput{
			TenantID:   &session.TenantID,
			ActorType:  "user",
			ActorID:    session.UserID.String(),
			Action:     "auth.session.revoked",
			TargetType: "session",
			TargetID:   session.ID.String(),
			Outcome:    "success",
			Detail:     map[string]any{"reason": reason},
		}); err != nil {
			return err
		}
		return s.publish(tx, events.KindSessionRevoked, events.AggregateSession, session.ID, &session.TenantID, events.SessionRevoked{
			SessionID: session.ID,
			UserID:    session.UserID,
			TenantID:  session.TenantID,
			Reason:    reason,
		})
	})
}

// dispatchBackchannelLogout notifies clients that support OIDC Back-Channel Logout.
func (s *Server) dispatchBackchannelLogout(ctx context.Context, session *store.Session) {
	clients, err := s.st.ClientsWithBackchannelLogout(ctx, session.TenantID)
	if err != nil {
		s.log.ErrorContext(ctx, "backchannel clients lookup", "error", err)
		return
	}
	for _, client := range clients {
		client := client
		go func() {
			sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			now := s.now().UTC()
			claims := LogoutClaims{
				Issuer:    s.issuer.IssuerURL(),
				Audience:  client.ClientID,
				IssuedAt:  now.Unix(),
				Expiry:    now.Add(2 * time.Minute).Unix(),
				JTI:       uuid.NewString(),
				Subject:   session.UserID.String(),
				SessionID: session.ID.String(),
				Events:    map[string]any{"http://schemas.openid.net/event/backchannel-logout": struct{}{}},
			}
			token, err := s.issuer.SignClaims(claims)
			if err != nil {
				s.log.ErrorContext(sendCtx, "sign logout token", "client", client.ClientID, "error", err)
				return
			}
			form := url.Values{"logout_token": {token}}
			req, err := http.NewRequestWithContext(sendCtx, http.MethodPost, client.BackchannelLogoutURI, strings.NewReader(form.Encode()))
			if err != nil {
				s.log.ErrorContext(sendCtx, "build logout request", "client", client.ClientID, "error", err)
				return
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				s.log.ErrorContext(sendCtx, "backchannel logout delivery", "client", client.ClientID, "error", err)
				return
			}
			defer response.Body.Close()
			if response.StatusCode >= 300 {
				s.log.WarnContext(sendCtx, "backchannel logout rejected", "client", client.ClientID, "status", response.StatusCode)
			}
		}()
	}
}
