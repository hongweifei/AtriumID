package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/atrium-platform/atrium/internal/platform/id"
)

// ErrPlatformIdentityMembershipConflict reports an account already linked to another
// platform identity. A tenant account is the authentication principal, so a link is
// never stolen silently.
var ErrPlatformIdentityMembershipConflict = errors.New("store: account is linked to another platform identity")

// ErrPlatformIdentityMerged reports a directory row that has already been merged.
var ErrPlatformIdentityMerged = errors.New("store: platform identity is merged")

// PlatformIdentity is the durable cross-tenant directory row for one person.
type PlatformIdentity struct {
	ID           uuid.UUID  `json:"id"`
	PrimaryEmail string     `json:"primary_email"`
	DisplayName  string     `json:"display_name"`
	Status       string     `json:"status"`
	MergedInto   *uuid.UUID `json:"merged_into"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// PlatformIdentityMember is the public membership view: one tenant account linked to a
// platform identity. It exposes no credential, factor or session state.
type PlatformIdentityMember struct {
	PlatformIdentityID uuid.UUID `json:"-"`
	TenantID           uuid.UUID `json:"tenant_id"`
	TenantSlug         string    `json:"tenant_slug"`
	TenantName         string    `json:"tenant_name"`
	UserID             uuid.UUID `json:"user_id"`
	Username           string    `json:"username"`
	Email              string    `json:"email"`
	UserStatus         string    `json:"user_status"`
	LinkSource         string    `json:"link_source"`
	LinkedAt           time.Time `json:"linked_at"`
}

// PlatformIdentityMergeResult reports how a merge resolved overlapping memberships.
// Target memberships always win a conflict; source rows that cannot move are dropped.
type PlatformIdentityMergeResult struct {
	SourceID       uuid.UUID `json:"source_id"`
	TargetID       uuid.UUID `json:"target_id"`
	MovedMembers   int       `json:"moved_memberships"`
	Conflicts      int       `json:"conflicts"`
	CanonicalEmail string    `json:"canonical_email"`
}

// NormalizeEmail is the canonical directory key: surrounding whitespace removed and
// ASCII/Unicode case folded through strings.ToLower. Tenant logins keep their own
// case-insensitive per-tenant uniqueness; the directory only needs one key per person.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// ArchivedEmailPlaceholder reports anonymised archive emails, which must never enter the
// directory or become a canonical email.
func ArchivedEmailPlaceholder(email string) bool {
	normalized := NormalizeEmail(email)
	return normalized == "" || strings.HasPrefix(normalized, "archived-")
}

const platformIdentityColumns = `id, primary_email, display_name, status, merged_into, created_at, updated_at`

func scanPlatformIdentity(row pgx.Row) (*PlatformIdentity, error) {
	var identity PlatformIdentity
	err := row.Scan(&identity.ID, &identity.PrimaryEmail, &identity.DisplayName, &identity.Status,
		&identity.MergedInto, &identity.CreatedAt, &identity.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &identity, nil
}

// PlatformIdentityByID resolves a directory row.
func (s *Store) PlatformIdentityByID(ctx context.Context, identityID uuid.UUID) (*PlatformIdentity, error) {
	return scanPlatformIdentity(s.q().QueryRow(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity WHERE id = $1`, identityID))
}

