package store

import (
	"time"

	"github.com/google/uuid"
)

// Tenant is an isolation boundary.
type Tenant struct {
	ID           uuid.UUID `json:"id"`
	Slug         string    `json:"slug"`
	Name         string    `json:"name"`
	Status       string    `json:"status"`
	BrandName    string    `json:"brand_name"`
	BrandColor   string    `json:"brand_color"`
	LogoData     string    `json:"logo_data"`
	SupportEmail string    `json:"support_email"`
	Locale       string    `json:"locale"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// OrgUnit is a node of the organisation tree.
type OrgUnit struct {
	ID        uuid.UUID  `json:"id"`
	TenantID  uuid.UUID  `json:"tenant_id"`
	ParentID  *uuid.UUID `json:"parent_id"`
	Key       string     `json:"key"`
	Name      string     `json:"name"`
	Path      string     `json:"path"`
	CreatedAt time.Time  `json:"created_at"`
}

// Group is a named membership set used for authorisation and room power levels.
type Group struct {
	ID        uuid.UUID `json:"id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	Key       string    `json:"key"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

// User is an account and its credential state.
type User struct {
	ID                uuid.UUID
	TenantID          uuid.UUID
	Username          string
	Email             string
	DisplayName       string
	Locale            string
	Status            string
	PasswordHash      string
	PasswordUpdatedAt time.Time
	FailedAttempts    int
	LockedUntil       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
	DisabledAt        *time.Time
	ArchivedAt        *time.Time
	PurgeAfter        *time.Time
	// EmailVerifiedAt records a verified email. The platform email-link policy only
	// auto-links a new account to an existing directory row when this is set.
	EmailVerifiedAt *time.Time
}

// Role is an authorisation bundle, either platform-wide or owned by a tenant.
type Role struct {
	ID              uuid.UUID
	TenantID        *uuid.UUID
	Key             string
	Name            string
	Description     string
	PlatformManaged bool
	CreatedAt       time.Time
}

// TenantDefined reports whether a tenant owns the role and may therefore edit it.
// Platform-wide and platform-managed rows form the immutable builtin catalogue.
func (r *Role) TenantDefined() bool {
	return r.TenantID != nil && !r.PlatformManaged
}

// Permission is an assignable permission key together with its catalogue description.
type Permission struct {
	Key         string `json:"key"`
	Description string `json:"description"`
}

// Binding grants a role to a subject within a scope.
type Binding struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	RoleID      uuid.UUID  `json:"role_id"`
	RoleKey     string     `json:"role_key"`
	SubjectKind string     `json:"subject_kind"`
	SubjectID   uuid.UUID  `json:"subject_id"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeID     *uuid.UUID `json:"scope_id"`
	GrantedBy   *uuid.UUID `json:"granted_by"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Session is a browser or device session at the account server.
type Session struct {
	ID                uuid.UUID  `json:"id"`
	TenantID          uuid.UUID  `json:"tenant_id"`
	UserID            uuid.UUID  `json:"user_id"`
	ClientID          string     `json:"client_id"`
	AuthTime          time.Time  `json:"auth_time"`
	AMR               []string   `json:"amr"`
	ACR               string     `json:"acr"`
	SourceIP          string     `json:"source_ip"`
	UserAgent         string     `json:"user_agent"`
	CreatedAt         time.Time  `json:"created_at"`
	LastSeenAt        time.Time  `json:"last_seen_at"`
	IdleExpiresAt     time.Time  `json:"idle_expires_at"`
	AbsoluteExpiresAt time.Time  `json:"absolute_expires_at"`
	RevokedAt         *time.Time `json:"revoked_at"`
	RevokeReason      string     `json:"revoke_reason"`
}

// TOTPFactor is the stored one-time password factor.
type TOTPFactor struct {
	UserID           uuid.UUID
	SecretCiphertext []byte
	ConfirmedAt      *time.Time
	LastUsedStep     int64
	CreatedAt        time.Time
}

// WebAuthnCredential is a registered authenticator.
type WebAuthnCredential struct {
	ID              uuid.UUID  `json:"id"`
	UserID          uuid.UUID  `json:"user_id"`
	CredentialID    []byte     `json:"credential_id"`
	PublicKey       []byte     `json:"public_key"`
	AttestationType string     `json:"attestation_type"`
	Transports      []string   `json:"transports"`
	AAGUID          []byte     `json:"aaguid"`
	SignCount       uint32     `json:"sign_count"`
	CloneWarning    bool       `json:"clone_warning"`
	Attachment      string     `json:"attachment"`
	Name            string     `json:"name"`
	UserPresent     bool       `json:"user_present"`
	UserVerified    bool       `json:"user_verified"`
	BackupEligible  bool       `json:"backup_eligible"`
	BackupState     bool       `json:"backup_state"`
	CreatedAt       time.Time  `json:"created_at"`
	LastUsedAt      *time.Time `json:"last_used_at"`
}

// RecoveryCode is a single-use backup factor.
type RecoveryCode struct {
	UserID   uuid.UUID
	CodeHash []byte
	Batch    int
	UsedAt   *time.Time
}

// Ceremony is an in-flight WebAuthn ceremony.
type Ceremony struct {
	ID            uuid.UUID
	Kind          string
	AuthRequestID *uuid.UUID
	UserID        *uuid.UUID
	SessionData   []byte
	CreatedAt     time.Time
	ExpiresAt     time.Time
}
