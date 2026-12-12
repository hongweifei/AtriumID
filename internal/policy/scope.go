package policy

import (
	"strings"

	"github.com/google/uuid"
)

// Scope kinds of a role binding or a permission check.
const (
	ScopeTenant  = "tenant"
	ScopeOrgUnit = "org_unit"
	ScopeSpace   = "space"
)

// Grant is one permission obtained through a role binding, with the scope it is confined to.
type Grant struct {
	Permission string
	ScopeKind  string
	ScopeID    *uuid.UUID
	ScopePath  string
}

// Target is the scope a permission question is asked about.
type Target struct {
	Kind string
	ID   *uuid.UUID
	Path string
}

// Resolve returns the permissions granted within the target scope.
//
// A tenant scope reaches every object in the tenant, an organisation unit reaches that unit
// and its descendants, and a space reaches only that space.
func Resolve(grants []Grant, target Target) PermissionSet {
	set := PermissionSet{}
	for _, grant := range grants {
		if grantApplies(grant, target) {
			set[grant.Permission] = struct{}{}
		}
	}
	return set
}

func grantApplies(grant Grant, target Target) bool {
	switch grant.ScopeKind {
	case ScopeTenant:
		return true
	case ScopeOrgUnit:
		if target.Kind != ScopeOrgUnit {
			return false
		}
		return pathContains(grant.ScopePath, target.Path)
	case ScopeSpace:
		if target.Kind != ScopeSpace || target.ID == nil {
			return false
		}
		return grant.ScopeID != nil && *grant.ScopeID == *target.ID
	default:
		return false
	}
}

// pathContains reports whether descendant equals ancestor or sits below it.
func pathContains(ancestor, descendant string) bool {
	if ancestor == "" {
		return false
	}
	if ancestor == descendant {
		return true
	}
	return strings.HasPrefix(descendant, strings.TrimSuffix(ancestor, "/")+"/")
}
