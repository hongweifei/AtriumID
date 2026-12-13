package httpapi

import (
	"net/http"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

// localePreferences resolves signed-in language preferences for the i18n middleware.
// Anonymous or stale sessions simply contribute no preference.
func (s *Server) localePreferences(r *http.Request) (string, string) {
	session, err := s.currentSession(r)
	if err != nil || session == nil {
		return "", ""
	}
	userLocale, tenantLocale, err := s.st.LocalePreferences(r.Context(), session.TenantID, session.UserID)
	if err != nil {
		return "", ""
	}
	return userLocale, tenantLocale
}

// setLocaleCookie stores an explicit language choice, or clears it when locale is empty.
func (s *Server) setLocaleCookie(w http.ResponseWriter, locale string) {
	cookie := &http.Cookie{
		Name:     i18n.CookieName,
		Value:    locale,
		Path:     "/",
		HttpOnly: true,
		Secure:   !s.cfg.InsecureHTTP,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int((365 * 24 * time.Hour).Seconds()),
	}
	if locale == "" {
		cookie.Value = ""
		cookie.MaxAge = -1
	}
	http.SetCookie(w, cookie)
}

// supportedLocales lists the languages a preference may take.
func (s *Server) supportedLocales() []i18n.Locale {
	return s.i18n.Bundle.Locales()
}

// localizerForTenant resolves a page locale when the tenant is only known inside the
// handler (unauthenticated sign-in pages). Explicit requests, the cookie and a signed-in
// account preference keep priority over the tenant default.
func (s *Server) localizerForTenant(r *http.Request, tenantLocale string) *i18n.Localizer {
	if explicit := r.URL.Query().Get("lang"); explicit != "" && s.i18n.Bundle.Supports(explicit) {
		return i18n.FromContext(r.Context())
	}
	if cookie, err := r.Cookie(i18n.CookieName); err == nil && s.i18n.Bundle.Supports(cookie.Value) {
		return i18n.FromContext(r.Context())
	}
	if userLocale, _ := s.localePreferences(r); userLocale != "" {
		return s.i18n.Bundle.Localizer(userLocale)
	}
	if tenantLocale != "" {
		return s.i18n.Bundle.Localizer(tenantLocale)
	}
	return i18n.FromContext(r.Context())
}
