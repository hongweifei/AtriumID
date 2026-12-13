package policy

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateRoleKey(t *testing.T) {
	for _, key := range []string{"member", "billing.viewer", "a_b.c9", "space.moderator", "x"} {
		if err := ValidateRoleKey(key); err != nil {
			t.Fatalf("ValidateRoleKey(%q) = %v", key, err)
		}
	}
	for _, key := range []string{"", "Member", "1role", ".role", "role.", "a..b", "a b", "a-b", "角色", strings.Repeat("a", MaxRoleKeyLength+1)} {
		if err := ValidateRoleKey(key); !errors.Is(err, ErrInvalidRoleKey) {
			t.Fatalf("ValidateRoleKey(%q) = %v, want ErrInvalidRoleKey", key, err)
		}
	}
}

func TestValidateRoleNameAndDescription(t *testing.T) {
	if err := ValidateRoleName(" 账单查看 "); err != nil {
		t.Fatalf("valid name rejected: %v", err)
	}
	if err := ValidateRoleName("   "); err == nil {
		t.Fatal("blank name accepted")
	}
	if err := ValidateRoleName(strings.Repeat("名", MaxRoleNameLength+1)); err == nil {
		t.Fatal("overlong name accepted")
	}
	if err := ValidateRoleDescription(strings.Repeat("d", MaxRoleDescriptionLength)); err != nil {
		t.Fatalf("boundary description rejected: %v", err)
	}
	if err := ValidateRoleDescription(strings.Repeat("d", MaxRoleDescriptionLength+1)); err == nil {
		t.Fatal("overlong description accepted")
	}
}

func TestNormalizePermissionKeys(t *testing.T) {
	got := NormalizePermissionKeys([]string{" identity.user.read", "audit.read", "", "audit.read", "identity.user.read "})
	want := []string{"audit.read", "identity.user.read"}
	if len(got) != len(want) {
		t.Fatalf("normalized = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("normalized = %v, want %v", got, want)
		}
	}
	if got := NormalizePermissionKeys(nil); len(got) != 0 {
		t.Fatalf("nil normalized to %v", got)
	}
}

func TestRoleDefinitionPermissionCeiling(t *testing.T) {
	actor := NewPermissionSet("identity.role.manage", "identity.user.read")
	role := RoleDescriptor{
		Key:         "tenant.support",
		Permissions: NewPermissionSet("identity.role.manage", "identity.user.read", "identity.user.disable"),
	}
	err := AuthorizeGrant(GrantRequest{Actor: actor, Role: role})
	if !errors.Is(err, ErrPermissionCeiling) {
		t.Fatalf("error = %v, want ErrPermissionCeiling", err)
	}
	if missing := role.Permissions.Missing(actor); len(missing) != 1 || missing[0] != "identity.user.disable" {
		t.Fatalf("missing = %v", missing)
	}
	role.Permissions = actor
	if err := AuthorizeGrant(GrantRequest{Actor: actor, Role: role}); err != nil {
		t.Fatalf("ceiling rejected an equal set: %v", err)
	}
	role.Permissions = NewPermissionSet()
	if err := AuthorizeGrant(GrantRequest{Actor: actor, Role: role}); err != nil {
		t.Fatalf("ceiling rejected an empty set: %v", err)
	}
}
