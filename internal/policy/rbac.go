package policy

import (
	"errors"
	"fmt"
	"sort"
)

// PermissionSet is the effective permission union of every role bound to a subject.
type PermissionSet map[string]struct{}

// ErrPermissionCeiling reports a delegation that exceeds the actor's own permissions.
var ErrPermissionCeiling = errors.New("policy: delegation exceeds the actor permission ceiling")

// ErrPlatformRoleDelegation reports a tenant administrator binding a platform-managed role.
var ErrPlatformRoleDelegation = errors.New("policy: platform role requires platform.role.bind")

// NewPermissionSet builds a set from permission keys.
func NewPermissionSet(keys ...string) PermissionSet {
	set := make(PermissionSet, len(keys))
	for _, key := range keys {
		set[key] = struct{}{}
	}
	return set
}

// Has reports membership.
func (p PermissionSet) Has(key string) bool {
	_, ok := p[key]
	return ok
}

// Union returns a new set containing both operands.
func (p PermissionSet) Union(other PermissionSet) PermissionSet {
	out := make(PermissionSet, len(p)+len(other))
	for key := range p {
		out[key] = struct{}{}
	}
	for key := range other {
		out[key] = struct{}{}
	}
	return out
}

// SubsetOf reports whether every element of p is present in other.
func (p PermissionSet) SubsetOf(other PermissionSet) bool {
	return len(p.Missing(other)) == 0
}

// Missing returns the sorted elements of p absent from other.
func (p PermissionSet) Missing(other PermissionSet) []string {
	var missing []string
	for key := range p {
		if !other.Has(key) {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}

// Sorted returns the permission keys in lexical order.
func (p PermissionSet) Sorted() []string {
	out := make([]string, 0, len(p))
	for key := range p {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

// RoleDescriptor describes the role being delegated.
type RoleDescriptor struct {
	Key             string
	PlatformManaged bool
	Permissions     PermissionSet
}

// GrantRequest carries every input needed to authorise a role delegation.
type GrantRequest struct {
	Actor                PermissionSet
	ActorIsPlatformAdmin bool
	Role                 RoleDescriptor
}

// AuthorizeGrant requires that a tenant administrator may only delegate
// permissions they already hold, and only a platform administrator may bind
// platform-managed roles.
func AuthorizeGrant(req GrantRequest) error {
	if req.Role.PlatformManaged && !req.ActorIsPlatformAdmin {
		return fmt.Errorf("%w: %q", ErrPlatformRoleDelegation, req.Role.Key)
	}
	if missing := req.Role.Permissions.Missing(req.Actor); len(missing) > 0 {
		return fmt.Errorf("%w: %q missing %v", ErrPermissionCeiling, req.Role.Key, missing)
	}
	return nil
}
