package httpapi

import (
	"testing"

	"github.com/atrium-platform/atrium/internal/identity/policy"
)

func TestConsoleRolePermissionSelectionEnforcesCeiling(t *testing.T) {
	grantable := policy.NewPermissionSet("identity.role.manage", "identity.user.read")
	selected, ok := consoleRolePermissions([]string{" identity.user.read ", "identity.role.manage"}, grantable)
	if !ok || len(selected) != 2 {
		t.Fatalf("selection = %v, %v", selected.Sorted(), ok)
	}
	if _, ok := consoleRolePermissions([]string{"identity.user.disable"}, grantable); ok {
		t.Fatal("selection accepted a permission outside the ceiling")
	}
	if selected, ok := consoleRolePermissions([]string{""}, grantable); !ok || len(selected) != 0 {
		t.Fatalf("empty selection = %v, %v", selected.Sorted(), ok)
	}
}
