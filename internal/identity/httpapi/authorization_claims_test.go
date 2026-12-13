package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestAuthorizationClaimTenantIsolation(t *testing.T) {
	tenantID := uuid.New()
	otherTenant := uuid.New()
	groups := []store.Group{
		{TenantID: tenantID, Key: "ops"},
		{TenantID: otherTenant, Key: "foreign-ops"},
		{TenantID: tenantID, Key: "engineering"},
	}
	if got := groupKeysForTenant(groups, tenantID); len(got) != 2 || got[0] != "ops" || got[1] != "engineering" {
		t.Fatalf("groups = %v", got)
	}
	units := []store.OrgUnit{
		{TenantID: tenantID, Path: "/ops"},
		{TenantID: otherTenant, Path: "/foreign"},
		{TenantID: tenantID, Path: "/engineering"},
	}
	if got := orgUnitPathsForTenant(units, tenantID); len(got) != 2 || got[0] != "/ops" || got[1] != "/engineering" {
		t.Fatalf("org units = %v", got)
	}
	if got := groupKeysForTenant(nil, tenantID); len(got) != 0 {
		t.Fatalf("nil groups = %v", got)
	}
	if got := orgUnitPathsForTenant(nil, tenantID); len(got) != 0 {
		t.Fatalf("nil org units = %v", got)
	}
}
