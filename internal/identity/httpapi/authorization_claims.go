package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

// groupKeysForTenant keeps only groups owned by the token's tenant.
func groupKeysForTenant(groups []store.Group, tenantID uuid.UUID) []string {
	keys := make([]string, 0, len(groups))
	for _, group := range groups {
		if group.TenantID == tenantID {
			keys = append(keys, group.Key)
		}
	}
	return keys
}

// orgUnitPathsForTenant keeps only organisational nodes owned by the token's tenant.
func orgUnitPathsForTenant(units []store.OrgUnit, tenantID uuid.UUID) []string {
	paths := make([]string, 0, len(units))
	for _, unit := range units {
		if unit.TenantID == tenantID {
			paths = append(paths, unit.Path)
		}
	}
	return paths
}

// authorizationClaims resolves the downstream authorisation view for a verified
// subject. Every lookup is keyed by the token's user identifier and tenant
// identifier; no client-supplied claim or request field participates. Group and
// organisational rows are additionally checked against the tenant so that a
// corrupted cross-tenant membership cannot leak into the claim set.
func (s *Server) authorizationClaims(ctx context.Context, tenantID, userID uuid.UUID) (oidc.AuthorizationClaims, error) {
	roles, err := s.st.EffectiveRoleKeys(ctx, tenantID, userID)
	if err != nil {
		return oidc.AuthorizationClaims{}, err
	}
	groups, err := s.st.GroupsForUser(ctx, userID)
	if err != nil {
		return oidc.AuthorizationClaims{}, err
	}
	units, err := s.st.OrgUnitsForUser(ctx, userID)
	if err != nil {
		return oidc.AuthorizationClaims{}, err
	}
	permissions, err := s.st.EffectivePermissions(ctx, tenantID, userID)
	if err != nil {
		return oidc.AuthorizationClaims{}, err
	}
	return oidc.NewAuthorizationClaims(
		roles,
		groupKeysForTenant(groups, tenantID),
		orgUnitPathsForTenant(units, tenantID),
		permissions.Sorted(),
	), nil
}
