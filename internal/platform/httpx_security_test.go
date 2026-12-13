package platform

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	for _, secure := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		SecurityHeaders(secure)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})).ServeHTTP(recorder, request)
		headers := recorder.Header()
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "no-referrer",
		} {
			if headers.Get(name) != want {
				t.Fatalf("%s = %q, want %q", name, headers.Get(name), want)
			}
		}
		if headers.Get("Permissions-Policy") == "" {
			t.Fatal("Permissions-Policy missing")
		}
		if got := headers.Get("Strict-Transport-Security"); (got != "") != secure {
			t.Fatalf("https=%v Strict-Transport-Security = %q", secure, got)
		}
	}
}
