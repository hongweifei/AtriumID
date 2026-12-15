package store

import (
	"context"
	"fmt"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
)

// Space is a collaboration room mapped onto a Matrix room.
type Space struct {
	ID           uuid.UUID `json:"id"`
	TenantID     uuid.UUID `json:"tenant_id"`
	Key          string    `json:"key"`
	Name         string    `json:"name"`
	MatrixRoomID string    `json:"matrix_room_id"`
	Status       string    `json:"status"`
	Encrypted    bool      `json:"encrypted"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// SpaceBinding maps a directory subject to a room power level.
type SpaceBinding struct {
	SpaceID     uuid.UUID `json:"space_id"`
	SubjectKind string    `json:"subject_kind"`
	SubjectID   uuid.UUID `json:"subject_id"`
	PowerLevel  int       `json:"power_level"`
}

const spaceColumns = `id, tenant_id, key, name, COALESCE(matrix_room_id, ''), status, encrypted, created_at, updated_at`

func scanSpace(row database.Row) (*Space, error) {
	var sp Space
	if err := row.Scan(&sp.ID, &sp.TenantID, &sp.Key, &sp.Name, &sp.MatrixRoomID, &sp.Status, &sp.Encrypted, &sp.CreatedAt, &sp.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	return &sp, nil
}

// CreateSpace registers a space in provisioning state.
func (s *Store) CreateSpace(ctx context.Context, sp *Space) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO collaboration_space (id, tenant_id, key, name, matrix_room_id, status, encrypted, created_at, updated_at)
		 VALUES ($1,$2,$3,$4,NULLIF($5,''),$6,$7,$8,$9)`,
		sp.ID, sp.TenantID, sp.Key, sp.Name, sp.MatrixRoomID, sp.Status, sp.Encrypted, sp.CreatedAt, sp.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: create space: %w", err)
	}
	return nil
}

// SpaceByID resolves a space.
func (s *Store) SpaceByID(ctx context.Context, id uuid.UUID) (*Space, error) {
	return scanSpace(s.q().QueryRow(ctx, `SELECT `+spaceColumns+` FROM collaboration_space WHERE id = $1`, id))
}

// ListSpaces returns the spaces of a tenant.
func (s *Store) ListSpaces(ctx context.Context, tenantID uuid.UUID) ([]Space, error) {
	rows, err := s.q().Query(ctx, `SELECT `+spaceColumns+` FROM collaboration_space WHERE tenant_id = $1 ORDER BY key`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list spaces: %w", err)
	}
	defer rows.Close()
	var out []Space
	for rows.Next() {
		sp, err := scanSpace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *sp)
	}
	return out, rows.Err()
}

// ListSpacesPage filters spaces by a literal search term and pending/ready status,
// returning one page and the matching total.
func (s *Store) ListSpacesPage(ctx context.Context, tenantID uuid.UUID, query, status string, limit, offset int) ([]Space, int, error) {
	status = normalizeListStatus(status, "pending", "ready")
	if limit < 0 {
		limit = 0
	}
	if offset < 0 {
		offset = 0
	}
	pattern := "%" + escapeLike(query) + "%"
	where := `tenant_id = $1
		    AND ($2 = '' OR key ILIKE $3 ESCAPE '\' OR name ILIKE $3 ESCAPE '\')
		    AND ($4 = '' OR status = $4)`
	args := []any{tenantID, query, pattern, status}
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM collaboration_space WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count spaces: %w", err)
	}
	if limit == 0 {
		return []Space{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.q().Query(ctx,
		`SELECT `+spaceColumns+` FROM collaboration_space WHERE `+where+`
		  ORDER BY key, id
		  LIMIT $5 OFFSET $6`, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: page spaces: %w", err)
	}
	defer rows.Close()
	out := make([]Space, 0, limit)
	for rows.Next() {
		sp, err := scanSpace(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, *sp)
	}
	return out, total, rows.Err()
}

// SetSpaceRoom records the provisioned room.
func (s *Store) SetSpaceRoom(ctx context.Context, id uuid.UUID, roomID, status string, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE collaboration_space SET matrix_room_id = NULLIF($2,''), status = $3, updated_at = $4 WHERE id = $1`,
		id, roomID, status, at)
	if err != nil {
		return fmt.Errorf("store: set space room: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ReplaceSpaceBindings rewrites the power level map of a space.
func (s *Store) ReplaceSpaceBindings(ctx context.Context, spaceID uuid.UUID, bindings []SpaceBinding) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM space_binding WHERE space_id = $1`, spaceID); err != nil {
		return fmt.Errorf("store: clear space bindings: %w", err)
	}
	for _, b := range bindings {
		if _, err := s.q().Exec(ctx,
			`INSERT INTO space_binding (space_id, subject_kind, subject_id, power_level) VALUES ($1,$2,$3,$4)`,
			spaceID, b.SubjectKind, b.SubjectID, b.PowerLevel); err != nil {
			return fmt.Errorf("store: insert space binding: %w", err)
		}
	}
	return nil
}

