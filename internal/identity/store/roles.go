package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"
)

const managedRoleColumns = `id, tenant_id, key, name, description, platform_managed, created_at`

func scanManagedRole(row database.Row) (*Role, error) {
	var r Role
	if err := row.Scan(&r.ID, &r.TenantID, &r.Key, &r.Name, &r.Description, &r.PlatformManaged, &r.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	return &r, nil
}

// ListTenantRoles returns only the roles a tenant defined itself.
func (s *Store) ListTenantRoles(ctx context.Context, tenantID uuid.UUID) ([]Role, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+managedRoleColumns+` FROM iam_role WHERE tenant_id = $1 ORDER BY key`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list tenant roles: %w", err)
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		role, err := scanManagedRole(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *role)
	}
	return out, rows.Err()
}

// CreateRole inserts a tenant-defined role.
func (s *Store) CreateRole(ctx context.Context, r *Role) error {
	if r.TenantID == nil || r.PlatformManaged {
		return fmt.Errorf("store: create role: tenant-defined role required")
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO iam_role (id, tenant_id, key, name, description, platform_managed, created_at)
		 VALUES ($1, $2, $3, $4, $5, false, $6)`,
		r.ID, *r.TenantID, r.Key, r.Name, r.Description, r.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create role: %w", err)
	}
	return nil
}

// UpdateRoleAttributes renames a tenant-defined role and replaces its description.
func (s *Store) UpdateRoleAttributes(ctx context.Context, id uuid.UUID, name, description string) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE iam_role SET name = $2, description = $3
		  WHERE id = $1 AND tenant_id IS NOT NULL AND NOT platform_managed`, id, name, description)
	if err != nil {
		return fmt.Errorf("store: update role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteRole removes a tenant-defined role. Its permissions and bindings cascade.
func (s *Store) DeleteRole(ctx context.Context, id uuid.UUID) error {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM iam_role WHERE id = $1 AND tenant_id IS NOT NULL AND NOT platform_managed`, id)
	if err != nil {
		return fmt.Errorf("store: delete role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ListPermissions returns the assignable permission catalogue in key order.
func (s *Store) ListPermissions(ctx context.Context) ([]Permission, error) {
	rows, err := s.q().Query(ctx, `SELECT key, description FROM permission ORDER BY key`)
	if err != nil {
		return nil, fmt.Errorf("store: list permissions: %w", err)
	}
	defer rows.Close()
	var out []Permission
	for rows.Next() {
		var p Permission
		if err := rows.Scan(&p.Key, &p.Description); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RolePermissionIndex returns the permission keys of every tenant and platform role at once.
func (s *Store) RolePermissionIndex(ctx context.Context, tenantID uuid.UUID) (map[uuid.UUID][]string, error) {
	rows, err := s.q().Query(ctx,
		`SELECT rp.role_id, rp.permission_key
		   FROM role_permission rp JOIN iam_role r ON r.id = rp.role_id
		  WHERE r.tenant_id = $1 OR r.tenant_id IS NULL
		  ORDER BY rp.permission_key`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: role permission index: %w", err)
	}
	defer rows.Close()
	out := map[uuid.UUID][]string{}
	for rows.Next() {
		var roleID uuid.UUID
		var key string
		if err := rows.Scan(&roleID, &key); err != nil {
			return nil, err
		}
		out[roleID] = append(out[roleID], key)
	}
	return out, rows.Err()
}

// ReplaceRolePermissions makes the role's permission set exactly keys.
// It must run inside InTx so that the clear and insert commit together.
func (s *Store) ReplaceRolePermissions(ctx context.Context, roleID uuid.UUID, keys []string) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM role_permission WHERE role_id = $1`, roleID); err != nil {
		return fmt.Errorf("store: clear role permissions: %w", err)
	}
	if len(keys) == 0 {
		return nil
	}
	args := make([]any, 0, len(keys)*2)
	rows := make([]string, 0, len(keys))
	for _, key := range keys {
		base := len(args)
		args = append(args, roleID, key)
		rows = append(rows, fmt.Sprintf("($%d, $%d)", base+1, base+2))
	}
	if _, err := s.q().Exec(ctx,
		`INSERT INTO role_permission (role_id, permission_key) VALUES `+strings.Join(rows, ", "), args...); err != nil {
		return fmt.Errorf("store: insert role permissions: %w", err)
	}
	return nil
}