// PlatformIdentityByEmail resolves the live directory row for a normalised email.
func (s *Store) PlatformIdentityByEmail(ctx context.Context, email string) (*PlatformIdentity, error) {
	normalized := NormalizeEmail(email)
	if normalized == "" {
		return nil, ErrNotFound
	}
	return scanPlatformIdentity(s.q().QueryRow(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE primary_email = $1 AND status <> 'merged'`, normalized))
}

// PlatformIdentityForUser resolves the directory row linked to one tenant account.
func (s *Store) PlatformIdentityForUser(ctx context.Context, tenantID, userID uuid.UUID) (*PlatformIdentity, error) {
	return scanPlatformIdentity(s.q().QueryRow(ctx,
		`SELECT i.id, i.primary_email, i.display_name, i.status, i.merged_into, i.created_at, i.updated_at
		   FROM platform_identity i
		   JOIN platform_identity_member m ON m.platform_identity_id = i.id
		  WHERE m.tenant_id = $1 AND m.user_id = $2`, tenantID, userID))
}

// PlatformIdentityForAccount resolves the directory row linked to an account identifier
// without requiring the caller to already know the tenant.
func (s *Store) PlatformIdentityForAccount(ctx context.Context, userID uuid.UUID) (*PlatformIdentity, error) {
	return scanPlatformIdentity(s.q().QueryRow(ctx,
		`SELECT i.id, i.primary_email, i.display_name, i.status, i.merged_into, i.created_at, i.updated_at
		   FROM platform_identity i
		   JOIN platform_identity_member m ON m.platform_identity_id = i.id
		  WHERE m.user_id = $1`, userID))
}

const platformIdentityMemberColumns = `m.platform_identity_id, m.tenant_id, t.slug, t.name,
	m.user_id, u.username, u.email, u.status, m.link_source, m.linked_at`

func scanPlatformIdentityMember(row pgx.Row) (*PlatformIdentityMember, error) {
	var member PlatformIdentityMember
	err := row.Scan(&member.PlatformIdentityID, &member.TenantID, &member.TenantSlug,
		&member.TenantName, &member.UserID, &member.Username, &member.Email,
		&member.UserStatus, &member.LinkSource, &member.LinkedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &member, nil
}

// PlatformIdentityMemberships lists the accounts linked to a directory row in stable order.
func (s *Store) PlatformIdentityMemberships(ctx context.Context, identityID uuid.UUID) ([]PlatformIdentityMember, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+platformIdentityMemberColumns+`
		   FROM platform_identity_member m
		   JOIN app_tenant t ON t.id = m.tenant_id
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1
		  ORDER BY m.tenant_id, m.user_id`, identityID)
	if err != nil {
		return nil, fmt.Errorf("store: platform identity memberships: %w", err)
	}
	defer rows.Close()
	var out []PlatformIdentityMember
	for rows.Next() {
		member, err := scanPlatformIdentityMember(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *member)
	}
	return out, rows.Err()
}

// PlatformIdentityMembershipCounts counts the accounts linked to each requested directory
// row in one round trip. Identifiers without memberships are absent from the map.
func (s *Store) PlatformIdentityMembershipCounts(ctx context.Context, identityIDs []uuid.UUID) (map[uuid.UUID]int, error) {
	counts := make(map[uuid.UUID]int, len(identityIDs))
	if len(identityIDs) == 0 {
		return counts, nil
	}
	placeholders := make([]string, len(identityIDs))
	args := make([]any, len(identityIDs))
	for index, identityID := range identityIDs {
		placeholders[index] = fmt.Sprintf("$%d", index+1)
		args[index] = identityID
	}
	rows, err := s.q().Query(ctx,
		`SELECT platform_identity_id, count(*)
		   FROM platform_identity_member
		  WHERE platform_identity_id IN (`+strings.Join(placeholders, ",")+`)
		  GROUP BY platform_identity_id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: count platform identity memberships: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var identityID uuid.UUID
		var count int
		if err := rows.Scan(&identityID, &count); err != nil {
			return nil, err
		}
		counts[identityID] = count
	}
	return counts, rows.Err()
}

// PlatformIdentityMembership resolves one enriched membership.
func (s *Store) PlatformIdentityMembership(ctx context.Context, identityID, tenantID, userID uuid.UUID) (*PlatformIdentityMember, error) {
	return scanPlatformIdentityMember(s.q().QueryRow(ctx,
		`SELECT `+platformIdentityMemberColumns+`
		   FROM platform_identity_member m
		   JOIN app_tenant t ON t.id = m.tenant_id
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND m.tenant_id = $2 AND m.user_id = $3`,
		identityID, tenantID, userID))
}

// ListPlatformIdentities pages the tenant-free directory by primary key. query is a
// literal substring over the email and display name; status is an exact filter.
func (s *Store) ListPlatformIdentities(ctx context.Context, query, status string, after *uuid.UUID, limit int) ([]PlatformIdentity, error) {
	query = strings.TrimSpace(query)
	rows, err := s.q().Query(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE ($1 = '' OR strpos(lower(primary_email), lower($1)) > 0
		                OR strpos(lower(display_name), lower($1)) > 0)
		    AND ($2 = '' OR status = $2)
		    AND ($3::uuid IS NULL OR id > $3::uuid)
		  ORDER BY id LIMIT $4`, query, status, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list platform identities: %w", err)
	}
	defer rows.Close()
	var out []PlatformIdentity
	for rows.Next() {
		identity, err := scanPlatformIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *identity)
	}
	return out, rows.Err()
}

// ListPlatformIdentitiesBefore pages backwards from a directory identifier. The rows
// immediately before the cursor are selected newest-first to keep the primary-key order,
// then reversed so the page still renders ascending. The cursor is exclusive.
func (s *Store) ListPlatformIdentitiesBefore(ctx context.Context, query, status string, before uuid.UUID, limit int) ([]PlatformIdentity, error) {
	query = strings.TrimSpace(query)
	rows, err := s.q().Query(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE ($1 = '' OR strpos(lower(primary_email), lower($1)) > 0
		                OR strpos(lower(display_name), lower($1)) > 0)
		    AND ($2 = '' OR status = $2)
		    AND id < $3
		  ORDER BY id DESC LIMIT $4`, query, status, before, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list platform identities before: %w", err)
	}
	defer rows.Close()
	var out []PlatformIdentity
	for rows.Next() {
		identity, err := scanPlatformIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *identity)
	}
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out, rows.Err()
}

