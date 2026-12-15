//go:build integration

package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestSelfServiceRoutesHandleAnonymousRequests covers the mounted router: the
// page answers with the account-center notice, while its API endpoints keep
// answering with the machine-readable problem.
func TestSelfServiceRoutesHandleAnonymousRequests(t *testing.T) {
	server, _, _ := credentialTestServer(t)
	handler := server.Handler()

	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/self-service/", nil))
	body := page.Body.String()
	if page.Code != http.StatusUnauthorized {
		t.Fatalf("self-service page status = %d: %s", page.Code, body)
	}
	if !strings.Contains(body, "<!doctype html>") || strings.Contains(body, "login_required") {
		t.Fatalf("self-service page is not a rendered notice: %s", body)
	}

	form := url.Values{"current_password": {"current"}, "new_password": {"replacement"}}
	request := httptest.NewRequest(http.MethodPost, "/self-service/password", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusUnauthorized || !strings.Contains(recorder.Body.String(), "login_required") {
		t.Fatalf("self-service API status = %d: %s", recorder.Code, recorder.Body.String())
	}
}
