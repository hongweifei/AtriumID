package store

import (
	"context"
	"crypto/subtle"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// SCIMToken is a tenant-scoped SCIM bearer token. The plaintext token only exists at
// creation time; this type never carries the SHA-256 digest.
type SCIMToken struct {
	ID         uuid.UUID  `json:"id"`
	TenantID   uuid.UUID  `json:"tenant_id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	CreatedBy  string     `json:"created_by"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

const scimTokenColumns = `id, tenant_id, name, created_at, created_by, revoked_at, last_used_at`

func scanSCIMToken(row interface{ Scan(...any) error }) (*SCIMToken, error) {
	var token SCIMToken
	if err := row.Scan(&token.ID, &token.TenantID, &token.Name, &token.CreatedAt, &token.CreatedBy,
		&token.RevokedAt, &token.LastUsedAt); err != nil {
		return nil, notFound(err)
	}
	return &token, nil
}

// CreateSCIMToken stores a token digest. hash must be the SHA-256 digest of the plaintext
// bearer token.
func (s *Store) CreateSCIMToken(ctx context.Context, token *SCIMToken, hash []byte) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO scim_token (`+scimTokenColumns+`, token_hash) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		token.ID, token.TenantID, token.Name, token.CreatedAt, token.CreatedBy,
		token.RevokedAt, token.LastUsedAt, hash)
	if err != nil {
		return fmt.Errorf("store: create scim token: %w", err)
	}
	return nil
}

// SCIMTokenByHash resolves a live token by its digest and compares the stored digest in
// constant time. Revoked tokens are returned so the caller can distinguish and audit them.
func (s *Store) SCIMTokenByHash(ctx context.Context, hash []byte) (*SCIMToken, error) {
	var token SCIMToken
	var stored []byte
	err := s.q().QueryRow(ctx,
		`SELECT `+scimTokenColumns+`, token_hash FROM scim_token WHERE token_hash = $1`, hash).
		Scan(&token.ID, &token.TenantID, &token.Name, &token.CreatedAt, &token.CreatedBy,
			&token.RevokedAt, &token.LastUsedAt, &stored)
	if err != nil {
		return nil, notFound(err)
	}
	if subtle.ConstantTimeCompare(stored, hash) != 1 {
		return nil, ErrNotFound
	}
	return &token, nil
}

