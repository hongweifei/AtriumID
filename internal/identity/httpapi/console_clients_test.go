package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	consoleui "github.com/atrium-platform/atrium/internal/identity/console"
	"github.com/atrium-platform/atrium/internal/identity/policy"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/i18n"
)

func consoleTestServer(t *testing.T) *Server {
	t.Helper()
	bundle, err := i18n.New()
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	renderer, err := consoleui.New(bundle)
	if err != nil {
		t.Fatalf("console renderer: %v", err)
	}
	return &Server{console: renderer, cookieKey: []byte("0123456789abcdef0123456789abcdef"), log: slog.New(slog.DiscardHandler)}
}

func consoleMutationState() *consoleContext {
	return &consoleContext{
		Session: &store.Session{ID: uuid.New()},
		User:    &store.User{ID: uuid.New()},
		Tenant:  &store.Tenant{ID: uuid.New()},
	}
}

func TestConsoleClientMutationRequiresPermission(t *testing.T) {
	server := consoleTestServer(t)
	state := consoleMutationState()
	request := httptest.NewRequest(http.MethodPost, "/console/clients/app/rotate-secret", strings.NewReader(""))
	request = request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
	recorder := httptest.NewRecorder()
	if server.consoleMutation(recorder, request, state, "oidc.client.manage") {
		t.Fatal("mutation without permission accepted")
	}
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestConsoleClientMutationRequiresCSRF(t *testing.T) {
	server := consoleTestServer(t)
	state := consoleMutationState()
	state.Permissions = policy.NewPermissionSet("oidc.client.manage")
	request := httptest.NewRequest(http.MethodPost, "/console/clients/app/rotate-secret",
		strings.NewReader("csrf=forged&client_id=app"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request = request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
	recorder := httptest.NewRecorder()
	if server.consoleMutation(recorder, request, state, "oidc.client.manage") {
		t.Fatal("mutation with forged CSRF accepted")
	}
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestConsoleTemplatesRenderClients(t *testing.T) {
	bundle, err := i18n.New()
	if err != nil {
		t.Fatalf("i18n: %v", err)
	}
	if _, err := consoleui.New(bundle); err != nil {
		t.Fatalf("console templates did not parse: %v", err)
	}
}
