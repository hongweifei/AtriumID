//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/federation/matrixctl"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

func matrixIntegrationServer(t *testing.T, st *store.Store, manager matrixManager, now time.Time) (*Server, *store.User, *store.Session) {
	t.Helper()
	tenant := consolePlatformNewTenant(t, st, "matrix", now)
	admin := platformCreateUser(t, st, tenant.ID, "matrix-admin-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, admin.ID, "tenant.admin", now)
	server := consolePlatformServer(t, st)
	server.matrix = manager
	session := consolePlatformSession(t, st, admin, now)
	return server, admin, session
}

func TestConsoleMatrixRoutesApplyAndAudit(t *testing.T) {
	st := openClaimsStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	manager := &fakeMatrix{
		applyResult: matrixctl.ApplyResult{Changed: []string{"mas"}, Recreated: []string{"synapse"}, ConfigHash: "hash-1"},
		status:      matrixctl.Status{Configured: true, Running: true, Services: []matrixctl.ServiceStatus{{Name: "synapse", State: "running", Health: "healthy"}}},
	}
	server, _, session := matrixIntegrationServer(t, st, manager, now)

	recorder := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/settings?tab=matrix", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "synapse") ||
		!strings.Contains(recorder.Body.String(), `<a href="/console/settings?tab=matrix" aria-current="true">Matrix</a>`) {
		t.Fatalf("matrix settings tab = %d: %s", recorder.Code, recorder.Body.String())
	}

	// A POST without the session-bound CSRF token is rejected before apply.
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, "/console/matrix/apply", url.Values{}))
	if recorder.Code != http.StatusForbidden || manager.applyCalls != 0 {
		t.Fatalf("missing CSRF: status = %d calls = %d", recorder.Code, manager.applyCalls)
	}

	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, "/console/matrix/apply", consolePlatformForm(server, session, nil)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("apply = %d: %s", recorder.Code, recorder.Body.String())
	}
	if manager.applyCalls != 1 {
		t.Fatalf("apply calls = %d", manager.applyCalls)
	}
	successAudit, err := st.QueryAudit(context.Background(), store.AuditFilter{TenantID: &session.TenantID, ActionPrefix: "matrix.apply", Limit: 10})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	if len(successAudit) != 1 || successAudit[0].Outcome != "success" {
		t.Fatalf("success audit = %+v", successAudit)
	}
	manager.applyErr = &matrixctl.AdminError{StatusCode: 500, Message: "setup failed"}
	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, "/console/matrix/apply", consolePlatformForm(server, session, nil)))
	if recorder.Code != http.StatusBadGateway || !strings.Contains(recorder.Body.String(), "setup failed") {
		t.Fatalf("failed apply = %d: %s", recorder.Code, recorder.Body.String())
	}
	failedAudit, err := st.QueryAudit(context.Background(), store.AuditFilter{TenantID: &session.TenantID, ActionPrefix: "matrix.apply", Limit: 10})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	outcomes := map[string]int{}
	for _, entry := range failedAudit {
		outcomes[entry.Outcome]++
	}
	if len(failedAudit) != 2 || outcomes["success"] != 1 || outcomes["failure"] != 1 {
		t.Fatalf("audit outcomes = %+v", outcomes)
	}
}

func TestConsoleMatrixUnavailable(t *testing.T) {
	st := openClaimsStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	server, _, session := matrixIntegrationServer(t, st, nil, now)

	recorder := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/settings?tab=matrix", nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "Matrix control plane is disabled") ||
		!strings.Contains(recorder.Body.String(), `<a href="/console/settings?tab=matrix" aria-current="true">Matrix</a>`) {
		t.Fatalf("unavailable matrix settings tab = %d: %s", recorder.Code, recorder.Body.String())
	}

	recorder = consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, "/console/matrix/users", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable users page = %d", recorder.Code)
	}
}
