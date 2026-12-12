package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

func TestCORSAllowsConfiguredOrigin(t *testing.T) {
	server := &Server{cfg: &config.Config{CORSOrigins: []string{"https://app.example.com"}}}
	handler := server.cors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodOptions, "/token", nil)
	request.Header.Set("Origin", "https://app.example.com")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d", response.Code)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("allow origin = %q", got)
	}

	request = httptest.NewRequest(http.MethodPost, "/token", nil)
	request.Header.Set("Origin", "https://evil.example.com")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("unconfigured origin was allowed")
	}
}