// HasPlatformIdentitiesBefore reports whether the filtered directory contains a row that
// sorts before identityID, so the console only offers a previous page when one exists.
func (s *Store) HasPlatformIdentitiesBefore(ctx context.Context, query, status string, identityID uuid.UUID) (bool, error) {
	query = strings.TrimSpace(query)
	var exists bool
	err := s.q().QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM platform_identity
		    WHERE ($1 = '' OR strpos(lower(primary_email), lower($1)) > 0
		                 OR strpos(lower(display_name), lower($1)) > 0)
		      AND ($2 = '' OR status = $2)
		      AND id < $3)`, query, status, identityID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("store: has platform identities before: %w", err)
	}
	return exists, nil
}

// PlatformIdentityExportRow is one directory row joined to a linked tenant account. The
// tenant and account halves are absent for a directory entry with no live membership.
type PlatformIdentityExportRow struct {
	PlatformIdentityID uuid.UUID
	PrimaryEmail       string
	DisplayName        string
	DirectoryStatus    string
	TenantID           *uuid.UUID
	TenantSlug         string
	TenantName         string
	UserID             *uuid.UUID
	Username           string
	UserEmail          string
	UserStatus         string
	LinkSource         string
	LinkedAt           *time.Time
}

// ListPlatformIdentityExport loads at most limit directory rows, joined to their linked
// accounts, in stable identity/tenant/account order. exceeded reports that more rows match
// than limit so the caller refuses rather than truncates the export silently.
func (s *Store) ListPlatformIdentityExport(ctx context.Context, query, status string, limit int) ([]PlatformIdentityExportRow, bool, error) {
	query = strings.TrimSpace(query)
	rows, err := s.q().Query(ctx,
		`SELECT i.id, i.primary_email, i.display_name, i.status,
		        m.tenant_id, COALESCE(t.slug, ''), COALESCE(t.name, ''),
		        m.user_id, COALESCE(u.username, ''), COALESCE(u.email, ''), COALESCE(u.status, ''),
		        COALESCE(m.link_source, ''), m.linked_at
		   FROM platform_identity i
		   LEFT JOIN platform_identity_member m ON m.platform_identity_id = i.id
		   LEFT JOIN app_tenant t ON t.id = m.tenant_id
		   LEFT JOIN app_user u ON u.id = m.user_id
		  WHERE ($1 = '' OR strpos(lower(i.primary_email), lower($1)) > 0
		                OR strpos(lower(i.display_name), lower($1)) > 0)
		    AND ($2 = '' OR i.status = $2)
		  ORDER BY i.id, m.tenant_id, m.user_id
		  LIMIT $3`, query, status, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("store: export platform identities: %w", err)
	}
	defer rows.Close()
	var out []PlatformIdentityExportRow
	for rows.Next() {
		var row PlatformIdentityExportRow
		if err := rows.Scan(&row.PlatformIdentityID, &row.PrimaryEmail, &row.DisplayName,
			&row.DirectoryStatus, &row.TenantID, &row.TenantSlug, &row.TenantName,
			&row.UserID, &row.Username, &row.UserEmail, &row.UserStatus,
			&row.LinkSource, &row.LinkedAt); err != nil {
			return nil, false, err
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	exceeded := len(out) > limit
	if exceeded {
		out = out[:limit]
	}
	return out, exceeded, nil
}

// PlatformIdentityMergePreview reports how an explicit merge would move memberships. The
// directory schema keeps one link per tenant account, so conflicts are expected to be zero
// today; the count is still reported so the console stays truthful if it ever changes.
type PlatformIdentityMergePreview struct {
	SourceMembers int
	Conflicts     int
	Movable       int
}

// PreviewPlatformIdentityMerge counts the source memberships, the subset already linked to
// the target, and the memberships that would move.
func (s *Store) PreviewPlatformIdentityMerge(ctx context.Context, sourceID, targetID uuid.UUID) (PlatformIdentityMergePreview, error) {
	var preview PlatformIdentityMergePreview
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1`,
		sourceID).Scan(&preview.SourceMembers); err != nil {
		return preview, fmt.Errorf("store: preview merge source memberships: %w", err)
	}
	if err := s.q().QueryRow(ctx,
		`SELECT count(*)
		   FROM platform_identity_member source
		   JOIN platform_identity_member target
		     ON target.tenant_id = source.tenant_id AND target.user_id = source.user_id
		  WHERE source.platform_identity_id = $1 AND target.platform_identity_id = $2`,
		sourceID, targetID).Scan(&preview.Conflicts); err != nil {
		return preview, fmt.Errorf("store: preview merge conflicts: %w", err)
	}
	preview.Movable = preview.SourceMembers - preview.Conflicts
	return preview, nil
}

