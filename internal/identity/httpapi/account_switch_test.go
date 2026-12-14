package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
)

func TestCrossTenantSSOEligible(t *testing.T) {
	sessionTenant, targetTenant := uuid.New(), uuid.New()
	cases := []struct {
		name           string
		sessionTenant  uuid.UUID
		clientTenant   uuid.UUID
		identityActive bool
		targetActive   bool
		fresh          bool
		mfaSatisfied   bool
		want           bool
	}{
		{"linked target", sessionTenant, targetTenant, true, true, true, true, true},
		{"same tenant handled elsewhere", sessionTenant, sessionTenant, true, true, true, true, false},
		{"suspended identity", sessionTenant, targetTenant, false, true, true, true, false},
		{"inactive target", sessionTenant, targetTenant, true, false, true, true, false},
		{"stale authentication", sessionTenant, targetTenant, true, true, false, true, false},
		{"target mfa unsatisfied", sessionTenant, targetTenant, true, true, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := crossTenantSSOEligible(tc.sessionTenant, tc.clientTenant, tc.identityActive, tc.targetActive, tc.fresh, tc.mfaSatisfied); got != tc.want {
				t.Fatalf("eligible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestConsolePermissionlessPaths(t *testing.T) {
	for _, path := range []string{"/console/accounts", "/console/accounts/switch", "/console/logout"} {
		if !consolePermissionlessPath(path) {
			t.Fatalf("%s should be permissionless", path)
		}
	}
	for _, path := range []string{"/console/", "/console/users", "/console/audit"} {
		if consolePermissionlessPath(path) {
			t.Fatalf("%s should require a console permission", path)
		}
	}
}

func TestConsoleSwitchRequiresCSRF(t *testing.T) {
	server := consoleTestServer(t)
	state := consoleMutationState()
	request := httptest.NewRequest(http.MethodPost, "/console/accounts/switch", nil)
	request = request.WithContext(context.WithValue(request.Context(), consoleContextKey{}, state))
	recorder := httptest.NewRecorder()
	server.consoleSwitchAccount(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}
