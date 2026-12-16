package store

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// ListRolesPage lists one page of the tenant-defined roles, filtered by a
// case-insensitive key/name term and ordered by key. Platform-wide roles are excluded.
func (s *Store) ListRolesPage(ctx context.Context, tenantID uuid.UUID, term string, limit, offset int) ([]Role, int, error) {
	term = strings.TrimSpace(term)
	if limit < 1 {
		limit = 1
	}
	if offset < 0 {
		offset = 0
	}
	var total int
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM iam_role
		  WHERE tenant_id = $1
		    AND ($2 = '' OR key ILIKE '%' || $2 || '%' OR name ILIKE '%' || $2 || '%')`,
		tenantID, term).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count roles: %w", err)
	}
	rows, err := s.q().Query(ctx,
		`SELECT `+managedRoleColumns+` FROM iam_role
		  WHERE tenant_id = $1
		    AND ($2 = '' OR key ILIKE '%' || $2 || '%' OR name ILIKE '%' || $2 || '%')
		  ORDER BY key LIMIT $3 OFFSET $4`,
		tenantID, term, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list roles page: %w", err)
	}
	defer rows.Close()
	var out []Role
	for rows.Next() {
		role, err := scanManagedRole(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *role)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}