// ensurePlatformIdentity links a newly created account to the directory by normalised
// email. It runs after the account insert, inside the caller's transaction whenever one
// exists, so an account and its directory link commit or roll back together.
func (s *Store) ensurePlatformIdentity(ctx context.Context, user *User, at time.Time) error {
	normalized := NormalizeEmail(user.Email)
	if ArchivedEmailPlaceholder(normalized) {
		return nil
	}
	if _, err := s.q().Exec(ctx,
		`INSERT INTO platform_identity (id, primary_email, display_name, status, created_at, updated_at)
		 VALUES ($1, $2, $3, 'active', $4, $4)
		 ON CONFLICT (primary_email) WHERE status <> 'merged' AND primary_email <> '' DO NOTHING`,
		id.New(), normalized, user.DisplayName, at); err != nil {
		return fmt.Errorf("store: ensure platform identity: %w", err)
	}
	var identityID uuid.UUID
	if err := s.q().QueryRow(ctx,
		`SELECT id FROM platform_identity WHERE primary_email = $1 AND status <> 'merged'`,
		normalized).Scan(&identityID); err != nil {
		return fmt.Errorf("store: ensure platform identity lookup: %w", err)
	}
	if _, err := s.q().Exec(ctx,
		`INSERT INTO platform_identity_member (platform_identity_id, tenant_id, user_id, link_source, linked_at)
		 VALUES ($1, $2, $3, 'email', $4)
		 ON CONFLICT (tenant_id, user_id) DO NOTHING`,
		identityID, user.TenantID, user.ID, at); err != nil {
		return fmt.Errorf("store: ensure platform identity member: %w", err)
	}
	return nil
}

