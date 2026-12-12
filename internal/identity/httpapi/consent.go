package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

type consentData struct {
	Locale     string
	ClientName string
	RequestID  uuid.UUID
	CSRF       string
	Scopes     []string
}

func (d consentData) LocaleCode() string { return d.Locale }

func (s *Server) consentToken(requestID uuid.UUID) string {
	mac := hmac.New(sha256.New, s.cookieKey)
	mac.Write([]byte("consent:" + requestID.String()))
	return hex.EncodeToString(mac.Sum(nil))
}

// consentGranted reports whether every requested scope was approved.
func (s *Server) consentGranted(ctx context.Context, request *store.AuthRequest) (bool, error) {
	granted, err := s.st.ConsentScopes(ctx, request.TenantID, request.ClientID)
	if err == store.ErrNotFound {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return containsAll(granted, request.Scopes), nil
}

func containsAll(granted, requested []string) bool {
	set := make(map[string]struct{}, len(granted))
	for _, scope := range granted {
		set[scope] = struct{}{}
	}
	for _, scope := range requested {
		if _, ok := set[scope]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) authorizeAfterAuthentication(w http.ResponseWriter, r *http.Request, request *store.AuthRequest) error {
	granted, err := s.consentGranted(r.Context(), request)
	if err != nil {
		return err
	}
	if !granted {
		if request.Prompt == "none" {
			s.authorizeError(w, r, request.RedirectURI, request.State, "consent_required", "需要用户授权")
			return nil
		}
		http.Redirect(w, r, "/consent?rid="+url.QueryEscape(request.ID.String()), http.StatusFound)
		return nil
	}
	return s.issueAuthorization(w, r, request)
}

func (s *Server) loadConsentRequest(w http.ResponseWriter, r *http.Request) *store.AuthRequest {
	requestID, err := uuid.Parse(strings.TrimSpace(r.FormValue("rid")))
	if err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "授权请求标识无效")
		return nil
	}
	request, err := s.st.AuthRequestByID(r.Context(), requestID)
	if err != nil {
		if err == store.ErrNotFound {
			platform.WriteProblem(w, r, http.StatusNotFound, "invalid_request", "授权请求不存在或已过期")
			return nil
		}
		platform.InternalError(w, r, s.log, err)
		return nil
	}
	if request.ConsumedAt != nil || request.UserID == nil || request.SessionID == nil {
		platform.WriteProblem(w, r, http.StatusConflict, "invalid_request", "授权请求已完成或不可用")
		return nil
	}
	session, err := s.currentSession(r)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return nil
	}
	if session == nil || session.ID != *request.SessionID || session.UserID != *request.UserID {
		http.Redirect(w, r, "/login?rid="+url.QueryEscape(requestID.String()), http.StatusFound)
		return nil
	}
	return request
}

func (s *Server) consentPage(w http.ResponseWriter, r *http.Request) {
	request := s.loadConsentRequest(w, r)
	if request == nil {
		return
	}
	client, err := s.st.ClientByClientID(r.Context(), request.ClientID)
	if err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	localizer := i18n.FromContext(r.Context())
	s.console.Render(w, http.StatusOK, "consent", consentData{
		Locale: localizer.Locale(), ClientName: client.Name,
		RequestID: request.ID,
		CSRF:      s.consentToken(request.ID),
		Scopes:    request.Scopes,
	})
}

func (s *Server) consentSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		platform.WriteProblem(w, r, http.StatusBadRequest, "invalid_request", "表单无法解析")
		return
	}
	request := s.loadConsentRequest(w, r)
	if request == nil {
		return
	}
	if !hmac.Equal([]byte(r.PostFormValue("csrf")), []byte(s.consentToken(request.ID))) {
		platform.WriteProblem(w, r, http.StatusForbidden, "invalid_request", "授权确认已过期，请重新登录")
		return
	}
	if r.PostFormValue("decision") == "deny" {
		s.authorizeError(w, r, request.RedirectURI, request.State, "access_denied", "用户拒绝了授权请求")
		return
	}
	if err := s.st.GrantConsent(r.Context(), request.TenantID, *request.UserID, request.ClientID, request.Scopes, s.now().UTC()); err != nil {
		platform.InternalError(w, r, s.log, err)
		return
	}
	if err := s.issueAuthorization(w, r, request); err != nil {
		platform.InternalError(w, r, s.log, err)
	}
}
