package policy

import (
	"errors"
	"testing"
)

func TestEffectivePermissionUnion(t *testing.T) {
	left := NewPermissionSet("identity.user.read", "identity.user.disable")
	right := NewPermissionSet("identity.user.disable", "audit.read")
	union := left.Union(right)
	if len(union) != 3 {
		t.Fatalf("union size = %d, want 3", len(union))
	}
	if !union.Has("audit.read") || !union.Has("identity.user.read") {
		t.Fatalf("union lost permissions: %v", union.Sorted())
	}
}

func TestAuthorizeGrantRejectsEscalation(t *testing.T) {
	request := GrantRequest{
		Actor: NewPermissionSet("identity.user.read"),
		Role: RoleDescriptor{
			Key:         "tenant.admin",
			Permissions: NewPermissionSet("identity.user.read", "policy.e2ee.write"),
		},
	}
	if err := AuthorizeGrant(request); !errors.Is(err, ErrPermissionCeiling) {
		t.Fatalf("error = %v, want ErrPermissionCeiling", err)
	}
	request.Actor = request.Actor.Union(NewPermissionSet("policy.e2ee.write"))
	if err := AuthorizeGrant(request); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAuthorizeGrantRequiresPlatformAdminForPlatformRole(t *testing.T) {
	request := GrantRequest{
		Actor: NewPermissionSet("platform.tenant.manage"),
		Role: RoleDescriptor{
			Key:             "platform.admin",
			PlatformManaged: true,
			Permissions:     NewPermissionSet("platform.tenant.manage"),
		},
	}
	if err := AuthorizeGrant(request); !errors.Is(err, ErrPlatformRoleDelegation) {
		t.Fatalf("error = %v, want ErrPlatformRoleDelegation", err)
	}
	request.ActorIsPlatformAdmin = true
	if err := AuthorizeGrant(request); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}
