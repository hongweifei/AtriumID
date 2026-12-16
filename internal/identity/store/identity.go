package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/identity/policy"
)

const tenantColumns = `id, slug, name, status, brand_name, brand_color, logo_data, support_email, locale, created_at, updated_at`

// DefaultLocale is the tenant fallback when no explicit preference exists.
const DefaultLocale = "zh-CN"

func scanTenant(row database.Row) (*Tenant, error) {
	var t Tenant
	if err := row.Scan(&t.ID, &t.Slug, &t.Name, &t.Status, &t.BrandName, &t.BrandColor, &t.LogoData, &t.SupportEmail, &t.Locale, &t.CreatedAt, &t.UpdatedAt); err != nil {
		return nil, notFound(err)
	}
	return &t, nil
}

// CreateTenant inserts a tenant.
func (s *Store) CreateTenant(ctx context.Context, t *Tenant) error {
	if t.Locale == "" {
		t.Locale = DefaultLocale
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO app_tenant (id, slug, name, status, locale, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID, t.Slug, t.Name, t.Status, t.Locale, t.CreatedAt, t.UpdatedAt)
	if err != nil {
		return fmt.Errorf("store: create tenant: %w", err)
	}
	return nil
}

// TenantBySlug resolves a tenant slug.
func (s *Store) TenantBySlug(ctx context.Context, slug string) (*Tenant, error) {
	return scanTenant(s.q().QueryRow(ctx, `SELECT `+tenantColumns+` FROM app_tenant WHERE slug = $1`, slug))
}

// UpdateTenantBranding stores the tenant-specific login branding and default language.
func (s *Store) UpdateTenantBranding(ctx context.Context, id uuid.UUID, brandName, brandColor, logoData, supportEmail, locale string, at time.Time) error {
	tag, err := s.q().Exec(ctx, `
		UPDATE app_tenant SET brand_name = $2, brand_color = $3, logo_data = $4,
			support_email = $5, locale = $6, updated_at = $7 WHERE id = $1`,
		id, brandName, brandColor, logoData, supportEmail, locale, at)
	if err != nil {
		return fmt.Errorf("store: update tenant branding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// TenantByID resolves a tenant.
func (s *Store) TenantByID(ctx context.Context, id uuid.UUID) (*Tenant, error) {
	return scanTenant(s.q().QueryRow(ctx, `SELECT `+tenantColumns+` FROM app_tenant WHERE id = $1`, id))
}

// LoginTenants returns active tenants for the console login selector.
func (s *Store) LoginTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.q().Query(ctx, `SELECT `+tenantColumns+` FROM app_tenant WHERE status = 'active' ORDER BY name, slug`)
	if err != nil {
		return nil, fmt.Errorf("store: list login tenants: %w", err)
	}
	defer rows.Close()
	var out []Tenant
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

// ListTenants returns every tenant ordered by creation time.
func (s *Store) ListTenants(ctx context.Context) ([]Tenant, error) {
	rows, err := s.q().Query(ctx, `SELECT `+tenantColumns+` FROM app_tenant ORDER BY created_at`)
	if err != nil {
		return nil, fmt.Errorf("store: list tenants: %w", err)
	}
	defer rows.Close()
	var out []Tenant
	for rows.Next() {
		t, err := scanTenant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

const orgUnitColumns = `id, tenant_id, parent_id, key, name, path, created_at`

func scanOrgUnit(row database.Row) (*OrgUnit, error) {
	var o OrgUnit
	if err := row.Scan(&o.ID, &o.TenantID, &o.ParentID, &o.Key, &o.Name, &o.Path, &o.CreatedAt); err != nil {
		return nil, notFound(err)
	}
	return &o, nil
}

// CreateOrgUnit inserts an organisation node.
func (s *Store) CreateOrgUnit(ctx context.Context, o *OrgUnit) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO org_unit (id, tenant_id, parent_id, key, name, path, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		o.ID, o.TenantID, o.ParentID, o.Key, o.Name, o.Path, o.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create org unit: %w", err)
	}
	return nil
}

// OrgUnitByID resolves an organisation node inside a tenant.
func (s *Store) OrgUnitByID(ctx context.Context, tenantID, id uuid.UUID) (*OrgUnit, error) {
	return scanOrgUnit(s.q().QueryRow(ctx,
		`SELECT `+orgUnitColumns+` FROM org_unit WHERE tenant_id = $1 AND id = $2`, tenantID, id))
}

// OrgUnitByKey resolves an organisation node by its tenant-unique key.
func (s *Store) OrgUnitByKey(ctx context.Context, tenantID uuid.UUID, key string) (*OrgUnit, error) {
	return scanOrgUnit(s.q().QueryRow(ctx,
		`SELECT `+orgUnitColumns+` FROM org_unit WHERE tenant_id = $1 AND key = $2`, tenantID, key))
}

// OrgUnitsForUser lists every organisation node the user belongs to.
func (s *Store) OrgUnitsForUser(ctx context.Context, userID uuid.UUID) ([]OrgUnit, error) {
	rows, err := s.q().Query(ctx,
		`SELECT o.id, o.tenant_id, o.parent_id, o.key, o.name, o.path, o.created_at
		   FROM org_unit o
		   JOIN membership m ON m.org_unit_id = o.id
		  WHERE m.user_id = $1
		  ORDER BY o.path`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: org units for user: %w", err)
	}
	defer rows.Close()
	var out []OrgUnit
	for rows.Next() {
		o, err := scanOrgUnit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *o)
	}
	return out, rows.Err()
}

// AddMembership attaches a user to an organisation node.
func (s *Store) AddMembership(ctx context.Context, userID, orgUnitID uuid.UUID, primary bool, at time.Time) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO membership (user_id, org_unit_id, is_primary, created_at) VALUES ($1, $2, $3, $4)`,
		userID, orgUnitID, primary, at)
	if err != nil {
		return fmt.Errorf("store: add membership: %w", err)
	}
	return nil
}

// ReplaceMemberships implements a mover event: the set becomes exactly ids.
func (s *Store) ReplaceMemberships(ctx context.Context, userID uuid.UUID, ids []uuid.UUID, primary uuid.UUID, at time.Time) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM membership WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("store: clear memberships: %w", err)
	}
	for _, id := range ids {
		if err := s.AddMembership(ctx, userID, id, id == primary, at); err != nil {
			return err
		}
	}
	return nil
}

// PrimaryOrgUnitForUser returns the organisation node a user carries as primary, or
// nil when no membership is marked primary.
func (s *Store) PrimaryOrgUnitForUser(ctx context.Context, userID uuid.UUID) (*uuid.UUID, error) {
	var unitID uuid.UUID
	err := s.q().QueryRow(ctx,
		`SELECT org_unit_id FROM membership WHERE user_id = $1 AND is_primary LIMIT 1`, userID).Scan(&unitID)
	if errors.Is(err, database.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: primary org unit: %w", err)
	}
	return &unitID, nil
}

// CreateGroup inserts a membership group.
func (s *Store) CreateGroup(ctx context.Context, g *Group) error {
	_, err := s.q().Exec(ctx,
		`INSERT INTO user_group (id, tenant_id, key, name, created_at) VALUES ($1, $2, $3, $4, $5)`,
		g.ID, g.TenantID, g.Key, g.Name, g.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create group: %w", err)
	}
	return nil
}

// GroupByKey resolves a group by tenant-unique key.
func (s *Store) GroupByKey(ctx context.Context, tenantID uuid.UUID, key string) (*Group, error) {
	var g Group
	err := s.q().QueryRow(ctx,
		`SELECT id, tenant_id, key, name, created_at FROM user_group WHERE tenant_id = $1 AND key = $2`,
		tenantID, key).Scan(&g.ID, &g.TenantID, &g.Key, &g.Name, &g.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &g, nil
}

// AddGroupMember inserts a membership and reports whether it was new.
func (s *Store) AddGroupMember(ctx context.Context, groupID, userID uuid.UUID, at time.Time) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`INSERT INTO group_member (group_id, user_id, created_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		groupID, userID, at)
	if err != nil {
		return false, fmt.Errorf("store: add group member: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// RemoveGroupMember deletes a membership and reports whether a row was removed.
func (s *Store) RemoveGroupMember(ctx context.Context, groupID, userID uuid.UUID) (bool, error) {
	tag, err := s.q().Exec(ctx, `DELETE FROM group_member WHERE group_id = $1 AND user_id = $2`, groupID, userID)
	if err != nil {
		return false, fmt.Errorf("store: remove group member: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReplaceGroupMembers implements a mover event: the set becomes exactly ids.
func (s *Store) ReplaceGroupMembers(ctx context.Context, userID uuid.UUID, ids []uuid.UUID, at time.Time) error {
	if _, err := s.q().Exec(ctx, `DELETE FROM group_member WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("store: clear group memberships: %w", err)
	}
	for _, id := range ids {
		if _, err := s.AddGroupMember(ctx, id, userID, at); err != nil {
			return err
		}
	}
	return nil
}

// GroupsForUser lists membership groups of a user.
func (s *Store) GroupsForUser(ctx context.Context, userID uuid.UUID) ([]Group, error) {
	rows, err := s.q().Query(ctx,
		`SELECT g.id, g.tenant_id, g.key, g.name, g.created_at
		   FROM user_group g JOIN group_member m ON m.group_id = g.id
		  WHERE m.user_id = $1 ORDER BY g.key`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: groups for user: %w", err)
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.TenantID, &g.Key, &g.Name, &g.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

const userColumns = `id, tenant_id, username, email, display_name, locale, status, password_hash,
	password_updated_at, failed_attempts, locked_until, created_at, updated_at,
	disabled_at, archived_at, purge_after, email_verified_at`

// UsersByIDs resolves several accounts of one tenant in a single query so listings can
// show names instead of raw identifiers.
func (s *Store) UsersByIDs(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID) (map[uuid.UUID]*User, error) {
	out := make(map[uuid.UUID]*User, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, 0, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, tenantID)
	for index, id := range ids {
		placeholders = append(placeholders, "$"+strconv.Itoa(index+2))
		args = append(args, id)
	}
	rows, err := s.q().Query(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE tenant_id = $1 AND id IN (`+strings.Join(placeholders, ",")+`)`,
		args...)
	if err != nil {
		return nil, fmt.Errorf("store: users by ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		user, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out[user.ID] = user
	}
	return out, rows.Err()
}

func scanUser(row database.Row) (*User, error) {
	var u User
	var locale *string
	err := row.Scan(&u.ID, &u.TenantID, &u.Username, &u.Email, &u.DisplayName, &locale, &u.Status, &u.PasswordHash,
		&u.PasswordUpdatedAt, &u.FailedAttempts, &u.LockedUntil, &u.CreatedAt, &u.UpdatedAt,
		&u.DisabledAt, &u.ArchivedAt, &u.PurgeAfter, &u.EmailVerifiedAt)
	if err != nil {
		return nil, notFound(err)
	}
	if locale != nil {
		u.Locale = *locale
	}
	return &u, nil
}

// CreateUser inserts an account.
func (s *Store) CreateUser(ctx context.Context, u *User) error {
	var locale *string
	if u.Locale != "" {
		locale = &u.Locale
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO app_user (`+userColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)`,
		u.ID, u.TenantID, u.Username, u.Email, u.DisplayName, locale, u.Status, u.PasswordHash,
		u.PasswordUpdatedAt, u.FailedAttempts, u.LockedUntil, u.CreatedAt, u.UpdatedAt,
		u.DisabledAt, u.ArchivedAt, u.PurgeAfter, u.EmailVerifiedAt)
	if err != nil {
		return fmt.Errorf("store: create user: %w", err)
	}
	if _, err := s.q().Exec(ctx,
		`INSERT INTO password_history (user_id, password_hash, created_at) VALUES ($1, $2, $3)
		 ON CONFLICT (user_id, created_at) DO UPDATE SET password_hash = EXCLUDED.password_hash`,
		u.ID, u.PasswordHash, u.PasswordUpdatedAt); err != nil {
		return fmt.Errorf("store: initial password history: %w", err)
	}
	return s.ensurePlatformIdentity(ctx, u, u.CreatedAt)
}

// UserByID resolves an account.
func (s *Store) UserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	return scanUser(s.q().QueryRow(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = $1`, id))
}

// UserByUsername resolves an account inside a tenant.
func (s *Store) UserByUsername(ctx context.Context, tenantID uuid.UUID, username string) (*User, error) {
	return scanUser(s.q().QueryRow(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE tenant_id = $1 AND username = $2`, tenantID, username))
}

// UserByEmail resolves an account inside a tenant, case-insensitively.
func (s *Store) UserByEmail(ctx context.Context, tenantID uuid.UUID, email string) (*User, error) {
	return scanUser(s.q().QueryRow(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE tenant_id = $1 AND lower(email) = lower($2)`, tenantID, email))
}

// UpdateUserLocale stores the account language preference; an empty value clears it.
func (s *Store) UpdateUserLocale(ctx context.Context, id uuid.UUID, locale string, at time.Time) error {
	var value *string
	if locale != "" {
		value = &locale
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET locale = $2, updated_at = $3 WHERE id = $1`, id, value, at)
	if err != nil {
		return fmt.Errorf("store: update user locale: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// LocalePreferences resolves the signed-in user's language and the tenant fallback in one round trip.
func (s *Store) LocalePreferences(ctx context.Context, tenantID, userID uuid.UUID) (userLocale, tenantLocale string, err error) {
	var user *string
	err = s.q().QueryRow(ctx,
		`SELECT u.locale, t.locale FROM app_user u
		   JOIN app_tenant t ON t.id = u.tenant_id
		  WHERE u.id = $1 AND u.tenant_id = $2`, userID, tenantID).Scan(&user, &tenantLocale)
	if err != nil {
		return "", "", notFound(err)
	}
	if user != nil {
		userLocale = *user
	}
	return userLocale, tenantLocale, nil
}

// UpdateUserProfile rewrites the account's directory attributes. Changing the address
// clears the verified timestamp; the platform directory follows the new address only when
// the active email-link policy allows it and the account is verified, so a shared person
// identity never silently discards another tenant account's canonical email.
func (s *Store) UpdateUserProfile(ctx context.Context, id uuid.UUID, username, email, displayName string, at time.Time) error {
	var previous string
	if err := s.q().QueryRow(ctx, `SELECT email FROM app_user WHERE id = $1`, id).Scan(&previous); err != nil {
		return notFound(err)
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET username = $2, email = $3, display_name = $4, updated_at = $5,
		        email_verified_at = CASE
		            WHEN lower(trim(email)) = lower(trim($3)) THEN email_verified_at
		            ELSE NULL END
		  WHERE id = $1`,
		id, username, email, displayName, at)
	if err != nil {
		return fmt.Errorf("store: update profile: %w", err)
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

// SetUserEmailVerified stamps a verified email. Self-service verification and a verified
// external-provider email call this before the directory follows the address.
func (s *Store) SetUserEmailVerified(ctx context.Context, id uuid.UUID, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET email_verified_at = $2 WHERE id = $1`, id, at)
	if err != nil {
		return fmt.Errorf("store: mark email verified: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// platformEmailSyncAllowed reports whether the directory may follow this account's email
// under the active policy. The all policy always follows it; verified requires the address
// to be verified; manual never moves the canonical key automatically.
func (s *Store) platformEmailSyncAllowed(ctx context.Context, userID uuid.UUID) bool {
	if s.effectiveEmailLinkPolicy() != EmailLinkVerified {
		return s.effectiveEmailLinkPolicy() == EmailLinkAll
	}
	var verifiedAt *time.Time
	if err := s.q().QueryRow(ctx,
		`SELECT email_verified_at FROM app_user WHERE id = $1`, userID).Scan(&verifiedAt); err != nil {
		return false
	}
	return verifiedAt != nil
}

// SetUserStatus transitions the lifecycle state and stamps the matching timestamp.
func (s *Store) SetUserStatus(ctx context.Context, id uuid.UUID, status string, at time.Time, purgeAfter *time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET status = $2, updated_at = $3,
		        disabled_at = CASE WHEN $2 = 'disabled' THEN $3 WHEN $2 = 'active' THEN NULL ELSE disabled_at END,
		        archived_at = CASE WHEN $2 = 'archived' THEN $3 WHEN $2 = 'active' THEN NULL ELSE archived_at END,
		        purge_after = CASE WHEN $2 = 'archived' THEN $4 WHEN $2 = 'active' THEN NULL ELSE purge_after END,
		        failed_attempts = CASE WHEN $2 = 'active' THEN 0 ELSE failed_attempts END,
		        locked_until = CASE WHEN $2 = 'active' THEN NULL ELSE locked_until END
		  WHERE id = $1`,
		id, status, at, purgeAfter)
	if err != nil {
		return fmt.Errorf("store: set user status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if status != "active" {
		var identityID uuid.UUID
		err := s.q().QueryRow(ctx,
			`SELECT id FROM platform_identity WHERE credential_user_id = $1 AND status <> 'merged'`, id).
			Scan(&identityID)
		if err == nil {
			if err := s.reassignPlatformCredentialUser(ctx, identityID); err != nil {
				return err
			}
		} else if !errors.Is(err, database.ErrNoRows) {
			return fmt.Errorf("store: resolve credential ownership: %w", err)
		}
	}
	return nil
}

// ListUsers pages the directory by primary key.
func (s *Store) ListUsers(ctx context.Context, tenantID uuid.UUID, after *uuid.UUID, limit int) ([]User, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+userColumns+` FROM app_user
		  WHERE tenant_id = $1 AND ($2::uuid IS NULL OR id > $2::uuid)
		  ORDER BY id LIMIT $3`, tenantID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list users: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// RecordLoginFailure increments the counter and applies a lock when the threshold is reached.
func (s *Store) RecordLoginFailure(ctx context.Context, userID uuid.UUID, at time.Time, threshold int, lockFor time.Duration) (int, *time.Time, error) {
	var attempts int
	var lockedUntil *time.Time
	err := s.q().QueryRow(ctx,
		`UPDATE app_user SET failed_attempts = failed_attempts + 1,
		        locked_until = CASE WHEN failed_attempts + 1 >= $2 THEN $3::timestamptz ELSE locked_until END,
		        updated_at = $4
		  WHERE id = $1
		  RETURNING failed_attempts, locked_until`,
		userID, threshold, at.Add(lockFor), at).Scan(&attempts, &lockedUntil)
	if err != nil {
		return 0, nil, notFound(err)
	}
	return attempts, lockedUntil, nil
}

// ClearLoginFailures resets the counter after a successful authentication.
func (s *Store) ClearLoginFailures(ctx context.Context, userID uuid.UUID) error {
	_, err := s.q().Exec(ctx,
		`UPDATE app_user SET failed_attempts = 0, locked_until = NULL WHERE id = $1`, userID)
	if err != nil {
		return fmt.Errorf("store: clear login failures: %w", err)
	}
	return nil
}

// RecordPasswordChange stores the new hash and trims the history to keep entries.
func (s *Store) RecordPasswordChange(ctx context.Context, userID uuid.UUID, hash string, at time.Time, keep int) error {
	if _, err := s.q().Exec(ctx,
		`INSERT INTO password_history (user_id, password_hash, created_at) VALUES ($1, $2, $3)
		 ON CONFLICT (user_id, created_at) DO UPDATE SET password_hash = EXCLUDED.password_hash`,
		userID, hash, at); err != nil {
		return fmt.Errorf("store: password history: %w", err)
	}
	if _, err := s.q().Exec(ctx,
		`DELETE FROM password_history WHERE user_id = $1 AND created_at NOT IN (
			SELECT created_at FROM password_history WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2)`,
		userID, keep); err != nil {
		return fmt.Errorf("store: trim password history: %w", err)
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user SET password_hash = $2, password_updated_at = $3, updated_at = $3 WHERE id = $1`,
		userID, hash, at)
	if err != nil {
		return fmt.Errorf("store: set password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// PasswordHistory returns the most recent hashes, newest first.
func (s *Store) PasswordHistory(ctx context.Context, userID uuid.UUID, limit int) ([]string, error) {
	rows, err := s.q().Query(ctx,
		`SELECT password_hash FROM password_history WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2`,
		userID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: password history: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return nil, err
		}
		out = append(out, hash)
	}
	return out, rows.Err()
}

// RoleByKey resolves a tenant role, falling back to the platform role of the same key.
func (s *Store) RoleByKey(ctx context.Context, tenantID uuid.UUID, key string) (*Role, error) {
	var r Role
	err := s.q().QueryRow(ctx,
		`SELECT id, tenant_id, key, name, description, platform_managed, created_at
		   FROM iam_role WHERE tenant_id = $1 AND key = $2`, tenantID, key).
		Scan(&r.ID, &r.TenantID, &r.Key, &r.Name, &r.Description, &r.PlatformManaged, &r.CreatedAt)
	if err == nil {
		return &r, nil
	}
	if err != database.ErrNoRows {
		return nil, notFound(err)
	}
	err = s.q().QueryRow(ctx,
		`SELECT id, tenant_id, key, name, description, platform_managed, created_at
		   FROM iam_role WHERE tenant_id IS NULL AND key = $1`, key).
		Scan(&r.ID, &r.TenantID, &r.Key, &r.Name, &r.Description, &r.PlatformManaged, &r.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &r, nil
}

// RoleByID resolves a role.
func (s *Store) RoleByID(ctx context.Context, id uuid.UUID) (*Role, error) {
	var r Role
	err := s.q().QueryRow(ctx,
		`SELECT id, tenant_id, key, name, description, platform_managed, created_at FROM iam_role WHERE id = $1`, id).
		Scan(&r.ID, &r.TenantID, &r.Key, &r.Name, &r.Description, &r.PlatformManaged, &r.CreatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &r, nil
}

// RolePermissions returns the permission keys of a role.
func (s *Store) RolePermissions(ctx context.Context, roleID uuid.UUID) (policy.PermissionSet, error) {
	rows, err := s.q().Query(ctx, `SELECT permission_key FROM role_permission WHERE role_id = $1`, roleID)
	if err != nil {
		return nil, fmt.Errorf("store: role permissions: %w", err)
	}
	defer rows.Close()
	set := policy.PermissionSet{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		set[key] = struct{}{}
	}
	return set, rows.Err()
}

// BindingsForUser lists direct and indirect role bindings.
func (s *Store) BindingsForUser(ctx context.Context, tenantID, userID uuid.UUID) ([]Binding, error) {
	rows, err := s.q().Query(ctx,
		`SELECT rb.id, rb.tenant_id, rb.role_id, r.key,
		        CASE WHEN rb.subject_user_id IS NOT NULL THEN 'user'
		             WHEN rb.subject_group_id IS NOT NULL THEN 'group' ELSE 'org_unit' END,
		        COALESCE(rb.subject_user_id, rb.subject_group_id, rb.subject_org_unit_id),
		        rb.scope_kind, rb.scope_id, rb.granted_by, rb.created_at
		   FROM role_binding rb
		   JOIN iam_role r ON r.id = rb.role_id
		  WHERE rb.tenant_id = $1
		    AND (rb.subject_user_id = $2
		         OR rb.subject_group_id IN (SELECT group_id FROM group_member WHERE user_id = $2)
		         OR rb.subject_org_unit_id IN (SELECT org_unit_id FROM membership WHERE user_id = $2))
		  ORDER BY rb.created_at`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("store: bindings: %w", err)
	}
	defer rows.Close()
	var out []Binding
	for rows.Next() {
		var b Binding
		if err := rows.Scan(&b.ID, &b.TenantID, &b.RoleID, &b.RoleKey, &b.SubjectKind, &b.SubjectID,
			&b.ScopeKind, &b.ScopeID, &b.GrantedBy, &b.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// PermissionGrants lists every permission reachable from the user together with its scope.
func (s *Store) PermissionGrants(ctx context.Context, tenantID, userID uuid.UUID) ([]policy.Grant, error) {
	rows, err := s.q().Query(ctx,
		`SELECT rp.permission_key, rb.scope_kind, rb.scope_id, COALESCE(o.path, '')
		   FROM role_binding rb
		   JOIN role_permission rp ON rp.role_id = rb.role_id
		   LEFT JOIN org_unit o ON rb.scope_kind = 'org_unit' AND o.id = rb.scope_id
		  WHERE rb.tenant_id = $1
		    AND (rb.subject_user_id = $2
		         OR rb.subject_group_id IN (SELECT group_id FROM group_member WHERE user_id = $2)
		         OR rb.subject_org_unit_id IN (SELECT org_unit_id FROM membership WHERE user_id = $2))`,
		tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("store: permission grants: %w", err)
	}
	defer rows.Close()
	var out []policy.Grant
	for rows.Next() {
		var grant policy.Grant
		if err := rows.Scan(&grant.Permission, &grant.ScopeKind, &grant.ScopeID, &grant.ScopePath); err != nil {
			return nil, err
		}
		out = append(out, grant)
	}
	return out, rows.Err()
}

// EffectivePermissions returns the permissions granted at tenant scope.
func (s *Store) EffectivePermissions(ctx context.Context, tenantID, userID uuid.UUID) (policy.PermissionSet, error) {
	grants, err := s.PermissionGrants(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	return policy.Resolve(grants, policy.Target{Kind: policy.ScopeTenant}), nil
}

// EffectivePermissionsInScope returns the permissions granted inside one scope.
func (s *Store) EffectivePermissionsInScope(ctx context.Context, tenantID, userID uuid.UUID, scopeKind string, scopeID *uuid.UUID) (policy.PermissionSet, error) {
	target := policy.Target{Kind: scopeKind}
	switch scopeKind {
	case policy.ScopeTenant:
	case policy.ScopeOrgUnit:
		if scopeID == nil {
			return nil, fmt.Errorf("store: org_unit scope requires an identifier")
		}
		unit, err := s.OrgUnitByID(ctx, tenantID, *scopeID)
		if err != nil {
			return nil, err
		}
		target.ID = &unit.ID
		target.Path = unit.Path
	case policy.ScopeSpace:
		if scopeID == nil {
			return nil, fmt.Errorf("store: space scope requires an identifier")
		}
		target.ID = scopeID
	default:
		return nil, fmt.Errorf("store: unknown scope kind %q", scopeKind)
	}
	grants, err := s.PermissionGrants(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	return policy.Resolve(grants, target), nil
}

// EffectiveRoleKeys returns the role keys used for multi-factor policy resolution.
func (s *Store) EffectiveRoleKeys(ctx context.Context, tenantID, userID uuid.UUID) ([]string, error) {
	rows, err := s.q().Query(ctx,
		`SELECT DISTINCT r.key
		   FROM role_binding rb JOIN iam_role r ON r.id = rb.role_id
		  WHERE rb.tenant_id = $1
		    AND (rb.subject_user_id = $2
		         OR rb.subject_group_id IN (SELECT group_id FROM group_member WHERE user_id = $2)
		         OR rb.subject_org_unit_id IN (SELECT org_unit_id FROM membership WHERE user_id = $2))
		  ORDER BY r.key`, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("store: effective roles: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		out = append(out, key)
	}
	return out, rows.Err()
}

// CreateBinding inserts a role binding.
func (s *Store) CreateBinding(ctx context.Context, b *Binding) error {
	var subjectUser, subjectGroup, subjectOrg *uuid.UUID
	switch b.SubjectKind {
	case "user":
		subjectUser = &b.SubjectID
	case "group":
		subjectGroup = &b.SubjectID
	case "org_unit":
		subjectOrg = &b.SubjectID
	default:
		return fmt.Errorf("store: create binding: unknown subject kind %q", b.SubjectKind)
	}
	_, err := s.q().Exec(ctx,
		`INSERT INTO role_binding (id, tenant_id, role_id, subject_user_id, subject_group_id, subject_org_unit_id,
		                           scope_kind, scope_id, granted_by, created_at)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		b.ID, b.TenantID, b.RoleID, subjectUser, subjectGroup, subjectOrg,
		b.ScopeKind, b.ScopeID, b.GrantedBy, b.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: create binding: %w", err)
	}
	return nil
}

// DeleteBinding removes a binding.
func (s *Store) DeleteBinding(ctx context.Context, id uuid.UUID) error {
	tag, err := s.q().Exec(ctx, `DELETE FROM role_binding WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("store: delete binding: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// PurgeableUsers lists archived accounts past their purge deadline.
func (s *Store) PurgeableUsers(ctx context.Context, at time.Time, limit int) ([]User, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+userColumns+` FROM app_user
		  WHERE status = 'archived' AND purge_after IS NOT NULL AND purge_after <= $1
		  ORDER BY purge_after LIMIT $2`, at, limit)
	if err != nil {
		return nil, fmt.Errorf("store: purgeable users: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// AnonymiseUser removes direct identifiers while keeping the row for audit references.
func (s *Store) AnonymiseUser(ctx context.Context, id uuid.UUID, at time.Time) error {
	archived := "archived-" + strings.ReplaceAll(id.String(), "-", "")
	tag, err := s.q().Exec(ctx,
		`UPDATE app_user
		    SET username = $3,
		        email = $4,
		        display_name = '已归档账号',
		        password_hash = '!',
		        password_updated_at = $2,
		        updated_at = $2,
		        purge_after = NULL
		  WHERE id = $1 AND status = 'archived'`, id, at, archived, archived+"@invalid")
	if err != nil {
		return fmt.Errorf("store: anonymise user: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CountUsers returns the number of accounts inside a tenant.
func (s *Store) CountUsers(ctx context.Context, tenantID uuid.UUID) (int, error) {
	var count int
	if err := s.q().QueryRow(ctx, `SELECT count(*) FROM app_user WHERE tenant_id = $1`, tenantID).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: count users: %w", err)
	}
	return count, nil
}

// RevokeOtherSessions terminates every live session of a user except the one kept.
func (s *Store) RevokeOtherSessions(ctx context.Context, tenantID, userID, keep uuid.UUID, reason string, at time.Time) ([]uuid.UUID, error) {
	rows, err := s.q().Query(ctx,
		`UPDATE auth_session SET revoked_at = $4, revoke_reason = $5
		  WHERE tenant_id = $1 AND user_id = $2 AND id <> $3 AND revoked_at IS NULL
		  RETURNING id`, tenantID, userID, keep, at, reason)
	if err != nil {
		return nil, fmt.Errorf("store: revoke other sessions: %w", err)
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
