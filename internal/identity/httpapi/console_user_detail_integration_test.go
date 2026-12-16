//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

// TestConsoleUserAggregatePage covers the aggregated user detail page: it shows the
// linked platform identity and the account's own audit trail, keeps the primary
// organisation unit through a membership edit, and withdraws role bindings.
func TestConsoleUserAggregatePage(t *testing.T) {
	st := openClaimsStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	tenant := &store.Tenant{
		ID: uuid.New(), Slug: "aggregate-" + uuid.NewString()[:8], Name: "Aggregate tenant",
		Status: "active", CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTenant(ctx, tenant); err != nil {
		t.Fatalf("tenant: %v", err)
	}
	operator := platformCreateUser(t, st, tenant.ID, "aggregate-operator-"+uuid.NewString()[:8]+"@example.test", now)
	target := platformCreateUser(t, st, tenant.ID, "aggregate-target-"+uuid.NewString()[:8]+"@example.test", now)
	platformBindRole(t, st, tenant.ID, operator.ID, "tenant.admin", now)

	unitID := uuid.New()
	if err := st.CreateOrgUnit(ctx, &store.OrgUnit{
		ID: unitID, TenantID: tenant.ID, Key: "unit-" + uuid.NewString()[:8], Name: "研发部",
		Path: "/研发部", CreatedAt: now,
	}); err != nil {
		t.Fatalf("org unit: %v", err)
	}
	server := consolePlatformServer(t, st)
	session := consolePlatformSession(t, st, operator, now)
	detailPath := "/console/users/" + target.ID.String()

	memberships := consolePlatformForm(server, session, nil)
	memberships.Set("units", unitID.String())
	memberships.Set("primary", unitID.String())
	saved := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, detailPath+"/memberships", memberships))
	if saved.Code != http.StatusFound {
		t.Fatalf("membership update status = %d: %s", saved.Code, saved.Body.String())
	}
	primary, err := st.PrimaryOrgUnitForUser(ctx, target.ID)
	if err != nil || primary == nil || *primary != unitID {
		t.Fatalf("primary org unit = %v, %v", primary, err)
	}
	page := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, detailPath, nil))
	if page.Code != http.StatusOK {
		t.Fatalf("detail status = %d: %s", page.Code, page.Body.String())
	}
	body := page.Body.String()
	if !strings.Contains(body, `value="`+unitID.String()+`" selected`) {
		t.Fatalf("primary org unit is not preselected: %s", consolePlatformFragment(body, "主组织单元"))
	}

	assigned := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost, detailPath+"/roles", consolePlatformForm(server, session, map[string]string{
		"role_key": "member", "scope_kind": "tenant", "scope_id": "",
	})))
	if assigned.Code != http.StatusFound {
		t.Fatalf("role assignment status = %d: %s", assigned.Code, assigned.Body.String())
	}
	bindings, err := st.BindingsForUser(ctx, tenant.ID, target.ID)
	if err != nil || len(bindings) != 1 || bindings[0].RoleKey != "member" {
		t.Fatalf("bindings after assignment = %+v, %v", bindings, err)
	}
	removed := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodPost,
		detailPath+"/roles/"+bindings[0].ID.String()+"/delete", consolePlatformForm(server, session, nil)))
	if removed.Code != http.StatusFound {
		t.Fatalf("role revoke status = %d: %s", removed.Code, removed.Body.String())
	}
	if remaining, err := st.BindingsForUser(ctx, tenant.ID, target.ID); err != nil || len(remaining) != 0 {
		t.Fatalf("bindings after revoke = %+v, %v", remaining, err)
	}
	entries, err := st.QueryAudit(ctx, store.AuditFilter{TenantID: &tenant.ID, TargetID: target.ID.String(), Limit: 10})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	var revokeSeen bool
	obsAction := "Role revoked"
	for _, entry := range entries {
		if entry.Action == "identity.role.revoked" {
			revokeSeen = true
		}
	}
	if !revokeSeen {
		t.Fatalf("revocation is absent from the account audit trail: %+v", entries)
	}
	reloaded := consolePlatformServe(server, consolePlatformRequest(server, session, http.MethodGet, detailPath, nil))
	if !strings.Contains(reloaded.Body.String(), "Recent activity") || !strings.Contains(reloaded.Body.String(), obsAction) {
		t.Fatalf("account page does not aggregate its audit trail: %s", consolePlatformFragment(reloaded.Body.String(), "Recent activity"))
	}
}

// consolePlatformFragment returns the padding-free text around a marker so failures
// show the section that broke instead of the whole page.
func consolePlatformFragment(body, marker string) string {
	index := strings.Index(body, marker)
	if index < 0 {
		return "(marker missing)"
	}
	end := index + 400
	if end > len(body) {
		end = len(body)
	}
	return body[index:end]
}
