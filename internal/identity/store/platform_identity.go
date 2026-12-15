package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/atrium-platform/atrium/internal/platform/database"
	"github.com/google/uuid"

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

func scanPlatformIdentity(row database.Row) (*PlatformIdentity, error) {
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

// EmailLinkPolicy selects when a new tenant account joins the platform directory by email.
// The directory deliberately allows more than one row for the same normalised email, so
// the policy decides whether an address is treated as a person key.
type EmailLinkPolicy string

const (
	// EmailLinkAll links every new non-archived account to the existing directory row for
	// its normalised email, verified or not.
	EmailLinkAll EmailLinkPolicy = "all"
	// EmailLinkVerified links an account to the existing directory row only when the
	// address is verified; otherwise it receives a private placeholder identity.
	EmailLinkVerified EmailLinkPolicy = "verified"
	// EmailLinkManual never joins by email; every account receives a fresh identity that an
	// operator can merge or relink explicitly.
	EmailLinkManual EmailLinkPolicy = "manual"
)

// SetEmailLinkPolicy installs the configured policy. An empty or unknown value falls back
// to EmailLinkVerified, matching the deployment default. Call it before serving traffic.
func (s *Store) SetEmailLinkPolicy(policy EmailLinkPolicy) {
	switch policy {
	case EmailLinkAll, EmailLinkVerified, EmailLinkManual:
		s.emailLinkPolicy = policy
	default:
		s.emailLinkPolicy = EmailLinkVerified
	}
}

// EmailLinkPolicy reports the active policy; the zero value is EmailLinkVerified.
func (s *Store) EmailLinkPolicy() EmailLinkPolicy {
	if s.emailLinkPolicy == "" {
		return EmailLinkVerified
	}
	return s.emailLinkPolicy
}

func (s *Store) effectiveEmailLinkPolicy() EmailLinkPolicy { return s.EmailLinkPolicy() }

// PlatformIdentityByEmail resolves the oldest live directory row for a normalised email.
// Duplicate live rows are possible under the verified and manual policies, so the ordering
// is explicit and deterministic instead of relying on an unordered LIMIT 1.
func (s *Store) PlatformIdentityByEmail(ctx context.Context, email string) (*PlatformIdentity, error) {
	normalized := NormalizeEmail(email)
	if normalized == "" {
		return nil, ErrNotFound
	}
	return scanPlatformIdentity(s.q().QueryRow(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE primary_email = $1 AND status <> 'merged'
		  ORDER BY created_at, id LIMIT 1`, normalized))
}

// PlatformIdentitiesByEmail lists every live directory row for a normalised email in
// stable creation order. Callers that need to resolve duplicates see all candidates.
func (s *Store) PlatformIdentitiesByEmail(ctx context.Context, email string) ([]PlatformIdentity, error) {
	normalized := NormalizeEmail(email)
	if normalized == "" {
		return nil, nil
	}
	rows, err := s.q().Query(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE primary_email = $1 AND status <> 'merged'
		  ORDER BY created_at, id`, normalized)
	if err != nil {
		return nil, fmt.Errorf("store: platform identities by email: %w", err)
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

// ErrPlatformCredentialUserInvalid reports a credential owner that is not an active
// account linked to the same platform identity. Tenant isolation is part of the contract:
// an account from another person can never become this identity's credential owner.
var ErrPlatformCredentialUserInvalid = errors.New("store: credential owner must be an active linked account")

// credentialUserColumns is userColumns qualified for joins against the directory tables;
// the joined tables also carry id and tenant_id, so unqualified names are ambiguous.
const credentialUserColumns = `user_row.id, user_row.tenant_id, user_row.username, user_row.email,
	user_row.display_name, user_row.locale, user_row.status, user_row.password_hash,
	user_row.password_updated_at, user_row.failed_attempts, user_row.locked_until,
	user_row.created_at, user_row.updated_at, user_row.disabled_at, user_row.archived_at,
	user_row.purge_after, user_row.email_verified_at`

// PlatformCredentialUser resolves the account that owns the shared password and MFA
// credential for a platform identity. It returns ErrNotFound when no owner is recorded or
// the recorded owner is no longer linked to this identity.
func (s *Store) PlatformCredentialUser(ctx context.Context, identityID uuid.UUID) (*User, error) {
	return scanUser(s.q().QueryRow(ctx,
		`SELECT `+credentialUserColumns+`
		   FROM app_user user_row
		   JOIN platform_identity identity ON identity.credential_user_id = user_row.id
		   JOIN platform_identity_member member
		     ON member.platform_identity_id = identity.id AND member.user_id = user_row.id
		  WHERE identity.id = $1`, identityID))
}

// usablePasswordHash reports whether an account can authenticate with a local password.
// An empty or whitespace-only hash means the account is SSO/SCIM-only or has not been
// provisioned a password yet; it must never become the credential owner while another
// active linked account has a usable password.
func usablePasswordHash(hash string) bool {
	return strings.TrimSpace(hash) != ""
}

// oldestActivePlatformCredentialUser resolves the deterministic fallback owner: an active
// linked account with a usable password first (oldest membership age, then account ID),
// otherwise the oldest active linked account even without a password.
func (s *Store) oldestActivePlatformCredentialUser(ctx context.Context, identityID uuid.UUID) (*User, error) {
	return scanUser(s.q().QueryRow(ctx,
		`SELECT `+credentialUserColumns+`
		   FROM platform_identity_member member
		   JOIN app_user user_row ON user_row.id = member.user_id
		  WHERE member.platform_identity_id = $1 AND user_row.status = 'active'
		  ORDER BY (trim(user_row.password_hash) <> '') DESC, member.linked_at, member.user_id
		  LIMIT 1`, identityID))
}

// EnsurePlatformCredentialUser returns the credential owner, choosing an active linked
// account when none is recorded, when the recorded owner is no longer active, or when the
// recorded owner has no usable password but another active linked account does. An
// identity whose linked accounts are all inactive keeps its recorded owner so callers can
// report the disabled state; an identity with no eligible account returns ErrNotFound.
func (s *Store) EnsurePlatformCredentialUser(ctx context.Context, identityID uuid.UUID) (*User, error) {
	owner, err := s.PlatformCredentialUser(ctx, identityID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if owner != nil && owner.Status == "active" && usablePasswordHash(owner.PasswordHash) {
		return owner, nil
	}
	candidate, candidateErr := s.oldestActivePlatformCredentialUser(ctx, identityID)
	if candidateErr != nil {
		if errors.Is(candidateErr, ErrNotFound) {
			if owner != nil {
				return owner, nil
			}
			return nil, ErrNotFound
		}
		return nil, candidateErr
	}
	if owner != nil && owner.ID == candidate.ID {
		return owner, nil
	}
	if _, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET credential_user_id = $2, updated_at = now()
		  WHERE id = $1`, identityID, candidate.ID); err != nil {
		return nil, fmt.Errorf("store: set credential owner: %w", err)
	}
	return candidate, nil
}

// SetPlatformCredentialUser replaces the credential owner after validating that the target
// account exists, is active and is linked to this platform identity.
func (s *Store) SetPlatformCredentialUser(ctx context.Context, identityID, userID uuid.UUID) error {
	identity, err := s.PlatformIdentityByID(ctx, identityID)
	if err != nil {
		return err
	}
	if identity.Status == "merged" {
		return ErrPlatformIdentityMerged
	}
	var linked bool
	if err := s.q().QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM platform_identity_member member
		     JOIN app_user user_row ON user_row.id = member.user_id
		    WHERE member.platform_identity_id = $1 AND member.user_id = $2
		      AND user_row.status = 'active')`, identityID, userID).Scan(&linked); err != nil {
		return fmt.Errorf("store: validate credential owner: %w", err)
	}
	if !linked {
		return ErrPlatformCredentialUserInvalid
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET credential_user_id = $2, updated_at = now() WHERE id = $1`,
		identityID, userID)
	if err != nil {
		return fmt.Errorf("store: set credential owner: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// LinkedUserIDs lists every tenant account linked to a platform identity in stable order.
// It is used for cross-tenant revocation and cleanup; the rows carry no credentials.
func (s *Store) LinkedUserIDs(ctx context.Context, identityID uuid.UUID) ([]uuid.UUID, error) {
	rows, err := s.q().Query(ctx,
		`SELECT user_id FROM platform_identity_member
		  WHERE platform_identity_id = $1 ORDER BY user_id`, identityID)
	if err != nil {
		return nil, fmt.Errorf("store: list linked accounts: %w", err)
	}
	defer rows.Close()
	var out []uuid.UUID
	for rows.Next() {
		var userID uuid.UUID
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		out = append(out, userID)
	}
	return out, rows.Err()
}

// reassignPlatformCredentialUser moves ownership to the oldest active linked account, or
// clears it when no active account remains. Callers invoke it only after the current owner
// was disabled or unlinked, so it never steals ownership from a healthy owner.
func (s *Store) reassignPlatformCredentialUser(ctx context.Context, identityID uuid.UUID) error {
	candidate, err := s.oldestActivePlatformCredentialUser(ctx, identityID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if _, err := s.q().Exec(ctx,
			`UPDATE platform_identity SET credential_user_id = NULL, updated_at = now() WHERE id = $1`,
			identityID); err != nil {
			return fmt.Errorf("store: clear credential owner: %w", err)
		}
		return nil
	}
	if _, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET credential_user_id = $2, updated_at = now() WHERE id = $1`,
		identityID, candidate.ID); err != nil {
		return fmt.Errorf("store: reassign credential owner: %w", err)
	}
	return nil
}

const platformIdentityMemberColumns = `m.platform_identity_id, m.tenant_id, t.slug, t.name,
	m.user_id, u.username, u.email, u.status, m.link_source, m.linked_at`

func scanPlatformIdentityMember(row database.Row) (*PlatformIdentityMember, error) {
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

// PlatformLinkedAccount is one active tenant account linked to a platform identity.
// It is the cross-tenant account-switcher view: no credentials, factors or sessions.
type PlatformLinkedAccount struct {
	PlatformIdentityID uuid.UUID `json:"platform_identity_id"`
	TenantID           uuid.UUID `json:"tenant_id"`
	TenantSlug         string    `json:"tenant_slug"`
	TenantName         string    `json:"tenant_name"`
	TenantStatus       string    `json:"tenant_status"`
	UserID             uuid.UUID `json:"user_id"`
	Username           string    `json:"username"`
	Email              string    `json:"email"`
	UserStatus         string    `json:"user_status"`
	LinkedAt           time.Time `json:"linked_at"`
}

const activeLinkedAccountColumns = `m.platform_identity_id, m.tenant_id, t.slug, t.name, t.status,
	m.user_id, u.username, u.email, u.status, m.linked_at`

func scanActiveLinkedAccount(row database.Row) (*PlatformLinkedAccount, error) {
	var account PlatformLinkedAccount
	if err := row.Scan(&account.PlatformIdentityID, &account.TenantID, &account.TenantSlug,
		&account.TenantName, &account.TenantStatus, &account.UserID, &account.Username,
		&account.Email, &account.UserStatus, &account.LinkedAt); err != nil {
		return nil, notFound(err)
	}
	return &account, nil
}

// ActivePlatformLinkedAccounts lists the tenant accounts of an identity that can accept a
// switched session: the tenant and the account must both be active.
func (s *Store) ActivePlatformLinkedAccounts(ctx context.Context, identityID uuid.UUID) ([]PlatformLinkedAccount, error) {
	rows, err := s.q().Query(ctx,
		`SELECT `+activeLinkedAccountColumns+`
		   FROM platform_identity_member m
		   JOIN app_tenant t ON t.id = m.tenant_id
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND t.status = 'active' AND u.status = 'active'
		  ORDER BY t.name, t.slug, u.username, u.id`, identityID)
	if err != nil {
		return nil, fmt.Errorf("store: active platform linked accounts: %w", err)
	}
	defer rows.Close()
	var out []PlatformLinkedAccount
	for rows.Next() {
		account, err := scanActiveLinkedAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *account)
	}
	return out, rows.Err()
}

// ActivePlatformLinkedAccount resolves one specific active linked account. Either side not
// matching, being inactive, or missing yields ErrNotFound.
func (s *Store) ActivePlatformLinkedAccount(ctx context.Context, identityID, tenantID, userID uuid.UUID) (*PlatformLinkedAccount, error) {
	return scanActiveLinkedAccount(s.q().QueryRow(ctx,
		`SELECT `+activeLinkedAccountColumns+`
		   FROM platform_identity_member m
		   JOIN app_tenant t ON t.id = m.tenant_id
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND m.tenant_id = $2 AND m.user_id = $3
		    AND t.status = 'active' AND u.status = 'active'`, identityID, tenantID, userID))
}

// ActivePlatformLinkedAccountForTenant resolves the deterministic active account of an
// identity in one tenant. The schema permits several accounts per tenant, so callers use
// this only when the tenant is the selector and the account is not user-visible.
func (s *Store) ActivePlatformLinkedAccountForTenant(ctx context.Context, identityID, tenantID uuid.UUID) (*PlatformLinkedAccount, error) {
	return scanActiveLinkedAccount(s.q().QueryRow(ctx,
		`SELECT `+activeLinkedAccountColumns+`
		   FROM platform_identity_member m
		   JOIN app_tenant t ON t.id = m.tenant_id
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND m.tenant_id = $2
		    AND t.status = 'active' AND u.status = 'active'
		  ORDER BY u.username, u.id LIMIT 1`, identityID, tenantID))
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

// PlatformIdentityMergeTargets lists active identities that a source identity can merge
// into, sorted by primary email. The source itself is excluded.
func (s *Store) PlatformIdentityMergeTargets(ctx context.Context, excludeID uuid.UUID, limit int) ([]PlatformIdentity, error) {
	limit = platformIdentityMergeTargetLimit(limit)
	rows, err := s.q().Query(ctx,
		`SELECT `+platformIdentityColumns+` FROM platform_identity
		  WHERE status = 'active' AND id <> $1
		  ORDER BY primary_email, id
		  LIMIT $2`, excludeID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: platform identity merge targets: %w", err)
	}
	defer rows.Close()
	out := make([]PlatformIdentity, 0)
	for rows.Next() {
		identity, err := scanPlatformIdentity(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *identity)
	}
	return out, rows.Err()
}

func platformIdentityMergeTargetLimit(limit int) int {
	if limit <= 0 {
		return 200
	}
	if limit > 500 {
		return 500
	}
	return limit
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

// ensurePlatformIdentity links a newly created account to the directory according to the
// configured email-link policy. It runs after the account insert, inside the caller's
// transaction whenever one exists, so an account and its directory link commit or roll
// back together. Every active account receives an identity: an account that cannot join an
// existing row by email gets its own placeholder row instead of remaining unissuable.
func (s *Store) ensurePlatformIdentity(ctx context.Context, user *User, at time.Time) error {
	normalized := NormalizeEmail(user.Email)
	if ArchivedEmailPlaceholder(normalized) {
		return nil
	}
	switch s.effectiveEmailLinkPolicy() {
	case EmailLinkManual:
		return s.attachFreshPlatformIdentity(ctx, user, normalized, "manual", at)
	case EmailLinkVerified:
		if user.EmailVerifiedAt == nil {
			return s.attachFreshPlatformIdentity(ctx, user, normalized, "unverified", at)
		}
	}
	identityID, err := s.findOrCreatePlatformIdentity(ctx, normalized, user.DisplayName, at)
	if err != nil {
		return err
	}
	return s.linkNewPlatformIdentityMember(ctx, identityID, user.TenantID, user.ID, "email", at)
}

// attachFreshPlatformIdentity gives one account a new directory row and links it. The
// manual and unverified policies allow the same normalised email on several rows; the
// verification merge later consolidates them under EmailLinkVerified.
func (s *Store) attachFreshPlatformIdentity(ctx context.Context, user *User, normalized, source string, at time.Time) error {
	identityID, err := s.insertPlatformIdentity(ctx, normalized, user.DisplayName, at)
	if err != nil {
		return err
	}
	return s.linkNewPlatformIdentityMember(ctx, identityID, user.TenantID, user.ID, source, at)
}

// findOrCreatePlatformIdentity reuses the oldest live row for an email or inserts one.
// Concurrent account creation may leave more than one row for the same email; the read-back
// is deterministic and the verification merge resolves the duplicate.
func (s *Store) findOrCreatePlatformIdentity(ctx context.Context, normalized, displayName string, at time.Time) (uuid.UUID, error) {
	identity, err := s.PlatformIdentityByEmail(ctx, normalized)
	if err == nil {
		return identity.ID, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return uuid.Nil, err
	}
	identityID, err := s.insertPlatformIdentity(ctx, normalized, displayName, at)
	if err != nil {
		return uuid.Nil, err
	}
	return identityID, nil
}

func (s *Store) insertPlatformIdentity(ctx context.Context, normalized, displayName string, at time.Time) (uuid.UUID, error) {
	identityID := id.New()
	if _, err := s.q().Exec(ctx,
		`INSERT INTO platform_identity (id, primary_email, display_name, status, created_at, updated_at)
		 VALUES ($1, $2, $3, 'active', $4, $4)`,
		identityID, normalized, displayName, at); err != nil {
		return uuid.Nil, fmt.Errorf("store: ensure platform identity: %w", err)
	}
	return identityID, nil
}

func (s *Store) linkNewPlatformIdentityMember(ctx context.Context, identityID, tenantID, userID uuid.UUID, source string, at time.Time) error {
	if _, err := s.q().Exec(ctx,
		`INSERT INTO platform_identity_member (platform_identity_id, tenant_id, user_id, link_source, linked_at)
		 VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (tenant_id, user_id) DO NOTHING`,
		identityID, tenantID, userID, source, at); err != nil {
		return fmt.Errorf("store: ensure platform identity member: %w", err)
	}
	if _, err := s.EnsurePlatformCredentialUser(ctx, identityID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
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
	if tag.RowsAffected() == 0 {
		var current uuid.UUID
		if err := s.q().QueryRow(ctx,
			`SELECT platform_identity_id FROM platform_identity_member WHERE tenant_id = $1 AND user_id = $2`,
			tenantID, userID).Scan(&current); err != nil {
			return false, notFound(err)
		}
		if current != identityID {
			return false, ErrPlatformIdentityMembershipConflict
		}
	}
	if _, err := s.EnsurePlatformCredentialUser(ctx, identityID); err != nil && !errors.Is(err, ErrNotFound) {
		return tag.RowsAffected() == 1, err
	}
	return tag.RowsAffected() == 1, nil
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
	removed := tag.RowsAffected() == 1
	if !removed {
		return false, nil
	}
	var credentialOwner *uuid.UUID
	if err := s.q().QueryRow(ctx,
		`SELECT credential_user_id FROM platform_identity WHERE id = $1`, identityID).
		Scan(&credentialOwner); err != nil {
		return true, notFound(err)
	}
	if credentialOwner != nil && *credentialOwner == userID {
		if err := s.reassignPlatformCredentialUser(ctx, identityID); err != nil {
			return true, err
		}
	}
	return true, nil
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
			`DELETE FROM platform_identity_member
			  WHERE platform_identity_id = $1
			    AND (tenant_id, user_id) IN (
			        SELECT tenant_id, user_id FROM platform_identity_member
			         WHERE platform_identity_id = $2)`,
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
	if _, err := s.EnsurePlatformCredentialUser(ctx, targetID); err != nil && !errors.Is(err, ErrNotFound) {
		return result, err
	}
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
		`SELECT lower(trim(u.email))
		   FROM platform_identity_member m
		   JOIN app_user u ON u.id = m.user_id
		  WHERE m.platform_identity_id = $1 AND m.user_id <> $2
		    AND u.status <> 'archived'
		    AND trim(u.email) <> ''
		    AND lower(trim(u.email)) NOT LIKE 'archived-%'`, identity.ID, userID)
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

// PlatformIdentityMembershipCount reports how many tenant accounts a directory row has.
func (s *Store) PlatformIdentityMembershipCount(ctx context.Context, identityID uuid.UUID) (int, error) {
	var count int
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1`,
		identityID).Scan(&count); err != nil {
		return 0, fmt.Errorf("store: platform identity membership count: %w", err)
	}
	return count, nil
}

// SetPlatformIdentityEmail moves a live directory row's canonical email. The caller must
// have resolved any existing owner explicitly; duplicates are permitted by the schema.
func (s *Store) SetPlatformIdentityEmail(ctx context.Context, identityID uuid.UUID, email string, at time.Time) error {
	tag, err := s.q().Exec(ctx,
		`UPDATE platform_identity SET primary_email = $2, updated_at = $3
		  WHERE id = $1 AND status <> 'merged'`, identityID, NormalizeEmail(email), at)
	if err != nil {
		return fmt.Errorf("store: set platform identity email: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeletePlatformIdentityIfEmpty removes a non-merged row with no memberships. It prevents
// a relink from leaving an orphan placeholder behind; a merged tombstone is never deleted.
func (s *Store) DeletePlatformIdentityIfEmpty(ctx context.Context, identityID uuid.UUID) (bool, error) {
	tag, err := s.q().Exec(ctx,
		`DELETE FROM platform_identity
		  WHERE id = $1 AND status <> 'merged'
		    AND NOT EXISTS (
		        SELECT 1 FROM platform_identity_member member
		         WHERE member.platform_identity_id = $1)`, identityID)
	if err != nil {
		return false, fmt.Errorf("store: delete empty platform identity: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// PlatformEmailConfirmation reports how a verified email was reconciled with the directory.
type PlatformEmailConfirmation struct {
	Email            string      `json:"email"`
	CanonicalID      uuid.UUID   `json:"canonical_id"`
	MergedIDs        []uuid.UUID `json:"merged_ids"`
	MovedMemberships int         `json:"moved_memberships"`
	Conflicts        int         `json:"conflicts"`
	Linked           bool        `json:"linked"`
	Created          bool        `json:"created"`
	Changed          bool        `json:"changed"`
}

// ConfirmPlatformIdentityEmail reconciles a now-verified email with the directory under the
// verified policy. A private placeholder moves into the established row for the address; a
// shared row keeps its canonical key and only this account is relinked; duplicate rows for
// the same address are consolidated into the oldest live row. Memberships are never lost
// and a relink never leaves an empty placeholder behind.
func (s *Store) ConfirmPlatformIdentityEmail(ctx context.Context, userID uuid.UUID, email string, at time.Time) (PlatformEmailConfirmation, error) {
	result := PlatformEmailConfirmation{Email: NormalizeEmail(email)}
	if ArchivedEmailPlaceholder(result.Email) || s.effectiveEmailLinkPolicy() != EmailLinkVerified {
		return result, nil
	}
	user, err := s.UserByID(ctx, userID)
	if err != nil {
		return result, err
	}
	own, err := s.PlatformIdentityForAccount(ctx, userID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return result, err
		}
		identityID, err := s.findOrCreatePlatformIdentity(ctx, result.Email, user.DisplayName, at)
		if err != nil {
			return result, err
		}
		if err := s.linkNewPlatformIdentityMember(ctx, identityID, user.TenantID, user.ID, "email", at); err != nil {
			return result, err
		}
		result.CanonicalID = identityID
		result.Linked = true
		result.Changed = true
		return result, nil
	}
	if own.Status != "active" {
		// A suspended (or otherwise non-active) placeholder must not be merged into an
		// active identity: that would silently lift the suspension. Verification still
		// succeeds, but the directory reconciliation waits for an explicit operator action.
		return result, nil
	}
	ownMembers, err := s.PlatformIdentityMembershipCount(ctx, own.ID)
	if err != nil {
		return result, err
	}
	candidates, err := s.PlatformIdentitiesByEmail(ctx, result.Email)
	if err != nil {
		return result, err
	}
	others := make([]PlatformIdentity, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate.ID != own.ID {
			others = append(others, candidate)
		}
	}
	if own.PrimaryEmail == result.Email {
		return s.consolidatePlatformEmail(ctx, *own, others, at)
	}
	if len(others) == 0 {
		if ownMembers <= 1 {
			if err := s.SetPlatformIdentityEmail(ctx, own.ID, result.Email, at); err != nil {
				return result, err
			}
			result.CanonicalID = own.ID
			result.Changed = true
			return result, nil
		}
		// The identity is shared with accounts that still use the old address; give this
		// account a row of its own instead of moving the siblings' canonical key.
		identityID, err := s.insertPlatformIdentity(ctx, result.Email, user.DisplayName, at)
		if err != nil {
			return result, err
		}
		if err := s.relinkPlatformIdentityMember(ctx, own.ID, identityID, user.TenantID, user.ID, at); err != nil {
			return result, err
		}
		result.CanonicalID = identityID
		result.Linked = true
		result.Changed = true
		return result, nil
	}
	canonical := others[0]
	if ownMembers <= 1 {
		merged, err := s.MergePlatformIdentities(ctx, own.ID, canonical.ID, at)
		if err != nil {
			return result, err
		}
		result.CanonicalID = canonical.ID
		result.MergedIDs = []uuid.UUID{own.ID}
		result.MovedMemberships = merged.MovedMembers
		result.Conflicts = merged.Conflicts
		result.Changed = true
		return result, nil
	}
	if err := s.relinkPlatformIdentityMember(ctx, own.ID, canonical.ID, user.TenantID, user.ID, at); err != nil {
		return result, err
	}
	result.CanonicalID = canonical.ID
	result.Linked = true
	result.Changed = true
	return result, nil
}

// consolidatePlatformEmail merges every live row for one email into the oldest row.
func (s *Store) consolidatePlatformEmail(ctx context.Context, own PlatformIdentity, others []PlatformIdentity, at time.Time) (PlatformEmailConfirmation, error) {
	result := PlatformEmailConfirmation{Email: own.PrimaryEmail}
	canonical := own
	for _, candidate := range others {
		if candidate.CreatedAt.Before(canonical.CreatedAt) ||
			(candidate.CreatedAt.Equal(canonical.CreatedAt) && candidate.ID.String() < canonical.ID.String()) {
			canonical = candidate
		}
	}
	rows := make([]PlatformIdentity, 0, len(others)+1)
	rows = append(rows, own)
	rows = append(rows, others...)
	for _, identity := range rows {
		if identity.ID == canonical.ID {
			continue
		}
		merged, err := s.MergePlatformIdentities(ctx, identity.ID, canonical.ID, at)
		if err != nil {
			return result, err
		}
		result.MergedIDs = append(result.MergedIDs, identity.ID)
		result.MovedMemberships += merged.MovedMembers
		result.Conflicts += merged.Conflicts
	}
	result.CanonicalID = canonical.ID
	result.Changed = len(result.MergedIDs) > 0
	return result, nil
}

// relinkPlatformIdentityMember moves one account between directory rows and removes the old
// row only when it has no remaining members.
func (s *Store) relinkPlatformIdentityMember(ctx context.Context, fromID, toID, tenantID, userID uuid.UUID, at time.Time) error {
	if _, err := s.UnlinkPlatformIdentityMember(ctx, fromID, tenantID, userID); err != nil {
		return err
	}
	if err := s.linkNewPlatformIdentityMember(ctx, toID, tenantID, userID, "email", at); err != nil {
		return err
	}
	if _, err := s.DeletePlatformIdentityIfEmpty(ctx, fromID); err != nil {
		return err
	}
	return nil
}

// RevokePlatformCredentialSessions revokes the live sessions and refresh tokens of every
// account linked to a platform identity except the kept session. One credential controls
// all linked accounts, so a password change or reset must cut every other session across
// tenants. It returns the revoked sessions so callers can publish per-session events.
func (s *Store) RevokePlatformCredentialSessions(ctx context.Context, identityID, keep uuid.UUID, reason string, at time.Time) ([]Session, error) {
	rows, err := s.q().Query(ctx,
		`UPDATE auth_session SET revoked_at = $3, revoke_reason = $4
		  WHERE EXISTS (
		          SELECT 1 FROM platform_identity_member member
		           WHERE member.platform_identity_id = $1
		             AND member.tenant_id = auth_session.tenant_id
		             AND member.user_id = auth_session.user_id)
		    AND id <> $2 AND revoked_at IS NULL
		  RETURNING id, tenant_id, user_id, client_id, auth_time, amr, acr, source_ip,
		            user_agent, created_at, last_seen_at, idle_expires_at,
		            absolute_expires_at, revoked_at, revoke_reason`, identityID, keep, at, reason)
	if err != nil {
		return nil, fmt.Errorf("store: revoke credential sessions: %w", err)
	}
	defer rows.Close()
	var out []Session
	for rows.Next() {
		var session Session
		if err := rows.Scan(&session.ID, &session.TenantID, &session.UserID, &session.ClientID,
			&session.AuthTime, &session.AMR, &session.ACR, &session.SourceIP,
			&session.UserAgent, &session.CreatedAt, &session.LastSeenAt,
			&session.IdleExpiresAt, &session.AbsoluteExpiresAt,
			&session.RevokedAt, &session.RevokeReason); err != nil {
			return nil, err
		}
		out = append(out, session)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $3, revoked_reason = $4
		  WHERE EXISTS (
		          SELECT 1 FROM platform_identity_member member
		           WHERE member.platform_identity_id = $1
		             AND member.tenant_id = refresh_token.tenant_id
		             AND member.user_id = refresh_token.user_id)
		    AND session_id <> $2 AND revoked_at IS NULL`, identityID, keep, at, reason); err != nil {
		return nil, fmt.Errorf("store: revoke credential refresh tokens: %w", err)
	}
	return out, nil
}

// PlatformIdentityRevocation reports what suspending a directory row cut off.
type PlatformIdentityRevocation struct {
	Accounts      int `json:"accounts"`
	Sessions      int `json:"sessions"`
	RefreshTokens int `json:"refresh_tokens"`
}

// RevokePlatformIdentityAccess revokes every live authentication session and refresh token
// of the accounts linked to a directory row. It runs inside the caller's transaction so a
// suspension and its cutoff commit together. Access tokens are not enumerated: their
// validity is resolved against the current directory state by introspection and userinfo.
func (s *Store) RevokePlatformIdentityAccess(ctx context.Context, identityID uuid.UUID, reason string, at time.Time) (PlatformIdentityRevocation, error) {
	var result PlatformIdentityRevocation
	if err := s.q().QueryRow(ctx,
		`SELECT count(*) FROM platform_identity_member WHERE platform_identity_id = $1`,
		identityID).Scan(&result.Accounts); err != nil {
		return result, fmt.Errorf("store: count platform identity accounts: %w", err)
	}
	tag, err := s.q().Exec(ctx,
		`UPDATE auth_session SET revoked_at = $2, revoke_reason = $3
		  WHERE EXISTS (
		          SELECT 1 FROM platform_identity_member member
		           WHERE member.platform_identity_id = $1
		             AND member.tenant_id = auth_session.tenant_id
		             AND member.user_id = auth_session.user_id)
		    AND revoked_at IS NULL`, identityID, at, reason)
	if err != nil {
		return result, fmt.Errorf("store: revoke platform identity sessions: %w", err)
	}
	result.Sessions = int(tag.RowsAffected())
	tag, err = s.q().Exec(ctx,
		`UPDATE refresh_token SET revoked_at = $2, revoked_reason = $3
		  WHERE EXISTS (
		          SELECT 1 FROM platform_identity_member member
		           WHERE member.platform_identity_id = $1
		             AND member.tenant_id = refresh_token.tenant_id
		             AND member.user_id = refresh_token.user_id)
		    AND revoked_at IS NULL`, identityID, at, reason)
	if err != nil {
		return result, fmt.Errorf("store: revoke platform identity refresh tokens: %w", err)
	}
	result.RefreshTokens = int(tag.RowsAffected())
	return result, nil
}