// LinkPlatformIdentityMember links an existing account. An unchanged link is idempotent;
// a link owned by another directory row is a conflict rather than a silent move.
func (s *Store) LinkPlatformIdentityMember(ctx context.Context, identityID, tenantID, userID uuid.UUID, source string, at time.Time) (bool, error) {
	if strings.TrimSpace(source) == "" {
		source = "manual"
	}
	tag, err := s.q().Exec(ctx,
		`INSERT INTO platform_identity_member (platform_identity_id, tenant_id, user_id, link_source, linked_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (tenant_id, user_id) DO NOTHING`,
		identityID, tenantID, userID, source, at)
	if err != nil {
		return false, fmt.Errorf("store: link platform identity member: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var current uuid.UUID
	if err := s.q().QueryRow(ctx,
		`SELECT platform_identity_id FROM platform_identity_member WHERE tenant_id = $1 AND user_id = $2`,
		tenantID, userID).Scan(&current); err != nil {
		return false, notFound(err)
	}
	if current != identityID {
		return false, ErrPlatformIdentityMembershipConflict
	}
	return false, nil
}

// UnlinkPlatformIdentityMember removes one membership and reports whether it existed.
func (s *Store) UnlinkPlatformIdentityMember(ctx context.Context, identityID, tenantID, userID uuid.UUID) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM platform_identity_member
		  WHERE platform_identity_id = $1 AND tenant_id = $2 AND user_id = $3`,
		identityID, tenantID, userID)
	if err != nil {
		return false, fmt.Errorf("store: unlink platform identity member: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// SetPlatformIdentityStatus transitions a live directory row. Merged rows are immutable.
func (s *Store) SetPlatformIdentityStatus(ctx context.Context, identityID uuid.UUID, status string, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET status = $2, updated_at = $3
		  WHERE id = $1 AND status <> 'merged'`, identityID, status, at)
	if err != nil {
		return fmt.Errorf("store: set platform identity status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := s.PlatformIdentityByID(ctx, identityID); err != nil {
			return err
		}
		return ErrPlatformIdentityMerged
	}
	return nil
}

// MergePlatformIdentities moves every movable membership from source into target, then
// marks source merged. Target memberships win conflicts, so the outcome is deterministic
// regardless of insertion order.
func (s *Store) MergePlatformIdentities(ctx context.Context, sourceID, targetID uuid.UUID, at time.Time) (PlatformIdentityMergeResult, error) {
	result := PlatformIdentityMergeResult{SourceID: sourceID, TargetID: targetID}
	if sourceID == targetID {
		return result, fmt.Errorf("store: merge platform identity: source and target are the same")
	}
	source, err := s.PlatformIdentityByID(ctx, sourceID)
	if err != nil {
		return result, err
	}
	target, err := s.PlatformIdentityByID(ctx, targetID)
	if err != nil {
		return result, err
	}
	if source.Status == "merged" {
		return result, ErrPlatformIdentityMerged
	}
	if target.Status == "merged" {
		return result, ErrPlatformIdentityMerged
	}
	var sourceMembers int
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1`, sourceID).
		Scan(&sourceMembers); err != nil {
		return result, fmt.Errorf("store: count source memberships: %w", err)
	}
	var conflicts int
	if err := s.q().QueryRow(ctx,
		`SELECT count(*)
		   FROM platform_identity_member source
		   JOIN platform_identity_member target
		     ON target.tenant_id = source.tenant_id AND target.user_id = source.user_id
		  WHERE source.platform_identity_id = $1 AND target.platform_identity_id = $2`,
		sourceID, targetID).Scan(&conflicts); err != nil {
		return result, fmt.Errorf("store: count merge conflicts: %w", err)
	}
	if conflicts > 0 {
		if _, err := s.q().Exec(ctx,
			`DELETE FROM platform_identity_member source
			  USING platform_identity_member target
			  WHERE source.platform_identity_id = $1 AND target.platform_identity_id = $2
			    AND target.tenant_id = source.tenant_id AND target.user_id = source.user_id`,
			sourceID, targetID); err != nil {
			return result, fmt.Errorf("store: resolve merge conflicts: %w", err)
		}
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE platform_identity_member SET platform_identity_id = $2
		  WHERE platform_identity_id = $1`, sourceID, targetID)
	if err != nil {
		return result, fmt.Errorf("store: move platform identity memberships: %w", err)
	}
	result.MovedMembers = int(tag.RowsAffected())
	result.Conflicts = sourceMembers - result.MovedMembers
	result.CanonicalEmail = target.PrimaryEmail
	displayName := target.DisplayName
	if displayName == "" {
		displayName = source.DisplayName
	}
	if _, err := s.q().Exec(ctx,
		`UPDATE platform_identity
		    SET status = 'merged', merged_into = $2, display_name = $3, updated_at = $4
		  WHERE id = $1`, sourceID, targetID, displayName, at); err != nil {
		return result, fmt.Errorf("store: mark platform identity merged: %w", err)
	}
	return result, nil
}

