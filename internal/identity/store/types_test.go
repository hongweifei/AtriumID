package store_test

import (
	"encoding/json"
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

func TestTenantStatsJSONContract(t *testing.T) {
	cases := []struct {
		name  string
		stats store.TenantStats
		want  map[string]int
	}{
		{
			name: "zero stats keep every field",
			want: map[string]int{
				"users": 0, "active_users": 0, "locked_users": 0, "disabled_users": 0,
				"mfa_covered_users": 0, "active_sessions": 0, "org_units": 0,
				"groups": 0, "clients": 0, "spaces": 0,
			},
		},
		{
			name: "boundary stats map to their own fields",
			stats: store.TenantStats{
				Users: 1, ActiveUsers: 2, LockedUsers: 3, DisabledUsers: 4,
				MFACoveredUsers: 5, ActiveSessions: 6, OrgUnits: 7, Groups: 8,
				Clients: 9, Spaces: 10,
			},
			want: map[string]int{
				"users": 1, "active_users": 2, "locked_users": 3, "disabled_users": 4,
				"mfa_covered_users": 5, "active_sessions": 6, "org_units": 7,
				"groups": 8, "clients": 9, "spaces": 10,
			},
		},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.stats)
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.name, err)
		}
		var got map[string]int
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("%s: unmarshal %s: %v", tc.name, raw, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s: fields = %v, want %v", tc.name, got, tc.want)
		}
		for key, want := range tc.want {
			if got[key] != want {
				t.Fatalf("%s: %s = %d, want %d", tc.name, key, got[key], want)
			}
		}
	}
}
