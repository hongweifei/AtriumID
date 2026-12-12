package platform

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func TestWriteProblemUsesRequestLocale(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/test", nil)
	request = request.WithContext(i18n.WithLocalizer(request.Context(), i18n.NewLocalizer("en-US")))
	recorder := httptest.NewRecorder()
	WriteProblem(recorder, request, http.StatusBadRequest, "invalid_request", "表单无法解析")
	var problem Problem
	if err := json.NewDecoder(recorder.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if problem.Detail != "The form could not be parsed" {
		t.Fatalf("detail = %q", problem.Detail)
	}
}

func TestWriteProblemfFormatsAfterTranslation(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/test", nil)
	request = request.WithContext(i18n.WithLocalizer(request.Context(), i18n.NewLocalizer("en-US")))
	recorder := httptest.NewRecorder()
	WriteProblemf(recorder, request, http.StatusForbidden, "forbidden", "缺少权限 %s", "audit.read")
	var problem Problem
	if err := json.NewDecoder(recorder.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if problem.Detail != "Missing permission audit.read" {
		t.Fatalf("detail = %q", problem.Detail)
	}
}
