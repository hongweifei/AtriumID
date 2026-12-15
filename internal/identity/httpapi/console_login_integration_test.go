//go:build integration

package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var consoleLoginCSRFPattern = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func consoleLoginCSRF(t *testing.T, body string) string {
	t.Helper()
	match := consoleLoginCSRFPattern.FindStringSubmatch(body)
	if match == nil {
		t.Fatalf("console login form has no csrf field: %s", body)
	}
	return match[1]
}

func consoleLoginCookieFrom(t *testing.T, recorder *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == consoleLoginCookie {
			return cookie
		}
	}
	t.Fatalf("response did not issue %s", consoleLoginCookie)
	return nil
}

// TestConsoleLoginRerenderKeepsFormUsable covers the failure page: it must hand
// the browser a form token that matches its own cookie, or the retry is rejected
// as an expired page.
func TestConsoleLoginRerenderKeepsFormUsable(t *testing.T) {
	server, _, _ := credentialTestServer(t)

	page := httptest.NewRecorder()
	server.consoleLoginPage(page, httptest.NewRequest(http.MethodGet, "/console/login", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("sign-in page status = %d", page.Code)
	}

	submit := func(csrf string, cookie *http.Cookie) *httptest.ResponseRecorder {
		form := url.Values{
			"csrf": {csrf}, "tenant_slug": {"no-such-tenant"},
			"username": {"nobody"}, "password": {"wrong"},
		}
		request := httptest.NewRequest(http.MethodPost, "/console/login", strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(cookie)
		recorder := httptest.NewRecorder()
		server.consoleLoginSubmit(recorder, request)
		return recorder
	}

	failed := submit(consoleLoginCSRF(t, page.Body.String()), consoleLoginCookieFrom(t, page))
	if failed.Code != http.StatusUnauthorized {
		t.Fatalf("failed sign-in status = %d: %s", failed.Code, failed.Body.String())
	}
	retry := submit(consoleLoginCSRF(t, failed.Body.String()), consoleLoginCookieFrom(t, failed))
	if retry.Code != http.StatusUnauthorized || strings.Contains(retry.Body.String(), "页面已过期") {
		t.Fatalf("retry after one failure was rejected: %d %s", retry.Code, retry.Body.String())
	}
}
