package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// TenantStats summarises the directory of one tenant for the console dashboard.
type TenantStats struct {
	Users       int `json:"users"`
	ActiveUsers int `json:"active_users"`
	OrgUnits    int `json:"org_units"`
	Groups      int `json:"groups"`
	Clients     int `json:"clients"`
	Spaces      int `json:"spaces"`
}

// TenantStats runs the dashboard counts in one query.
func (s *Store) TenantStats(ctx context.Context, tenantID uuid.UUID) (TenantStats, error) {
	var stats TenantStats
	err := s.q().QueryRow(ctx,
		`SELECT
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1),
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1 AND status = 'active'),
		   (SELECT count(*) FROM org_unit WHERE tenant_id = $1),
		   (SELECT count(*) FROM user_group WHERE tenant_id = $1),
		   (SELECT count(*) FROM oidc_client WHERE tenant_id = $1),
		   (SELECT count(*) FROM collaboration_space WHERE tenant_id = $1)`,
		tenantID).Scan(&stats.Users, &stats.ActiveUsers, &stats.OrgUnits, &stats.Groups, &stats.Clients, &stats.Spaces)
	if err != nil {
		return TenantStats{}, fmt.Errorf("store: tenant stats: %w", err)
	}
	return stats, nil
}

// SearchUsers filters the directory by username, email or display name.
func (s *Store) SearchUsers(ctx context.Context, tenantID uuid.UUID, term string, limit int) ([]User, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	pattern := "%" + term + "%"
	rows, err := s.q().Query(ctx,
		`SELECT `+userColumns+` FROM app_user
		  WHERE tenant_id = $1
		    AND ($2 = '' OR username ILIKE $3 OR email ILIKE $3 OR display_name ILIKE $3)
		  ORDER BY username LIMIT $4`, tenantID, term, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("store: search users: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *user)
	}
	return out, rows.Err()
}

// ListOrgUnits returns every organisation node of a tenant in tree order.
func (s *Store) ListOrgUnits(ctx context.Context, tenantID uuid.UUID) ([]OrgUnit, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+orgUnitColumns+` FROM org_unit WHERE tenant_id = $1 ORDER BY path`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list org units: %w", err)
	}
	defer rows.Close()
	var out []OrgUnit
	for rows.Next() {
		unit, err := scanOrgUnit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *unit)
	}
	return out, rows.Err()
}

// ListGroups returns every membership group of a tenant.
func (s *Store) ListGroups(ctx context.Context, tenantID uuid.UUID) ([]Group, error) {
	rows, err := s.q().Query(ctx,
		`SELECT id, tenant_id, key, name, created_at FROM user_group WHERE tenant_id = $1 ORDER BY key`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list groups: %w", err)
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var group Group
		if err := rows.Scan(&group.ID, &group.TenantID, &group.Key, &group.Name, &group.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, group)
	}
	return out, rows.Err()
}

// ListRoles returns the tenant-owned roles together with the platform role catalogue.
func (s *Store) ListRoles(ctx context.Context, tenantID uuid.UUID) ([]Role, error) {
	rows, err := s.q().Query(ctx,
		`SELECT id, tenant_id, key, name, description, platform_managed, created_at
		   FROM iam_role WHERE tenant_id = $1 OR tenant_id IS NULL ORDER BY key`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list roles: %w", err)
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		var role Role
		if err := rows.Scan(&role.ID, &role.TenantID, &role.Key, &role.Name, &role.Description,
			&role.PlatformManaged, &role.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, role)
	}
	return out, rows.Err()
}
