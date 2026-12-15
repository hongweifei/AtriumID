package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/id"
)

const (
	sessionCookieName = "atrium_session"
	loginCookieName   = "atrium_login"
	deviceCookieName  = "atrium_device"
)

func (s *Server) requestScheme() string {
	if s.cfg.InsecureHTTP {
		return "http"
	}
	return "https"
}

// currentSession resolves the session cookie. A missing or forged cookie yields nil without error.
func (s *Server) currentSession(r *http.Request) (*store.Session, error) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil {
		return nil, nil
	}
	raw, ok := s.verifySignedValue(cookie.Value)
	if !ok {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, nil
	}
	session, err := s.st.SessionByID(r.Context(), id)
	if err != nil {
		if err == store.ErrNotFound {
			return nil, nil
		}
		return nil, err
	}
	if !s.sessionLive(session) {
		return nil, nil
	}
	return session, nil
}

func (s *Server) sessionLive(session *store.Session) bool {
	now := s.now().UTC()
	return session.RevokedAt == nil && now.Before(session.IdleExpiresAt) && now.Before(session.AbsoluteExpiresAt)
}

func (s *Server) setSessionCookie(w http.ResponseWriter, session *store.Session, ttl time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    s.signedValue(session.ID.String()),
		Path:     "/",
		HttpOnly: true,
		Secure:   !s.cfg.InsecureHTTP,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(ttl.Seconds()),
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   !s.cfg.InsecureHTTP,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// deviceID returns the stable device marker, provisioning it on first contact.
func (s *Server) deviceID(w http.ResponseWriter, r *http.Request) string {
	if cookie, err := r.Cookie(deviceCookieName); err == nil {
		if value, ok := s.verifySignedValue(cookie.Value); ok && value != "" {
			return value
		}
	}
	id := uuid.NewString()
	http.SetCookie(w, &http.Cookie{
		Name:     deviceCookieName,
		Value:    s.signedValue(id),
		Path:     "/",
		HttpOnly: true,
		Secure:   !s.cfg.InsecureHTTP,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int((365 * 24 * time.Hour).Seconds()),
	})
	return id
}

// newSession persists an authenticated session.
func (s *Server) newSession(ctx context.Context, tx *store.Store, user *store.User, clientID string, amr []string, acr string, r *http.Request) (*store.Session, error) {
	return s.newSessionAt(ctx, tx, user, clientID, amr, acr, s.now().UTC(), r)
}

// newSessionAt persists a session while preserving the authentication instant. Cross-tenant
// switching reuses an existing authentication, so max_age and auth_time keep their meaning.
func (s *Server) newSessionAt(ctx context.Context, tx *store.Store, user *store.User, clientID string, amr []string, acr string, authTime time.Time, r *http.Request) (*store.Session, error) {
	now := s.now().UTC()
	absolute := now.Add(s.cfg.Session.AbsoluteTTL)
	session := &store.Session{
		ID:                id.New(),
		TenantID:          user.TenantID,
		UserID:            user.ID,
		ClientID:          clientID,
		AuthTime:          authTime,
		AMR:               amr,
		ACR:               acr,
		SourceIP:          s.clientIP(r),
		UserAgent:         r.UserAgent(),
		CreatedAt:         now,
		LastSeenAt:        now,
		IdleExpiresAt:     now.Add(s.cfg.Session.IdleTTL),
		AbsoluteExpiresAt: absolute,
	}
	if err := tx.CreateSession(ctx, session); err != nil {
		return nil, err
	}
	return session, nil
}

// requireSession resolves the session cookie or rejects the request.
func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) (*store.Session, bool) {
	session, err := s.currentSession(r)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	if session == nil {
		platform.WriteProblem(w, r, http.StatusUnauthorized, "login_required", "需要先登录")
		return nil, false
	}
	return s.resolveSession(w, r, session)
}

// resolveSession enforces the account and platform-identity state on a session
// the caller already resolved, then records that it was used. It answers with a
// problem response only for states an HTML page must not paper over.
func (s *Server) resolveSession(w http.ResponseWriter, r *http.Request, session *store.Session) (*store.Session, bool) {
	if !s.requirePlatformIdentityActive(w, r, session.TenantID, session.UserID) {
		return nil, false
	}
	if err := s.st.TouchSession(r.Context(), session.ID, s.now().UTC(), s.now().UTC().Add(s.cfg.Session.IdleTTL)); err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil, false
	}
	return session, true
}

// sessionOnly guards the self-service routes.
func (s *Server) sessionOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.requireSession(w, r); !ok {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authorizeError redirects an authorisation error back to the client when possible.
func (s *Server) authorizeError(w http.ResponseWriter, r *http.Request, redirectURI, state, code, description string) {
	if redirectURI != "" {
		values := url.Values{"error": {code}, "error_description": {description}}
		if state != "" {
			values.Set("state", state)
		}
		target := redirectURI
		if _, err := url.Parse(target); err == nil {
			separator := "?"
			if containsQuery(target) {
				separator = "&"
			}
			http.Redirect(w, r, target+separator+values.Encode(), http.StatusFound)
			return
		}
	}
	platform.WriteProblem(w, r, http.StatusBadRequest, code, description)
}

func containsQuery(target string) bool {
	for _, ch := range target {
		if ch == '?' {
			return true
		}
	}
	return false
}

func (s *Server) redirectAllowed(client *store.Client, candidate string) bool {
	if candidate == "" {
		return false
	}
	for _, allowed := range client.RedirectURIs {
		if allowed == candidate {
			return true
		}
	}
	return false
}

func (s *Server) postLogoutRedirectAllowed(client *store.Client, candidate string) bool {
	for _, allowed := range client.PostLogoutRedirectURIs {
		if allowed == candidate {
			return true
		}
	}
	return false
}

func (s *Server) scopeAllowed(client *store.Client, scopes []string) error {
	for _, scope := range scopes {
		allowed := false
		for _, candidate := range client.Scopes {
			if candidate == scope {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("scope %q is not registered for this client", scope)
		}
	}
	return nil
}

func (s *Server) hasGrantType(client *store.Client, grant string) bool {
	for _, candidate := range client.GrantTypes {
		if candidate == grant {
			return true
		}
	}
	return false
}
