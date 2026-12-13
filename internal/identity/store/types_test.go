package store_test

import (
	"testing"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/store"
)

func TestRoleTenantDefined(t *testing.T) {
	tenantID := uuid.New()
	cases := []struct {
		name string
		role store.Role
		want bool
	}{
		{"tenant role", store.Role{TenantID: &tenantID}, true},
		{"platform catalogue role", store.Role{}, false},
		{"platform-managed tenant role", store.Role{TenantID: &tenantID, PlatformManaged: true}, false},
	}
	for _, tc := range cases {
		if got := tc.role.TenantDefined(); got != tc.want {
			t.Fatalf("%s: TenantDefined() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