// SpaceBindings lists the subject to power level mappings of a space.
func (s *Store) SpaceBindings(ctx context.Context, spaceID uuid.UUID) ([]SpaceBinding, error) {
	rows, err := s.q().Query(ctx,
		`SELECT space_id, subject_kind, subject_id, power_level FROM space_binding
		  WHERE space_id = $1 ORDER BY subject_kind, subject_id`, spaceID)
	if err != nil {
		return nil, fmt.Errorf("store: space bindings: %w", err)
	}
	defer rows.Close()
	var out []SpaceBinding
	for rows.Next() {
		var b SpaceBinding
		if err := rows.Scan(&b.SpaceID, &b.SubjectKind, &b.SubjectID, &b.PowerLevel); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// PowerSubject is a user and the highest power level it must hold in a space.
type PowerSubject struct {
	UserID uuid.UUID
	Level  int
}

// SpacePowerSubjects computes each participant's power level from org units, groups and roles.
func (s *Store) SpacePowerSubjects(ctx context.Context, tenantID, spaceID uuid.UUID) ([]PowerSubject, error) {
	rows, err := s.q().Query(ctx,
		`WITH direct AS (
			SELECT m.org_unit_id AS subject_id, m.user_id, 'org_unit'::text AS kind
			  FROM membership m
			  JOIN org_unit o ON o.id = m.org_unit_id
			  JOIN app_user u ON u.id = m.user_id
			 WHERE o.tenant_id = $1 AND u.tenant_id = $1
			UNION ALL
			SELECT gm.group_id, gm.user_id, 'group'::text
			  FROM group_member gm
			  JOIN user_group g ON g.id = gm.group_id
			  JOIN app_user u ON u.id = gm.user_id
			 WHERE g.tenant_id = $1 AND u.tenant_id = $1
		),
		scoped_roles AS (
			SELECT rb.role_id, rb.subject_user_id AS user_id
			  FROM role_binding rb
			 WHERE rb.tenant_id = $1 AND rb.subject_user_id IS NOT NULL
			   AND (rb.scope_kind = 'tenant' OR (rb.scope_kind = 'space' AND rb.scope_id = $2))
			UNION ALL
			SELECT rb.role_id, gm.user_id
			  FROM role_binding rb
			  JOIN group_member gm ON gm.group_id = rb.subject_group_id
			  JOIN user_group g ON g.id = rb.subject_group_id
			  JOIN app_user u ON u.id = gm.user_id
			 WHERE rb.tenant_id = $1 AND g.tenant_id = $1 AND u.tenant_id = $1
			   AND (rb.scope_kind = 'tenant' OR (rb.scope_kind = 'space' AND rb.scope_id = $2))
			UNION ALL
			SELECT rb.role_id, m.user_id
			  FROM role_binding rb
			  JOIN membership m ON m.org_unit_id = rb.subject_org_unit_id
			  JOIN org_unit o ON o.id = rb.subject_org_unit_id
			  JOIN app_user u ON u.id = m.user_id
			 WHERE rb.tenant_id = $1 AND o.tenant_id = $1 AND u.tenant_id = $1
			   AND (rb.scope_kind = 'tenant' OR (rb.scope_kind = 'space' AND rb.scope_id = $2))
		),
		levels AS (
			SELECT d.user_id, sb.power_level
			  FROM space_binding sb
			  JOIN direct d ON d.kind = sb.subject_kind AND d.subject_id = sb.subject_id
			 WHERE sb.space_id = $2
			UNION ALL
			SELECT sr.user_id, sb.power_level
			  FROM space_binding sb
			  JOIN scoped_roles sr ON sb.subject_kind = 'role' AND sr.role_id = sb.subject_id
			 WHERE sb.space_id = $2
		)
		SELECT user_id, max(power_level)::int FROM levels GROUP BY user_id`, tenantID, spaceID)
	if err != nil {
		return nil, fmt.Errorf("store: space power subjects: %w", err)
	}
	defer rows.Close()
	var out []PowerSubject
	for rows.Next() {
		var p PowerSubject
		if err := rows.Scan(&p.UserID, &p.Level); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SpacePolicyContext resolves the encryption level that applies to a space.
func (s *Store) SpacePolicyContext(ctx context.Context, spaceID uuid.UUID) (policy.Level, error) {
	space, err := s.SpaceByID(ctx, spaceID)
	if err != nil {
		return "", err
	}
	return s.E2EEPolicy(ctx, space.TenantID, &space.ID)
}
