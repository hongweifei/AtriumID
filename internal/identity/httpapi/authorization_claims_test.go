package httpapi

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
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

func TestAuthorizationClaimsIncluded(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		scopes []string
		want   bool
	}{
		{"default mode is always", "", nil, true},
		{"always ignores scopes", config.AuthorizationClaimsAlways, []string{"openid"}, true},
		{"scope mode without scopes", config.AuthorizationClaimsScope, nil, false},
		{"scope mode without authorization", config.AuthorizationClaimsScope, []string{"openid", "profile", "offline_access"}, false},
		{"scope mode with authorization", config.AuthorizationClaimsScope, []string{"openid", "authorization"}, true},
		{"refresh scopes retain authorization", config.AuthorizationClaimsScope, []string{"openid", "profile", "offline_access", "authorization"}, true},
	}
	for _, tc := range cases {
		if got := authorizationClaimsIncluded(tc.mode, tc.scopes); got != tc.want {
			t.Fatalf("%s: included = %v, want %v", tc.name, got, tc.want)
		}
	}
	server := &Server{cfg: &config.Config{Token: config.TokenConfig{AuthorizationClaims: config.AuthorizationClaimsScope}}}
	if server.authorizationClaimsIncluded([]string{"openid"}) {
		t.Fatal("scoped server included claims without authorization scope")
	}
	if !server.authorizationClaimsIncluded([]string{"openid", "authorization"}) {
		t.Fatal("scoped server omitted claims with authorization scope")
	}
	if !(&Server{}).authorizationClaimsIncluded(nil) {
		t.Fatal("unconfigured server must default to always")
	}
}

func TestParseTenantClaim(t *testing.T) {
	tenantID := uuid.New()
	if got, ok := parseTenantClaim(tenantID.String()); !ok || got != tenantID {
		t.Fatalf("valid claim = %v, %v", got, ok)
	}
	for _, claim := range []string{"", "tenant-1", uuid.NewString() + "x"} {
		if _, ok := parseTenantClaim(claim); ok {
			t.Fatalf("invalid claim %q accepted", claim)
		}
	}
}
