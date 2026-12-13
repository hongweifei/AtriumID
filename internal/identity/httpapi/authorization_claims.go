package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/oidc"
	"github.com/atrium-platform/atrium/internal/identity/store"
	"github.com/atrium-platform/atrium/internal/platform/config"
)

// AuthorizationScope is the custom scope that requests the authorisation view
// when ATRIUM_AUTHORIZATION_CLAIMS=scope. Clients must register it and the user
// must consent to it before the claims are attached.
const AuthorizationScope = "authorization"

// authorizationClaimsIncluded reports whether the token scopes qualify for the
// authorisation view. Empty or unknown modes fail safe to the historical always
// behaviour; config validation only permits always or scope.
func authorizationClaimsIncluded(mode string, scopes []string) bool {
	if mode == config.AuthorizationClaimsScope {
		return hasScope(scopes, AuthorizationScope)
	}
	return true
}

// authorizationClaimsIncluded applies the configured mode to the token scopes.
func (s *Server) authorizationClaimsIncluded(scopes []string) bool {
	return authorizationClaimsIncluded(s.authorizationClaimsMode(), scopes)
}

// authorizationClaimsMode returns the configured policy, defaulting to always
// for servers assembled without configuration (tests and discovery probes).
func (s *Server) authorizationClaimsMode() string {
	if s.cfg == nil {
		return config.AuthorizationClaimsAlways
	}
	return s.cfg.Token.AuthorizationClaims
}

// parseTenantClaim validates the access token tenant claim.
func parseTenantClaim(claim string) (uuid.UUID, bool) {
	tenantID, err := uuid.Parse(claim)
	return tenantID, err == nil
}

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
