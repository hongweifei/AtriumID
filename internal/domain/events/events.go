// Package events defines the change stream vocabulary shared by the account server and the
// synchronisation service. Every payload is versioned by its kind string.
package events

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Event kinds published to the change stream.
const (
	KindUserCreated               = "iam.user.created"
	KindUserMoved                 = "iam.user.moved"
	KindUserDisabled              = "iam.user.disabled"
	KindUserArchived              = "iam.user.archived"
	KindUserProfileUpdated        = "iam.user.profile.updated"
	KindRoleCreated               = "iam.role.created"
	KindRoleUpdated               = "iam.role.updated"
	KindRolePermissionsChanged    = "iam.role.permissions.changed"
	KindRoleDeleted               = "iam.role.deleted"
	KindRoleBindingCreated        = "iam.role.binding.created"
	KindRoleBindingRemoved        = "iam.role.binding.removed"
	KindGroupMemberChanged        = "iam.group.member.changed"
	KindSessionRevoked            = "iam.session.revoked"
	KindE2EEPolicyChanged         = "policy.e2ee.changed"
	KindMFAPolicyChanged          = "policy.mfa.changed"
	KindSpaceCreated              = "collab.space.created"
	KindSpaceUpdated              = "collab.space.updated"
	KindPlatformIdentityLinked    = "platform.identity.linked"
	KindPlatformIdentityUnlinked  = "platform.identity.unlinked"
	KindPlatformIdentitySuspended = "platform.identity.suspended"
	KindPlatformIdentityActivated = "platform.identity.activated"
	KindPlatformIdentityMerged    = "platform.identity.merged"
)

// Aggregate types carried by the change stream.
const (
	AggregateUser             = "user"
	AggregateRole             = "role"
	AggregateRoleBinding      = "role_binding"
	AggregateGroup            = "group"
	AggregateSession          = "session"
	AggregatePolicy           = "policy"
	AggregateSpace            = "space"
	AggregatePlatformIdentity = "platform_identity"
)

// UserCreated announces a joiner.
type UserCreated struct {
	UserID      uuid.UUID   `json:"user_id"`
	TenantID    uuid.UUID   `json:"tenant_id"`
	Username    string      `json:"username"`
	Email       string      `json:"email"`
	DisplayName string      `json:"display_name"`
	OrgUnits    []uuid.UUID `json:"org_units,omitempty"`
	Groups      []uuid.UUID `json:"groups,omitempty"`
}

// UserMoved announces an org unit transfer.
type UserMoved struct {
	UserID   uuid.UUID   `json:"user_id"`
	TenantID uuid.UUID   `json:"tenant_id"`
	OrgUnits []uuid.UUID `json:"org_units"`
	Primary  uuid.UUID   `json:"primary"`
}

// UserLifecycle announces a disable or archive transition.
type UserLifecycle struct {
	UserID     uuid.UUID `json:"user_id"`
	TenantID   uuid.UUID `json:"tenant_id"`
	OccurredAt time.Time `json:"occurred_at"`
	Reason     string    `json:"reason"`
}

// UserProfileUpdated announces a rename.
type UserProfileUpdated struct {
	UserID      uuid.UUID `json:"user_id"`
	TenantID    uuid.UUID `json:"tenant_id"`
	DisplayName string    `json:"display_name"`
}