// ListSCIMTokens returns token metadata for a tenant, newest first. Digests are never
// selected.
func (s *Store) ListSCIMTokens(ctx context.Context, tenantID uuid.UUID) ([]SCIMToken, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+scimTokenColumns+` FROM scim_token WHERE tenant_id = $1 ORDER BY created_at DESC, id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("store: list scim tokens: %w", err)
	}
	defer rows.Close()
	out := make([]SCIMToken, 0)
	for rows.Next() {
		token, err := scanSCIMToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *token)
	}
	return out, rows.Err()
}

// RevokeSCIMToken marks a token revoked. An already revoked or unknown token is
// ErrNotFound so the administrative API can report the miss.
func (s *Store) RevokeSCIMToken(ctx context.Context, tenantID, id uuid.UUID, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE scim_token SET revoked_at = $3 WHERE tenant_id = $1 AND id = $2 AND revoked_at IS NULL`,
		tenantID, id, at)
	if err != nil {
		return fmt.Errorf("store: revoke scim token: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TouchSCIMToken records successful bearer authentication.
func (s *Store) TouchSCIMToken(ctx context.Context, id uuid.UUID, at time.Time) error {
	if _, err := s.q().Exec(ctx, `UPDATE scim_token SET last_used_at = $2 WHERE id = $1`, id, at); err != nil {
		return fmt.Errorf("store: touch scim token: %w", err)
	}
	return nil
}

// UpdateUserSCIMProfile rewrites the directory attributes SCIM owns. Changing the email
// clears verification exactly like UpdateUserProfile; the platform directory follows the
// new address only when the active email-link policy allows it. SCIM never creates or
// merges platform identities here — an allowed sync only renames the canonical email of
// the account's existing directory row.
func (s *Store) UpdateUserSCIMProfile(ctx context.Context, id uuid.UUID, username, email, displayName string, at time.Time) error {
	var previous string
	if err := s.q().QueryRow(ctx, `SELECT email FROM app_user WHERE id = $1`, id).Scan(&previous); err != nil {
		return notFound(err)
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET username = $2, email = $3, display_name = $4, updated_at = $5,
		        email_verified_at = CASE
		            WHEN lower(btrim(email)) = lower(btrim($3)) THEN email_verified_at
		            ELSE NULL END
		  WHERE id = $1`,
		id, username, email, displayName, at)
	if err != nil {
		return fmt.Errorf("store: update scim user profile: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if NormalizeEmail(previous) == NormalizeEmail(email) {
		return nil
	}
	if !s.platformEmailSyncAllowed(ctx, id) {
		return nil
	}
	return s.syncPlatformIdentityEmail(ctx, id, email, at)
}

// SCIMUserFilter is the equality-filter subset supported by the SCIM Users endpoint.
type SCIMUserFilter struct {
	UserName *string
	Email    *string
	Active   *bool
}

// ListSCIMUsers returns one page and the total row count for a tenant. Ordering is by id,
// which is stable across pages.
func (s *Store) ListSCIMUsers(ctx context.Context, tenantID uuid.UUID, filter SCIMUserFilter, offset, limit int) ([]User, int, error) {
	where := []string{"tenant_id = $1"}
	args := []any{tenantID}
	if filter.UserName != nil {
		args = append(args, *filter.UserName)
		where = append(where, fmt.Sprintf("lower(username) = lower($%d)", len(args)))
	}
	if filter.Email != nil {
		args = append(args, *filter.Email)
		where = append(where, fmt.Sprintf("lower(email) = lower($%d)", len(args)))
	}
	if filter.Active != nil {
		if *filter.Active {
			where = append(where, "status = 'active'")
		} else {
			where = append(where, "status <> 'active'")
		}
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM app_user WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count scim users: %w", err)
	}
	if limit == 0 {
		return []User{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), offset, limit)
	rows, err := s.q().Query(ctx,
		fmt.Sprintf(`SELECT %s FROM app_user WHERE %s ORDER BY id OFFSET $%d LIMIT $%d`,
			userColumns, clause, len(pageArgs)-1, len(pageArgs)), pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list scim users: %w", err)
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

// GroupByID resolves a group inside a tenant.
func (s *Store) GroupByID(ctx context.Context, tenantID, id uuid.UUID) (*Group, error) {
	var group Group
	err := s.q().QueryRow(ctx,
		`SELECT id, tenant_id, key, name, created_at FROM user_group WHERE tenant_id = $1 AND id = $2`,
		tenantID, id).Scan(&group.ID, &group.TenantID, &group.Key, &group.Name, &group.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &group, nil
}

// UpdateGroupName renames a tenant group. user_group has no updated_at column, so the
// SCIM lastModified value of a renamed group remains the creation time.
func (s *Store) UpdateGroupName(ctx context.Context, tenantID, id uuid.UUID, name string) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE user_group SET name = $3 WHERE tenant_id = $1 AND id = $2`, tenantID, id, name)
	if err != nil {
		return fmt.Errorf("store: update group name: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteGroup removes a tenant group; memberships and group-subject role bindings cascade.
func (s *Store) DeleteGroup(ctx context.Context, tenantID, id uuid.UUID) error {
	tag, err := s.q().Exec(ctx, `DELETE FROM user_group WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return fmt.Errorf("store: delete group: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GroupMemberIDs lists the account identifiers in a group.
func (s *Store) GroupMemberIDs(ctx context.Context, groupID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.q().Query(ctx,
		`SELECT user_id FROM group_member WHERE group_id = $1 ORDER BY user_id`, groupID)
	if err != nil {
		return nil, fmt.Errorf("store: group member ids: %w", err)
	}
	defer rows.Close()
	out := make([]uuid.UUID, 0)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// GroupMemberUser is one member row enriched for SCIM display attributes.
type GroupMemberUser struct {
	GroupID     uuid.UUID
	UserID      uuid.UUID
	Username    string
	DisplayName string
}

// GroupMembersForGroups resolves members for a bounded set of tenant groups in one query.
func (s *Store) GroupMembersForGroups(ctx context.Context, tenantID uuid.UUID, groupIDs []uuid.UUID) (map[uuid.UUID][]GroupMemberUser, error) {
	out := map[uuid.UUID][]GroupMemberUser{}
	if len(groupIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(groupIDs)+1)
	args = append(args, tenantID)
	placeholders := make([]string, 0, len(groupIDs))
	for _, groupID := range groupIDs {
		args = append(args, groupID)
		placeholders = append(placeholders, fmt.Sprintf("$%d", len(args)))
	}
	rows, err := s.q().Query(ctx,
		`SELECT gm.group_id, u.id, u.username, u.display_name
		   FROM group_member gm
		   JOIN user_group g ON g.id = gm.group_id
		   JOIN app_user u ON u.id = gm.user_id
		  WHERE g.tenant_id = $1 AND gm.group_id IN (`+strings.Join(placeholders, ",")+`)
		  ORDER BY gm.group_id, u.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: group members: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var member GroupMemberUser
		if err := rows.Scan(&member.GroupID, &member.UserID, &member.Username, &member.DisplayName); err != nil {
			return nil, err
		}
		out[member.GroupID] = append(out[member.GroupID], member)
	}
	return out, rows.Err()
}

// SCIMGroupFilter is the equality-filter subset supported by the SCIM Groups endpoint.
type SCIMGroupFilter struct {
	DisplayName *string
}

// ListSCIMGroups returns one page and the total row count for a tenant, ordered by id.
func (s *Store) ListSCIMGroups(ctx context.Context, tenantID uuid.UUID, filter SCIMGroupFilter, offset, limit int) ([]Group, int, error) {
	where := []string{"tenant_id = $1"}
	args := []any{tenantID}
	if filter.DisplayName != nil {
		args = append(args, *filter.DisplayName)
		where = append(where, fmt.Sprintf("lower(name) = lower($%d)", len(args)))
	}
	clause := strings.Join(where, " AND ")
	var total int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM user_group WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count scim groups: %w", err)
	}
	if limit == 0 {
		return []Group{}, total, nil
	}
	pageArgs := append(append([]any{}, args...), offset, limit)
	rows, err := s.q().Query(ctx,
		fmt.Sprintf(`SELECT id, tenant_id, key, name, created_at FROM user_group WHERE %s ORDER BY id OFFSET $%d LIMIT $%d`,
			clause, len(pageArgs)-1, len(pageArgs)), pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list scim groups: %w", err)
	}
	defer rows.Close()
	out := make([]Group, 0, limit)
	for rows.Next() {
		var group Group
		if err := rows.Scan(&group.ID, &group.TenantID, &group.Key, &group.Name, &group.CreatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, group)
	}
	return out, total, rows.Err()
}
