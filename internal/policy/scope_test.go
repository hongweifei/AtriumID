package policy

import (
	"testing"

	"github.com/google/uuid"
)

func TestResolveScopedPermissions(t *testing.T) {
	unitA := uuid.New()
	unitB := uuid.New()
	spaceID := uuid.New()
	grants := []Grant{
		{Permission: "identity.user.read", ScopeKind: ScopeTenant},
		{Permission: "identity.user.role.assign", ScopeKind: ScopeOrgUnit, ScopeID: &unitA, ScopePath: "/eng/platform"},
		{Permission: "audit.read", ScopeKind: ScopeSpace, ScopeID: &spaceID},
	}

	tenantSet := Resolve(grants, Target{Kind: ScopeTenant})
	if !tenantSet.Has("identity.user.read") {
		t.Fatal("tenant permission missing")
	}
	if tenantSet.Has("identity.user.role.assign") || tenantSet.Has("audit.read") {
		t.Fatal("tenant scope inherited a narrower grant")
	}

	root := Resolve(grants, Target{Kind: ScopeOrgUnit, ID: &unitA, Path: "/eng"})
	if root.Has("identity.user.role.assign") {
		t.Fatal("ancestor unit inherited a descendant grant")
	}

	own := Resolve(grants, Target{Kind: ScopeOrgUnit, ID: &unitA, Path: "/eng/platform"})
	if !own.Has("identity.user.role.assign") || !own.Has("identity.user.read") {
		t.Fatalf("own unit permissions = %v", own.Sorted())
	}

	child := Resolve(grants, Target{Kind: ScopeOrgUnit, ID: &unitA, Path: "/eng/platform/runtime"})
	if !child.Has("identity.user.role.assign") {
		t.Fatal("descendant unit did not inherit the grant")
	}

	sibling := Resolve(grants, Target{Kind: ScopeOrgUnit, ID: &unitB, Path: "/eng/platform2"})
	if sibling.Has("identity.user.role.assign") {
		t.Fatal("sibling unit inherited the grant")
	}

	spaceSet := Resolve(grants, Target{Kind: ScopeSpace, ID: &spaceID})
	if !spaceSet.Has("audit.read") || !spaceSet.Has("identity.user.read") {
		t.Fatalf("space permissions = %v", spaceSet.Sorted())
	}
	otherSpace := Resolve(grants, Target{Kind: ScopeSpace, ID: ptr(uuid.New())})
	if otherSpace.Has("audit.read") {
		t.Fatal("space grant leaked to another space")
	}
}

func TestPathContainsBoundary(t *testing.T) {
	cases := []struct {
		ancestor, descendant string
		want                 bool
	}{
		{"/eng", "/eng", true},
		{"/eng", "/eng/platform", true},
		{"/eng/", "/eng/platform", true},
		{"/eng", "/engineering", false},
		{"/eng/platform", "/eng", false},
		{"", "/eng", false},
	}
	for _, testCase := range cases {
		if got := pathContains(testCase.ancestor, testCase.descendant); got != testCase.want {
			t.Fatalf("pathContains(%q, %q) = %v, want %v", testCase.ancestor, testCase.descendant, got, testCase.want)
		}
	}
}

func ptr(id uuid.UUID) *uuid.UUID { return &id }