// RoleChanged announces a tenant-defined role or permission-set transition.
type RoleChanged struct {
	RoleID      uuid.UUID `json:"role_id"`
	TenantID    uuid.UUID `json:"tenant_id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	Permissions []string  `json:"permissions"`
}

// RoleBindingChanged announces a grant or revocation.
type RoleBindingChanged struct {
	BindingID   uuid.UUID  `json:"binding_id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	RoleKey     string     `json:"role_key"`
	SubjectKind string     `json:"subject_kind"`
	SubjectID   uuid.UUID  `json:"subject_id"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeID     *uuid.UUID `json:"scope_id,omitempty"`
}

// GroupMemberChanged announces membership mutation.
type GroupMemberChanged struct {
	GroupID  uuid.UUID `json:"group_id"`
	UserID   uuid.UUID `json:"user_id"`
	TenantID uuid.UUID `json:"tenant_id"`
	Present  bool      `json:"present"`
}

// SessionRevoked announces a forced logout, which downstream bridges must honour.
type SessionRevoked struct {
	SessionID uuid.UUID `json:"session_id"`
	UserID    uuid.UUID `json:"user_id"`
	TenantID  uuid.UUID `json:"tenant_id"`
	Reason    string    `json:"reason"`
}

// E2EEPolicyChanged records a scoped encryption policy transition.
type E2EEPolicyChanged struct {
	TenantID    uuid.UUID  `json:"tenant_id"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeID     *uuid.UUID `json:"scope_id,omitempty"`
	Previous    string     `json:"previous"`
	Current     string     `json:"current"`
	ActorID     uuid.UUID  `json:"actor_id"`
	EffectiveAt time.Time  `json:"effective_at"`
}

// MFAPolicyChanged records a multi-factor policy transition.
type MFAPolicyChanged struct {
	TenantID    uuid.UUID  `json:"tenant_id"`
	ScopeKind   string     `json:"scope_kind"`
	ScopeID     *uuid.UUID `json:"scope_id,omitempty"`
	Requirement string     `json:"requirement"`
	Triggers    []string   `json:"triggers"`
	ActorID     uuid.UUID  `json:"actor_id"`
}

// SpaceCreated announces a collaboration space awaiting Matrix provisioning.
type SpaceCreated struct {
	SpaceID     uuid.UUID `json:"space_id"`
	TenantID    uuid.UUID `json:"tenant_id"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	EncryptRoom bool      `json:"encrypt_room"`
	ActorID     uuid.UUID `json:"actor_id"`
}

// SpaceUpdated announces membership or naming changes that require a power level rewrite.
type SpaceUpdated struct {
	SpaceID  uuid.UUID `json:"space_id"`
	TenantID uuid.UUID `json:"tenant_id"`
	Reason   string    `json:"reason"`
}

// PlatformIdentityLinked announces a directory membership gain or loss. The event carries
// no tenant_id (it is a platform aggregate); tenant_id is only a payload reference.
type PlatformIdentityLinked struct {
	PlatformIdentityID uuid.UUID `json:"platform_identity_id"`
	TenantID           uuid.UUID `json:"tenant_id"`
	UserID             uuid.UUID `json:"user_id"`
	LinkSource         string    `json:"link_source,omitempty"`
}

// PlatformIdentityStatusChanged announces a suspension or reactivation. A suspension also
// reports the authentication state it revoked.
type PlatformIdentityStatusChanged struct {
	PlatformIdentityID   uuid.UUID `json:"platform_identity_id"`
	Status               string    `json:"status"`
	Previous             string    `json:"previous"`
	ActorID              string    `json:"actor_id"`
	RevokedAccounts      int       `json:"revoked_accounts"`
	RevokedSessions      int       `json:"revoked_sessions"`
	RevokedRefreshTokens int       `json:"revoked_refresh_tokens"`
}

// PlatformIdentityMerged announces the directory consolidation result.
type PlatformIdentityMerged struct {
	SourceID         uuid.UUID `json:"source_id"`
	TargetID         uuid.UUID `json:"target_id"`
	MovedMemberships int       `json:"moved_memberships"`
	Conflicts        int       `json:"conflicts"`
	CanonicalEmail   string    `json:"canonical_email"`
	ActorID          string    `json:"actor_id"`
}

// Encode marshals a payload.
func Encode(payload any) ([]byte, error) {
	return json.Marshal(payload)
}

// Decode unmarshals a payload.
func Decode[T any](raw []byte) (T, error) {
	var value T
	err := json.Unmarshal(raw, &value)
	return value, err
}