// MoveUserTenant transfers an account to another tenant and clears the authorisation state
// that belonged to the old tenant: sessions, refresh tokens, pending OAuth/account tokens,
// directory memberships, role bindings and upstream links. The platform membership follows
// the account through the database trigger installed by migration 0020. The caller owns the
// surrounding transaction; a username or email collision in the target tenant fails the
// whole move.
func (s *Store) MoveUserTenant(ctx context.Context, userID, targetTenantID uuid.UUID, at time.Time) error {
	var tenantID uuid.UUID
	if err := s.q().QueryRow(ctx, `SELECT tenant_id FROM app_user WHERE id = $1`, userID).Scan(&tenantID); err != nil {
		return notFound(err)
	}
	if tenantID == targetTenantID {
		return nil
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`DELETE FROM account_token WHERE user_id = $1`, []any{userID}},
		{`DELETE FROM mfa_ceremony WHERE user_id = $1`, []any{userID}},
		{`DELETE FROM auth_request WHERE user_id = $1 AND tenant_id = $2`, []any{userID, tenantID}},
		{`DELETE FROM auth_session WHERE user_id = $1 AND tenant_id = $2`, []any{userID, tenantID}},
		{`DELETE FROM role_binding WHERE subject_user_id = $1 AND tenant_id = $2`, []any{userID, tenantID}},
		{`DELETE FROM membership WHERE user_id = $1`, []any{userID}},
		{`DELETE FROM group_member WHERE user_id = $1`, []any{userID}},
		{`DELETE FROM upstream_identity WHERE user_id = $1 AND tenant_id = $2`, []any{userID, tenantID}},
	} {
		if _, err := s.q().Exec(ctx, statement.sql, statement.args...); err != nil {
			return fmt.Errorf("store: clear tenant state on move: %w", err)
		}
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET tenant_id = $2, updated_at = $3 WHERE id = $1`, userID, targetTenantID, at)
	if err != nil {
		return fmt.Errorf("store: move user tenant: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// syncPlatformIdentityEmail follows a tenant account email change. The canonical email
// only moves when the new address is unused and every other live member already agrees;
// divergent tenant emails leave the canonical key untouched.
func (s *Store) syncPlatformIdentityEmail(ctx context.Context, userID uuid.UUID, newEmail string, at time.Time) error {
	normalized := NormalizeEmail(newEmail)
	if ArchivedEmailPlaceholder(normalized) {
		return nil
	}
	identity, err := s.PlatformIdentityForAccount(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	if identity.Status == "merged" || identity.PrimaryEmail == normalized {
		return nil
	}
	var owned bool
	if err := s.q().QueryRow(ctx,
		`SELECT EXISTS (
			SELECT 1 FROM platform_identity
			 WHERE primary_email = $1 AND status <> 'merged' AND id <> $2)`,
		normalized, identity.ID).Scan(&owned); err != nil {
		return fmt.Errorf("store: platform identity email owner: %w", err)
	}
	if owned {
		return nil
	}
	rows, err := s.q().Query(ctx,
		`SELECT lower(btrim(u.email))
		   FROM platform_identity_member m
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND m.user_id <> $2
		    AND u.status <> 'archived'
		    AND btrim(u.email) <> ''
		    AND lower(btrim(u.email)) NOT LIKE 'archived-%'`, identity.ID, userID)
	if err != nil {
		return fmt.Errorf("store: platform identity sibling emails: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return err
		}
		if email != normalized {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET primary_email = $2, updated_at = $3
		  WHERE id = $1 AND status <> 'merged'`, identity.ID, normalized, at)
	if err != nil {
		return fmt.Errorf("store: follow platform identity email: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
