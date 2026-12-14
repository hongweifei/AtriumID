package httpapi

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/atrium-platform/atrium/internal/domain/events"
	"github.com/atrium-platform/atrium/internal/identity/store"
)

// errPlatformCredentialUnavailable reports a linked person whose shared credential has no
// active owner (all linked accounts are disabled or archived). Authentication must fail
// clearly instead of falling back to a dead tenant credential hash.
var errPlatformCredentialUnavailable = errors.New("server: platform credential owner is unavailable")

// credentialOwnerFor resolves the account whose password, MFA factors, recovery codes and
// lockout state authenticate target. An account without a platform directory link still
// owns its own credentials; a linked account delegates to the identity's credential owner.
func (s *Server) credentialOwnerFor(ctx context.Context, target *store.User) (*store.User, *store.PlatformIdentity, error) {
	identity, err := s.st.PlatformIdentityForUser(ctx, target.TenantID, target.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return target, nil, nil
		}
		return nil, nil, err
	}
	owner, err := s.st.EnsurePlatformCredentialUser(ctx, identity.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, identity, errPlatformCredentialUnavailable
		}
		return nil, identity, err
	}
	if owner.Status != "active" {
		return nil, identity, errPlatformCredentialUnavailable
	}
	return owner, identity, nil
}

// credentialOwnerForSession resolves the credential owner of a signed-in target account.
func (s *Server) credentialOwnerForSession(ctx context.Context, session *store.Session) (*store.User, *store.User, *store.PlatformIdentity, error) {
	target, err := s.st.UserByID(ctx, session.UserID)
	if err != nil {
		return nil, nil, nil, err
	}
	owner, identity, err := s.credentialOwnerFor(ctx, target)
	if err != nil {
		return target, nil, identity, err
	}
	return target, owner, identity, nil
}

// credentialUserID is the audit detail value for a credential owner, or uuid.Nil when the
// account has no directory identity and owns its own credential.
func credentialUserID(identity *store.PlatformIdentity, owner *store.User) uuid.UUID {
	if identity == nil || owner == nil {
		return uuid.Nil
	}
	return owner.ID
}

// sharedCredential reports whether target authenticates with another linked account's
// credential. The target keeps its own tenant, roles, status and sessions either way.
func sharedCredential(target, owner *store.User) bool {
	return target != nil && owner != nil && owner.ID != target.ID
}

// loginCredentialDetail adds the shared credential owner to a login audit detail while the
// actor and target stay the tenant account that actually signed in.
func loginCredentialDetail(credentialUserID uuid.UUID, detail map[string]any) map[string]any {
	if detail == nil {
		detail = map[string]any{}
	}
	if credentialUserID != uuid.Nil {
		detail["credential_user_id"] = credentialUserID.String()
	}
	return detail
}

// passkeyTarget maps a WebAuthn user handle (the credential owner) to the tenant account
// that should receive the session. The handle always stays the owner's account ID so
// existing registrations keep verifying; the session still belongs to the target tenant.
func (s *Server) passkeyTarget(ctx context.Context, requestTenantID uuid.UUID, owner *store.User) (*store.User, *store.PlatformIdentity, error) {
	identity, err := s.st.PlatformIdentityForAccount(ctx, owner.ID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if owner.TenantID != requestTenantID || owner.Status != "active" {
			return nil, nil, errPlatformCredentialUnavailable
		}
		return owner, nil, nil
	}
	credentialOwner, err := s.st.EnsurePlatformCredentialUser(ctx, identity.ID)
	if err != nil {
		return nil, identity, err
	}
	if credentialOwner.ID != owner.ID || credentialOwner.Status != "active" {
		return nil, identity, errPlatformCredentialUnavailable
	}
	if owner.TenantID == requestTenantID && owner.Status == "active" {
		return owner, identity, nil
	}
	linked, err := s.st.ActivePlatformLinkedAccountForTenant(ctx, identity.ID, requestTenantID)
	if err != nil {
		return nil, identity, err
	}
	target, err := s.st.UserByID(ctx, linked.UserID)
	if err != nil {
		return nil, identity, err
	}
	if target.Status != "active" {
		return nil, identity, errPlatformCredentialUnavailable
	}
	return target, identity, nil
}

// revokeCredentialSessions cuts every session of the linked accounts except keep and emits
// one revocation event per session. It must run inside the caller's transaction.
func (s *Server) revokeCredentialSessions(ctx context.Context, tx *store.Store, identity *store.PlatformIdentity, keep uuid.UUID, reason string) ([]store.Session, error) {
	if identity == nil {
		return nil, nil
	}
	sessions, err := tx.RevokePlatformCredentialSessions(ctx, identity.ID, keep, reason, s.now().UTC())
	if err != nil {
		return nil, err
	}
	for _, revoked := range sessions {
		if err := s.publish(tx, events.KindSessionRevoked, events.AggregateSession, revoked.ID, &revoked.TenantID, events.SessionRevoked{
			SessionID: revoked.ID, UserID: revoked.UserID, TenantID: revoked.TenantID, Reason: reason,
		}); err != nil {
			return nil, err
		}
	}
	return sessions, nil
}
