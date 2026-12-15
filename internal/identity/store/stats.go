package store

import (
	"context"
	"fmt"

	"github.com/google/uuid"
)

// TenantStats summarises the directory, security and session state of one tenant
// for the console dashboard.
type TenantStats struct {
	Users           int `json:"users"`
	ActiveUsers     int `json:"active_users"`
	LockedUsers     int `json:"locked_users"`
	DisabledUsers   int `json:"disabled_users"`
	MFACoveredUsers int `json:"mfa_covered_users"`
	ActiveSessions  int `json:"active_sessions"`
	OrgUnits        int `json:"org_units"`
	Groups          int `json:"groups"`
	Clients         int `json:"clients"`
	Spaces          int `json:"spaces"`
}

// TenantStats runs the dashboard counts in one query.
func (s *Store) TenantStats(ctx context.Context, tenantID uuid.UUID) (TenantStats, error) {
	var stats TenantStats
	err := s.q().QueryRow(ctx,
		`SELECT
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1),
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1 AND status = 'active'),
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1 AND status = 'active' AND locked_until > now()),
		   (SELECT count(*) FROM app_user WHERE tenant_id = $1 AND status = 'disabled'),
		   (SELECT count(*) FROM app_user u
		     WHERE u.tenant_id = $1 AND u.status = 'active'
		       AND (EXISTS (SELECT 1 FROM mfa_totp m
		                     WHERE m.user_id = u.id AND m.confirmed_at IS NOT NULL)
		            OR EXISTS (SELECT 1 FROM webauthn_credential w
		                        WHERE w.user_id = u.id))),
		   (SELECT count(*) FROM auth_session WHERE tenant_id = $1
		     AND revoked_at IS NULL AND absolute_expires_at > now()),
		   (SELECT count(*) FROM org_unit WHERE tenant_id = $1),
		   (SELECT count(*) FROM user_group WHERE tenant_id = $1),
		   (SELECT count(*) FROM oidc_client WHERE tenant_id = $1),
		   (SELECT count(*) FROM collaboration_space WHERE tenant_id = $1)`,
		tenantID).Scan(&stats.Users, &stats.ActiveUsers, &stats.LockedUsers, &stats.DisabledUsers,
		&stats.MFACoveredUsers, &stats.ActiveSessions, &stats.OrgUnits, &stats.Groups, &stats.Clients, &stats.Spaces)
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

// SearchUsersPage filters users by status and returns one deterministically ordered
// page together with the total number of matching users.
func (s *Store) SearchUsersPage(ctx context.Context, tenantID uuid.UUID, term, status string, limit, offset int) ([]User, int, error) {
	status = normalizeListStatus(status, "active", "pending", "disabled", "archived")
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(term) + "%"
	where := `tenant_id = $1
		    AND ($2 = '' OR username ILIKE $3 ESCAPE '\' OR email ILIKE $3 ESCAPE '\' OR display_name ILIKE $3 ESCAPE '\')
		    AND ($4 = '' OR status = $4)`
	args := []any{tenantID, term, pattern, status}
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM app_user WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count users: %w", err)
	}
	if limit == 0 {
		return []User{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.q().Query(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE `+where+`
		  ORDER BY username, id
		  LIMIT $5 OFFSET $6`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: page users: %w", err)
	}
	defer rows.Close()
	out := make([]User, 0, limit)
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *user)
	}
	return out, total, rows.Err()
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
