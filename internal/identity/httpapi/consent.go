package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	if request.UserID == nil {
		return false, nil
	}
	granted, err := s.st.ConsentScopes(ctx, *request.UserID, request.ClientID)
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

// renderConsentNotice answers a consent link that cannot continue. The consent page
// is opened by a browser, so its failures read as account-center notices rather than
// problem documents.
func (s *Server) renderConsentNotice(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	s.renderAccountPage(w, r, status, "message", accountPageData{Title: title, Message: message})
}

func (s *Server) loadConsentRequest(w http.ResponseWriter, r *http.Request) *store.AuthRequest {
	requestID, err := uuid.Parse(strings.TrimSpace(r.FormValue("rid")))
	if err != nil {
		s.renderConsentNotice(w, r, http.StatusBadRequest, "授权请求无效", "链接缺少有效的授权请求标识，请重新从应用发起登录。")
		return nil
	}
	request, err := s.st.AuthRequestByID(r.Context(), requestID)
	if err != nil {
		if err == store.ErrNotFound {
			s.renderConsentNotice(w, r, http.StatusNotFound, "授权请求不存在", "授权请求不存在或已过期，请重新从应用发起登录。")
			return nil
		}
		platform.InternalError(w, r, s.log, err)
		return nil
	}
	// A request that already issued a code is spent even before the client redeems it;
	// re-submitting its consent form must not mint a second response.
	if request.ConsumedAt != nil || request.CodeIssuedAt != nil || request.UserID == nil || request.SessionID == nil {
		s.renderConsentNotice(w, r, http.StatusConflict, "授权请求已完成", "该授权请求已经处理，请返回应用继续。")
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
	s.console.RenderWithFormAction(w, http.StatusOK, "consent", consentData{
		Locale: localizer.Locale(), ClientName: client.Name,
		RequestID: request.ID,
		CSRF:      s.consentToken(request.ID),
		Scopes:    request.Scopes,
	}, clientFormActionSource(request.RedirectURI))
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
		s.renderConsentNotice(w, r, http.StatusForbidden, "请求已过期", "页面校验失败，请重新从应用发起登录。")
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
		// A parallel submission may have issued this request's code between the form
		// load and now; the second answer cannot mint another code.
		if errors.Is(err, store.ErrNotFound) {
			s.renderConsentNotice(w, r, http.StatusConflict, "授权请求已完成", "该授权请求已经处理，请返回应用继续。")
			return
		}
		platform.InternalError(w, r, s.log, err)
	}
}
